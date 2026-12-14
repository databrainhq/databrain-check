package checks

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/bigquery"
	"google.golang.org/api/iterator"

	"github.com/koushik-databrain/databrain-check/internal/db"
	"github.com/koushik-databrain/databrain-check/internal/redact"
	"github.com/koushik-databrain/databrain-check/internal/report"
)

// Column is one column of one table, read from the catalog.
type Column struct{ Schema, Table, Name, Type string }

// TableStat is a row and size estimate from the catalog. It never counts rows.
type TableStat struct {
	Schema, Table string
	Rows, Bytes   int64
}

// Catalog queries per engine. They read metadata only, never table rows.
var columnQueries = map[string]string{
	db.Postgres: `SELECT table_schema, table_name, column_name, data_type FROM information_schema.columns
WHERE table_schema NOT IN ('pg_catalog','information_schema','pg_toast') AND table_schema NOT LIKE 'pg_temp%'`,
	db.Cockroach: `SELECT table_schema, table_name, column_name, data_type FROM information_schema.columns
WHERE table_schema NOT IN ('pg_catalog','information_schema','crdb_internal','pg_extension')`,
	db.Redshift: `SELECT table_schema, table_name, column_name, data_type FROM svv_columns
WHERE table_schema NOT IN ('pg_catalog','information_schema','pg_internal','pg_automv')`,
	db.MySQL: `SELECT table_schema, table_name, column_name, data_type FROM information_schema.columns
WHERE table_schema NOT IN ('mysql','information_schema','performance_schema','sys')`,
	db.SQLServer: `SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, DATA_TYPE FROM INFORMATION_SCHEMA.COLUMNS`,
	db.ClickHouse: `SELECT database, table, name, type FROM system.columns
WHERE database NOT IN ('system','INFORMATION_SCHEMA','information_schema')`,
	db.Snowflake:  `SELECT table_schema, table_name, column_name, data_type FROM information_schema.columns WHERE table_schema <> 'INFORMATION_SCHEMA'`,
	db.Databricks: `SELECT table_schema, table_name, column_name, data_type FROM information_schema.columns WHERE table_schema <> 'information_schema'`,
}

var statQueries = map[string]string{
	db.Postgres: `SELECT n.nspname, c.relname, greatest(c.reltuples, 0)::bigint, pg_total_relation_size(c.oid)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r','p','m') AND n.nspname NOT IN ('pg_catalog','information_schema','pg_toast')`,
	db.Redshift: `SELECT "schema", "table", coalesce(tbl_rows, 0)::bigint, coalesce(size, 0)::bigint * 1048576 FROM svv_table_info`,
	db.MySQL: `SELECT table_schema, table_name, coalesce(table_rows, 0), coalesce(data_length + index_length, 0) FROM information_schema.tables
WHERE table_schema NOT IN ('mysql','information_schema','performance_schema','sys') AND table_type = 'BASE TABLE'`,
	db.SQLServer: `SELECT s.name, t.name, sum(CASE WHEN p.index_id < 2 THEN p.row_count ELSE 0 END), sum(p.used_page_count) * 8192
FROM sys.dm_db_partition_stats p JOIN sys.tables t ON t.object_id = p.object_id JOIN sys.schemas s ON s.schema_id = t.schema_id
GROUP BY s.name, t.name`,
	db.ClickHouse: `SELECT database, name, coalesce(total_rows, 0), coalesce(total_bytes, 0) FROM system.tables
WHERE database NOT IN ('system','INFORMATION_SCHEMA','information_schema')`,
	db.Snowflake: `SELECT table_schema, table_name, coalesce(row_count, 0), coalesce(bytes, 0) FROM information_schema.tables
WHERE table_schema <> 'INFORMATION_SCHEMA' AND table_type = 'BASE TABLE'`,
}

