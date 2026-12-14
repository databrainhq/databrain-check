// Package db opens a read-only connection to the database or warehouse a
// check needs. The tool never writes: Postgres-family and MySQL sessions run in
// read-only transactions, and every query in this tool is a SELECT, SHOW or
// catalog read.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"cloud.google.com/go/bigquery"
	_ "github.com/ClickHouse/clickhouse-go/v2"
	_ "github.com/databricks/databricks-sql-go"
	_ "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/microsoft/go-mssqldb"
	_ "github.com/snowflakedb/gosnowflake"
	"google.golang.org/api/option"

	"github.com/databrainhq/databrain-check/internal/redact"
)

// Engines the tool can read.
const (
	Postgres   = "postgres"
	Cockroach  = "cockroachdb"
	Redshift   = "redshift"
	MySQL      = "mysql"
	SQLServer  = "sqlserver"
	ClickHouse = "clickhouse"
	Snowflake  = "snowflake"
	Databricks = "databricks"
	BigQuery   = "bigquery"
)

// SupportedSchemes lists the URL forms, for help text.
const SupportedSchemes = `postgres://  postgresql://  cockroachdb://  redshift://  mysql://  mariadb://
sqlserver://  clickhouse://  snowflake://  databricks://  bigquery://PROJECT?credentials=/path/key.json`

// Conn is an open connection.
type Conn struct {
	Engine  string
	Display string // the URL without user, password or secrets
	DB      *sql.DB
	BQ      *bigquery.Client
	Host    string
	Port    string
}

// Close closes the connection.
func (c *Conn) Close() {
	if c.DB != nil {
		c.DB.Close()
	}
	if c.BQ != nil {
		c.BQ.Close()
	}
}

// Open parses a URL and connects. The engine comes from the URL scheme;
// postgres:// URLs that point at CockroachDB are detected after connecting.
func Open(ctx context.Context, raw string) (*Conn, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return nil, fmt.Errorf("the database URL does not parse; expected one of:\n%s", SupportedSchemes)
	}
	c := &Conn{Display: redact.URL(raw), Host: u.Hostname(), Port: u.Port()}
	var driver, dsn string
	switch strings.ToLower(u.Scheme) {
	case "postgres", "postgresql":
		c.Engine, driver, dsn = Postgres, "pgx", raw
	case "cockroachdb", "cockroach", "crdb":
		u.Scheme = "postgresql"
		c.Engine, driver, dsn = Cockroach, "pgx", u.String()
	case "redshift":
		u.Scheme = "postgresql"
		if u.Port() == "" {
			u.Host += ":5439"
		}
		c.Engine, driver, dsn = Redshift, "pgx", u.String()
	case "mysql", "mariadb":
		pass, _ := u.User.Password()
		host := u.Host
		if u.Port() == "" {
			host += ":3306"
		}
		q := u.Query()
		q.Set("parseTime", "true")
		dsn = fmt.Sprintf("%s:%s@tcp(%s)%s?%s", u.User.Username(), pass, host, u.EscapedPath(), q.Encode())
		c.Engine, driver = MySQL, "mysql"
	case "sqlserver", "mssql", "azuresql":
		u.Scheme = "sqlserver"
		c.Engine, driver, dsn = SQLServer, "sqlserver", u.String()
	case "clickhouse":
		c.Engine, driver, dsn = ClickHouse, "clickhouse", raw
	case "snowflake":
		c.Engine, driver, dsn = Snowflake, "snowflake", strings.TrimPrefix(raw, u.Scheme+"://")
	case "databricks":
		c.Engine, driver, dsn = Databricks, "databricks", strings.TrimPrefix(raw, u.Scheme+"://")
	case "bigquery":
		c.Engine = BigQuery
		opts := []option.ClientOption{}
		if cred := u.Query().Get("credentials"); cred != "" {
			opts = append(opts, option.WithCredentialsFile(cred))
		}
		bq, err := bigquery.NewClient(ctx, u.Host, opts...)
		if err != nil {
			return nil, err
		}
		c.BQ = bq
		return c, nil
	default:
		return nil, fmt.Errorf("unknown database type %q; expected one of:\n%s", u.Scheme, SupportedSchemes)
	}
	d, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	d.SetMaxOpenConns(2)
	d.SetConnMaxLifetime(5 * time.Minute)
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := d.PingContext(pctx); err != nil {
		d.Close()
		return nil, fmt.Errorf("could not connect to %s: %w", c.Display, err)
	}
	c.DB = d
	if c.Engine == Postgres {
		var v string
		if d.QueryRowContext(pctx, "SELECT version()").Scan(&v) == nil && strings.Contains(strings.ToLower(v), "cockroach") {
			c.Engine = Cockroach
		}
		if strings.Contains(strings.ToLower(v), "redshift") {
			c.Engine = Redshift
		}
	}
	return c, nil
}

// ReadOnly runs fn in a read-only transaction where the engine has one, and
// rolls it back at the end, so nothing can be written even by mistake.
func (c *Conn) ReadOnly(ctx context.Context, fn func(q Querier) error) error {
	switch c.Engine {
	case Postgres, Cockroach, MySQL:
		tx, err := c.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer tx.Rollback()
		return fn(tx)
	default:
		return fn(c.DB)
	}
}

// Querier is a *sql.DB or *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Rows runs a query and returns every row as strings, capped at limit rows.
func Rows(ctx context.Context, q Querier, limit int, query string, args ...any) ([][]string, error) {
	qctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	rs, err := q.QueryContext(qctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	cols, err := rs.Columns()
	if err != nil {
		return nil, err
	}
	var out [][]string
	for rs.Next() {
		if limit > 0 && len(out) >= limit {
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			return out, err
		}
		row := make([]string, len(cols))
		for i, v := range vals {
			switch t := v.(type) {
			case nil:
				row[i] = ""
			case []byte:
				row[i] = string(t)
			default:
				row[i] = fmt.Sprint(t)
			}
		}
		out = append(out, row)
	}
	return out, rs.Err()
}

// Reason gives the part of a connect error a person can act on. The full
// driver error starts with the address and login, so in a terminal line
// the real cause (a quota, a wrong password, a refused host) was cut off.
// It reports whether the database itself answered.
func Reason(err error) (string, bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return "the database answered: " + pe.Message + " (" + pe.Code + ")", true
	}
	inner := err
	for {
		next := errors.Unwrap(inner)
		if next == nil {
			break
		}
		inner = next
	}
	return inner.Error(), false
}
