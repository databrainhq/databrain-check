package checks

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"

	"github.com/koushik-databrain/databrain-check/internal/redact"
	"github.com/koushik-databrain/databrain-check/internal/report"
)

// Column names that usually hold the customer a row belongs to.
var tenantNames = []string{
	"tenant_id", "tenantid", "tenant", "client_id", "clientid", "customer_id", "customerid",
	"account_id", "accountid", "org_id", "orgid", "organization_id", "organisation_id", "organizationid",
	"company_id", "companyid", "workspace_id", "workspaceid", "team_id", "teamid", "merchant_id",
	"store_id", "partner_id", "brand_id", "site_id", "project_id", "app_id", "business_id", "school_id",
}

var tenantSet = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range tenantNames {
		m[n] = true
	}
	return m
}()

func norm(s string) string { return strings.ToLower(strings.ReplaceAll(s, "-", "_")) }

func isTime(t string) bool {
	t = strings.ToLower(t)
	return strings.Contains(t, "date") || strings.Contains(t, "time")
}

func isJSON(t string) bool {
	t = strings.ToLower(t)
	return strings.Contains(t, "json") || strings.Contains(t, "variant") || strings.Contains(t, "object") ||
		strings.Contains(t, "struct") || strings.Contains(t, "record") || strings.Contains(t, "super") || strings.Contains(t, "map(")
}

// Tenancy is the guess of how a warehouse keeps customers apart.
type Tenancy struct {
	Pattern     string             `json:"pattern"` // column, schema, none
	Column      string             `json:"column,omitempty"`
	Share       float64            `json:"share,omitempty"`
	Tables      int                `json:"tablesWithColumn,omitempty"`
	SchemaCount int                `json:"schemasWithSameTables,omitempty"`
	Candidates  map[string]float64 `json:"candidates,omitempty"`
}