var writeQueries = map[string]string{
	db.Postgres: QCanWritePG,
	db.Redshift: `SELECT coalesce(bool_or(has_table_privilege(c.oid, 'INSERT')), false) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind = 'r' AND n.nspname NOT IN ('pg_catalog','information_schema','pg_internal')`,
	db.MySQL:      `SHOW GRANTS`,
	db.ClickHouse: `SELECT getSetting('readonly') = 0`,
	db.SQLServer:  `SELECT CASE WHEN HAS_PERMS_BY_NAME(DB_NAME(), 'DATABASE', 'INSERT') = 1 THEN 'true' ELSE 'false' END`,
}

// ProspectQueries lists the SQL the prospect mode may run, for --show-queries.
func ProspectQueries() map[string]string {
	out := map[string]string{"latency (each engine)": "SELECT 1"}
	for e, q := range columnQueries {
		out["columns ("+e+")"] = q
	}
	for e, q := range statQueries {
		out["table sizes ("+e+")"] = q
	}
	for e, q := range writeQueries {
		out["login can write ("+e+")"] = q
	}
	out["columns and sizes (bigquery)"] = "BigQuery API: list datasets and table metadata (no query, no cost)"
	return out
}

// AddProspectChecks reads the shape of a warehouse: what it is, how big, how
// fast, and how it keeps one customer's rows apart from another's.
func AddProspectChecks(ctx context.Context, conn, shape *report.Section, c *db.Conn, names redact.Namer, maxTables int) {
	where := c.Engine + " at " + c.Display
	if names.Hide {
		where = c.Engine + " (address hidden)"
	}
	conn.Add(report.Check{ID: "wh.engine", Title: "Warehouse", Status: report.Info, Detail: where})
	var cols []Column
	var stats []TableStat
	var err error
	if c.Engine == db.BigQuery {
		cols, stats, err = bigQueryCatalog(ctx, c.BQ, maxTables)
		conn.Add(report.Check{ID: "wh.version", Title: "Version", Status: report.Info, Detail: "BigQuery (managed)"})
	} else {
		warehouseVersion(ctx, conn, c)
		latency(ctx, conn, c)
		_ = c.ReadOnly(ctx, func(q db.Querier) error {
			canWrite(ctx, conn, q, c.Engine)
			cols, err = readColumns(ctx, q, c.Engine)
			if sq, ok := statQueries[c.Engine]; ok {
				stats = readStats(ctx, q, sq)
			}
			return nil
		})
	}
	if err != nil {
		shape.Add(report.Check{ID: "shape.columns", Title: "Tables and columns", Status: report.Fail, Detail: "could not read the catalog: " + err.Error(),
			Fix: "Give the login read access to information_schema (or the catalog) for the schemas Databrain should see."})
		return
	}
	Analyse(shape, cols, stats, names)
}

func warehouseVersion(ctx context.Context, s *report.Section, c *db.Conn) {
	q := map[string]string{
		db.Postgres: "SELECT version()", db.Cockroach: "SELECT version()", db.Redshift: "SELECT version()", db.MySQL: "SELECT version()",
		db.SQLServer: "SELECT @@VERSION", db.ClickHouse: "SELECT version()", db.Snowflake: "SELECT current_version()", db.Databricks: "SELECT current_version()",
	}[c.Engine]
	var v string
	if err := c.DB.QueryRowContext(ctx, q).Scan(&v); err != nil {
		s.Add(report.Check{ID: "wh.version", Title: "Version", Status: report.Skip, Detail: err.Error()})
		return
	}
	v = strings.SplitN(v, "\n", 2)[0]
	v = strings.SplitN(v, " on ", 2)[0]
	v = strings.SplitN(v, ", compiled", 2)[0]
	if len(v) > 120 {
		v = v[:120]
	}
	s.Add(report.Check{ID: "wh.version", Title: "Version", Status: report.Info, Detail: v})
}