// GuessTenancy looks for a tenant column shared by many tables, or for many
// schemas that hold the same set of tables (one schema per customer).
func GuessTenancy(cols []Column) Tenancy {
	tables := map[string]bool{}
	hasCol := map[string]map[string]bool{}
	schemaTables := map[string]map[string]bool{}
	for _, c := range cols {
		key := c.Schema + "." + c.Table
		tables[key] = true
		if schemaTables[c.Schema] == nil {
			schemaTables[c.Schema] = map[string]bool{}
		}
		schemaTables[c.Schema][norm(c.Table)] = true
		n := norm(c.Name)
		if tenantSet[n] {
			if hasCol[n] == nil {
				hasCol[n] = map[string]bool{}
			}
			hasCol[n][key] = true
		}
	}
	t := Tenancy{Pattern: "none", Candidates: map[string]float64{}}
	if len(tables) == 0 {
		return t
	}

	// Schema per customer: at least 3 schemas with the same 2+ tables.
	sig := map[string]int{}
	for _, ts := range schemaTables {
		if len(ts) < 2 {
			continue
		}
		var names []string
		for n := range ts {
			names = append(names, n)
		}
		sort.Strings(names)
		h := sha256.Sum256([]byte(strings.Join(names, ",")))
		sig[string(h[:])]++
	}
	best := 0
	for _, n := range sig {
		best = max(best, n)
	}

	var bestCol string
	var bestN int
	for n, set := range hasCol {
		share := float64(len(set)) / float64(len(tables))
		t.Candidates[n] = round2(share)
		if len(set) > bestN || (len(set) == bestN && n < bestCol) {
			bestCol, bestN = n, len(set)
		}
	}
	switch {
	case best >= 3:
		t.Pattern, t.SchemaCount = "schema", best
	case (bestN >= 3 && float64(bestN)/float64(len(tables)) >= 0.3) || (bestN >= 1 && float64(bestN)/float64(len(tables)) >= 0.5):
		t.Pattern, t.Column, t.Tables, t.Share = "column", bestCol, bestN, round2(float64(bestN)/float64(len(tables)))
	}
	return t
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

// Analyse writes the shape checks for a set of catalog columns and table stats.
func Analyse(s *report.Section, cols []Column, stats []TableStat, names redact.Namer) {
	tables := map[string]bool{}
	schemas := map[string]bool{}
	timeTables := map[string]bool{}
	jsonTables := map[string]bool{}
	for _, c := range cols {
		key := c.Schema + "." + c.Table
		tables[key] = true
		schemas[c.Schema] = true
		if isTime(c.Type) {
			timeTables[key] = true
		}
		if isJSON(c.Type) {
			jsonTables[key] = true
		}
	}
	var rows, bytes int64
	for _, st := range stats {
		rows += st.Rows
		bytes += st.Bytes
	}
	if len(tables) == 0 {
		s.Add(report.Check{ID: "shape.size", Title: "Tables this login can see", Status: report.Warn, Detail: "none",
			Fix: "Grant the login read access to the schemas Databrain should use."})
		return
	}
	sizeDetail := fmt.Sprintf("%d schemas, %d tables and views, %d columns", len(schemas), len(tables), len(cols))
	if len(stats) > 0 {
		sizeDetail += fmt.Sprintf("; about %s rows and %s (catalog estimates)", human(rows), humanBytes(bytes))
	}
	s.Add(report.Check{ID: "shape.size", Title: "Tables this login can see", Status: report.Info, Detail: sizeDetail})

	if len(stats) > 0 {
		sort.Slice(stats, func(i, j int) bool { return stats[i].Rows > stats[j].Rows })
		var top []map[string]any
		for _, st := range stats[:min(10, len(stats))] {
			top = append(top, map[string]any{"table": names.Name(st.Schema) + "." + names.Name(st.Table), "rows": st.Rows, "bytes": st.Bytes})
		}
		s.Add(report.Check{ID: "shape.largest", Title: "Largest tables", Status: report.Info,
			Detail: fmt.Sprintf("largest has about %s rows", human(stats[0].Rows)), Data: top})
	}

	ten := GuessTenancy(cols)
	switch ten.Pattern {
	case "column":
		s.Add(report.Check{ID: "shape.tenancy", Title: "How customers are kept apart (guess)", Status: report.Info,
			Detail: fmt.Sprintf("a tenant column: %s is in %d of %d tables (%.0f%%). Fits Databrain table tenancy: one filter on that column per customer.",
				ten.Column, ten.Tables, len(tables), ten.Share*100), Data: ten})
	case "schema":
		s.Add(report.Check{ID: "shape.tenancy", Title: "How customers are kept apart (guess)", Status: report.Info,
			Detail: fmt.Sprintf("one schema per customer: %d schemas hold the same set of tables. Fits Databrain database tenancy: Databrain picks the schema per customer.",
				ten.SchemaCount), Data: ten})
	default:
		s.Add(report.Check{ID: "shape.tenancy", Title: "How customers are kept apart (guess)", Status: report.Info,
			Detail: "no clear pattern from names alone. Ask on the call how one customer's rows are kept apart (a column, a schema, a database, or a separate warehouse).",
			Data:   ten})
	}

	s.Add(report.Check{ID: "shape.time", Title: "Tables with a date or time column", Status: report.Info,
		Detail: fmt.Sprintf("%d of %d: these can drive time charts and date filters", len(timeTables), len(tables))})
	if len(jsonTables) > 0 {
		s.Add(report.Check{ID: "shape.json", Title: "Tables with JSON or nested columns", Status: report.Info,
			Detail: fmt.Sprintf("%d: nested fields may need a view or a flattened model for charts", len(jsonTables))})
	}
}

func human(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func humanBytes(n int64) string {
	f := float64(n)
	for _, u := range []string{"B", "KiB", "MiB", "GiB", "TiB"} {
		if f < 1024 {
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1024
	}
	return fmt.Sprintf("%.1f PiB", f)
}