func latency(ctx context.Context, s *report.Section, c *db.Conn) {
	var ds []time.Duration
	for i := 0; i < 5; i++ {
		start := time.Now()
		var x any
		if err := c.DB.QueryRowContext(ctx, "SELECT 1").Scan(&x); err != nil {
			s.Add(report.Check{ID: "wh.latency", Title: "Round trip", Status: report.Skip, Detail: err.Error()})
			return
		}
		ds = append(ds, time.Since(start))
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	med := ds[len(ds)/2]
	st := report.Pass
	fix := ""
	if med > 500*time.Millisecond {
		st, fix = report.Warn, "Slow from here. Dashboards run many small queries: check the region and network path from where Databrain will run."
	}
	s.Add(report.Check{ID: "wh.latency", Title: "Round trip (SELECT 1)", Status: st,
		Detail: fmt.Sprintf("median %d ms, best %d ms, worst %d ms", med.Milliseconds(), ds[0].Milliseconds(), ds[len(ds)-1].Milliseconds()), Fix: fix})
}

func canWrite(ctx context.Context, s *report.Section, q db.Querier, engine string) {
	wq, ok := writeQueries[engine]
	if !ok {
		s.Add(report.Check{ID: "wh.login", Title: "This login", Status: report.Skip, Detail: "write access not checked on " + engine})
		return
	}
	r, err := db.Rows(ctx, q, 100, wq)
	if err != nil {
		s.Add(report.Check{ID: "wh.login", Title: "This login", Status: report.Skip, Detail: "could not check: " + err.Error()})
		return
	}
	writes := false
	if engine == db.MySQL {
		for _, row := range r {
			g := strings.ToUpper(strings.Join(row, " "))
			if strings.Contains(g, "ALL PRIVILEGES") || strings.Contains(g, "INSERT") || strings.Contains(g, "UPDATE") || strings.Contains(g, "DELETE") {
				writes = true
			}
		}
	} else if len(r) > 0 && len(r[0]) > 0 {
		writes = r[0][0] == "true" || r[0][0] == "1"
	}
	if writes {
		s.Add(report.Check{ID: "wh.login", Title: "This login", Status: report.Warn, Detail: "can change data",
			Fix: "Give Databrain a read-only login. This tool only reads, but Databrain never needs write access."})
		return
	}
	s.Add(report.Check{ID: "wh.login", Title: "This login", Status: report.Pass, Detail: "read-only"})
}

func readColumns(ctx context.Context, q db.Querier, engine string) ([]Column, error) {
	cq, ok := columnQueries[engine]
	if !ok {
		return nil, fmt.Errorf("no catalog query for %s", engine)
	}
	r, err := db.Rows(ctx, q, 300000, cq)
	if err != nil {
		return nil, err
	}
	out := make([]Column, 0, len(r))
	for _, x := range r {
		out = append(out, Column{x[0], x[1], x[2], x[3]})
	}
	return out, nil
}

func readStats(ctx context.Context, q db.Querier, sq string) []TableStat {
	r, err := db.Rows(ctx, q, 100000, sq)
	if err != nil {
		return nil
	}
	out := make([]TableStat, 0, len(r))
	for _, x := range r {
		rows, _ := strconv.ParseFloat(x[2], 64)
		bytes, _ := strconv.ParseFloat(x[3], 64)
		out = append(out, TableStat{x[0], x[1], int64(rows), int64(bytes)})
	}
	return out
}

func bigQueryCatalog(ctx context.Context, bq *bigquery.Client, maxTables int) ([]Column, []TableStat, error) {
	var cols []Column
	var stats []TableStat
	it := bq.Datasets(ctx)
	n := 0
	for {
		ds, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return cols, stats, err
		}
		ti := ds.Tables(ctx)
		for {
			t, err := ti.Next()
			if err == iterator.Done {
				break
			}
			if err != nil {
				return cols, stats, err
			}
			if n >= maxTables {
				return cols, stats, nil
			}
			n++
			md, err := t.Metadata(ctx)
			if err != nil {
				continue
			}
			stats = append(stats, TableStat{ds.DatasetID, t.TableID, int64(md.NumRows), md.NumBytes})
			for _, f := range md.Schema {
				cols = append(cols, Column{ds.DatasetID, t.TableID, f.Name, string(f.Type)})
			}
		}
	}
	return cols, stats, nil
}
