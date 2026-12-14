package report

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"sort"
	"strconv"
	"strings"
)

//go:embed page.html.tmpl
var pageSrc string

var page = template.Must(template.New("r").Funcs(template.FuncMap{
	"inc":      func(i int) int { return i + 1 },
	"index_ok": func(b []bool, i int) bool { return i < len(b) && b[i] },
}).Parse(pageSrc))

func writeHTML(w io.Writer, r *Report) error { return page.Execute(w, buildView(r)) }

// view is everything the page shows, worked out in Go so the template stays plain.
type view struct {
	Mode, Question, When, Meta string
	Verdict                    Verdict
	Counts                     string
	NotChecked                 []Check
	Items                      []item
	Facts                      []fact
	Tables                     []*table
	Next                       []string
	Sections                   []sectionView
	Total                      int
}

type item struct {
	Check
	Tag, Class string
	Table      *table
}

type fact struct{ Label, Value, Sub, Tag, Class string }

type table struct {
	Title, Note, Count string
	Head               []string
	Num                []bool // right-align this column (numbers)
	Keep               []bool // never wrap this column (short codes such as tags)
	Rows               [][]string
}

type row struct {
	Check
	Label, Class string
	Table        *table
	Raw          string
}

type sectionView struct {
	Name string
	Rows []row
}

var questions = map[string]string{
	"install":  "Can Databrain run on this machine?",
	"upgrade":  "Can this install upgrade to Databrain 2.0.0?",
	"prospect": "Is this warehouse a fit for Databrain?",
}

func buildView(r *Report) view {
	v := view{Mode: r.Mode, Question: questions[r.Mode], Verdict: Decide(r)}
	v.When = r.StartedAt.Format("2 Jan 2006, 15:04 UTC")
	meta := []string{fmt.Sprintf("Took %.1f s", float64(r.DurationMS)/1000), "databrain-check " + r.ToolVersion}
	if d := r.Options["database"]; d != "" && r.Mode != "prospect" {
		meta = append(meta, "Database: "+d)
	}
	if r.Options["hideNames"] == "true" {
		meta = append(meta, "Schema and table names are hidden")
	}
	v.Meta = strings.Join(meta, ". ") + "."

	byID := map[string]Check{}
	for _, s := range r.Sections {
		sv := sectionView{Name: s.Name}
		for _, c := range s.Checks {
			if _, ok := byID[c.ID]; !ok {
				byID[c.ID] = c
			}
			if c.Status == Skip {
				v.NotChecked = append(v.NotChecked, c)
			}
			rw := row{Check: c, Label: statusWord(c.Status, r.Mode), Class: strings.ToLower(string(c.Status))}
			if c.Data != nil {
				rw.Table = dataTable(c)
				rw.Raw = pretty(c.Data)
			}
			sv.Rows = append(sv.Rows, rw)
			v.Total++
		}
		v.Sections = append(v.Sections, sv)
	}
	v.Counts = counts(r.Summary, r.Mode)

	for _, c := range v.Verdict.Items {
		it := item{Check: c, Tag: statusWord(c.Status, r.Mode), Class: strings.ToLower(string(c.Status))}
		if c.Status == Info {
			it.Tag, it.Class = "Ask", "info"
		}
		if c.Data != nil && c.ID != "shape.tenancy" {
			it.Table = dataTable(c)
		}
		v.Items = append(v.Items, it)
	}

	switch r.Mode {
	case "prospect":
		v.Facts, v.Tables = prospectFacts(byID)
	case "upgrade":
		v.Facts, v.Tables = upgradeFacts(r, byID)
	default:
		v.Facts, v.Tables = installFacts(r, byID)
	}

	v.Next = []string{"Send report.json, next to this file, to your Databrain contact."}
	if r.Mode == "upgrade" {
		v.Next = append(v.Next, "Open runbook.md, next to this file. It has the upgrade steps for this install, with your names filled in.")
	}
	var first []string
	if len(v.Items) > 0 {
		first = append(first, "Fix the items under \"What to fix first\", then run the check again.")
	}
	if v.Verdict.Level == Partial {
		for _, c := range v.NotChecked {
			if strings.HasPrefix(c.ID, "db.") && c.Fix != "" {
				first = append(first, "To finish the check: "+c.Fix)
				break
			}
		}
		if byID["platform.found"].Fix != "" && byID["platform.found"].Data == nil {
			first = append(first, "To finish the check: "+byID["platform.found"].Fix)
		}
	}
	v.Next = append(first, v.Next...)
	return v
}

// statusWord is the plain word printed next to every status colour.
func statusWord(s Status, mode string) string {
	switch s {
	case Fail:
		return "Blocker"
	case Warn:
		if mode == "prospect" {
			return "Sort out"
		}
		return "To fix"
	case Pass:
		return "OK"
	case Skip:
		return "Not checked"
	}
	return "Fact"
}

func counts(m map[Status]int, mode string) string {
	var p []string
	add := func(n int, one, many string) {
		if n > 0 {
			p = append(p, plural(n, one, many))
		}
	}
	add(m[Fail], "blocker", "blockers")
	if mode == "prospect" {
		add(m[Warn], "thing to sort out", "things to sort out")
	} else {
		add(m[Warn], "item to fix", "items to fix")
	}
	add(m[Pass], "passed", "passed")
	add(m[Info], "fact", "facts")
	add(m[Skip], "not checked", "not checked")
	return strings.Join(p, ", ")
}

// factFor makes one "What we found" line from a check, or false when the run has no such check.
func factFor(byID map[string]Check, id, label string) (fact, bool) {
	return factIn("", byID, id, label)
}

func factIn(mode string, byID map[string]Check, id, label string) (fact, bool) {
	c, ok := byID[id]
	if !ok || c.Status == Skip || c.Detail == "" {
		return fact{}, false
	}
	if label == "" {
		label = c.Title
	}
	f := fact{Label: label, Value: c.Detail}
	if c.Status == Fail || c.Status == Warn {
		f.Tag, f.Class = statusWord(c.Status, mode), strings.ToLower(string(c.Status))
	}
	return f, true
}

func addFacts(dst []fact, byID map[string]Check, pairs ...string) []fact {
	for i := 0; i+1 < len(pairs); i += 2 {
		if f, ok := factFor(byID, pairs[i], pairs[i+1]); ok {
			dst = append(dst, f)
		}
	}
	return dst
}

func prospectFacts(byID map[string]Check) ([]fact, []*table) {
	var fs []fact
	fs = addFacts(fs, byID, "wh.version", "Warehouse")
	if f, ok := factFor(byID, "wh.engine", "Address"); ok {
		if _, after, cut := strings.Cut(f.Value, " at "); cut {
			f.Value = after
		}
		fs = append(fs, f)
	}
	fs = addFacts(fs, byID, "shape.size", "Size")
	if c, ok := byID["shape.tenancy"]; ok {
		fs = append(fs, tenancyFact(c))
	}
	fs = addFacts(fs, byID, "shape.time", "Date and time columns")
	if f, ok := factFor(byID, "shape.json", "JSON columns"); ok {
		fs = append(fs, f)
	} else if _, ok := byID["shape.size"]; ok && byID["shape.size"].Status == Info {
		fs = append(fs, fact{Label: "JSON columns", Value: "none found"})
	}
	fs = addFacts(fs, byID, "wh.latency", "Round trip")
	if f, ok := factIn("prospect", byID, "wh.login", "Login"); ok {
		fs = append(fs, f)
	}
	var ts []*table
	if c, ok := byID["shape.largest"]; ok {
		if t := dataTable(c); t != nil {
			t.Title = "Largest tables"
			t.Note = "Row counts and sizes are the database's own estimates. The tool never counts rows."
			ts = append(ts, t)
		}
	}
	return fs, ts
}

// tenancyFact says how the warehouse keeps customers apart, and which Databrain
// tenancy that maps to.
func tenancyFact(c Check) fact {
	var t struct {
		Pattern     string  `json:"pattern"`
		Column      string  `json:"column"`
		Share       float64 `json:"share"`
		Tables      int     `json:"tablesWithColumn"`
		SchemaCount int     `json:"schemasWithSameTables"`
	}
	decode(c.Data, &t)
	f := fact{Label: "How customers are kept apart"}
	switch {
	case t.Pattern == "column" && t.Column != "":
		f.Value = fmt.Sprintf("A shared column, %s, in %s (%.0f%% of all tables).", t.Column, plural(t.Tables, "table", "tables"), t.Share*100)
		f.Sub = "In Databrain: table tenancy. Databrain adds one filter on " + t.Column + " for each customer."
	case t.Pattern == "schema":
		f.Value = fmt.Sprintf("One schema per customer: %d schemas hold the same tables.", t.SchemaCount)
		f.Sub = "In Databrain: database tenancy. Databrain picks the schema for each customer."
	case tenancyPattern(c) == "none":
		f.Value = "Not clear from the table and column names."
		f.Sub = "In Databrain: we agree on it with you on the call."
		f.Tag, f.Class = "Ask", "info"
	default:
		f.Value = c.Detail
	}
	f.Sub = strings.TrimSpace(f.Sub + " This is a guess from names only.")
	return f
}

func machineFacts(fs []fact, byID map[string]Check) []fact {
	fs = addFacts(fs, byID, "cloud.where", "Where it runs", "host.platform", "Machine")
	var size []string
	for _, id := range []string{"host.cpu", "host.memory", "host.disk"} {
		if c, ok := byID[id]; ok && c.Status != Skip {
			d := c.Detail
			if id == "host.memory" {
				d += " memory"
			}
			if id == "host.disk" {
				d, _, _ = strings.Cut(d, " on ")
				d = strings.Replace(d, " free of ", " disk free of ", 1)
			}
			if c.Status == Fail || c.Status == Warn {
				d += " (" + strings.ToLower(statusWord(c.Status, "")) + ")"
			}
			size = append(size, d)
		}
	}
	if len(size) > 0 {
		fs = append(fs, fact{Label: "Size", Value: strings.Join(size, ", ")})
	}
	return fs
}

// networkFact sums up the reachability checks in one line.
func networkFact(r *Report) (fact, bool) {
	var ok, bad []string
	worst := Pass
	for _, s := range r.Sections {
		for _, c := range s.Checks {
			if !strings.HasPrefix(c.ID, "net.") || c.ID == "net.app" {
				continue
			}
			host := strings.TrimPrefix(c.ID, "net.")
			if c.Status == Pass {
				ok = append(ok, host)
				continue
			}
			bad = append(bad, host)
			if c.Status == Fail || worst != Fail {
				worst = c.Status
			}
		}
	}
	if len(ok)+len(bad) == 0 {
		return fact{}, false
	}
	f := fact{Label: "Network"}
	if len(bad) == 0 {
		f.Value = fmt.Sprintf("Reaches all %d hosts Databrain uses: %s.", len(ok), strings.Join(ok, ", "))
		return f, true
	}
	f.Value = "Cannot reach " + strings.Join(bad, ", ") + "."
	if len(ok) > 0 {
		f.Value += " Reaches " + strings.Join(ok, ", ") + "."
	}
	if worst == Fail || worst == Warn {
		f.Tag, f.Class = statusWord(worst, ""), strings.ToLower(string(worst))
	}
	return f, true
}

func installFacts(r *Report, byID map[string]Check) ([]fact, []*table) {
	fs := machineFacts(nil, byID)
	fs = addFacts(fs, byID, "tools.runtime", "Container platform", "tools.compose", "Docker Compose", "tools.helm", "Helm")
	if c, ok := byID["platform.existing"]; ok {
		fs = append(fs, fact{Label: "Databrain already here", Value: c.Detail + ".", Sub: c.Fix})
	}
	fs = addFacts(fs, byID, "db.version", "App database", "db.vector", "pgvector", "db.create", "Can create tables",
		"db.read_committed", "Read committed", "db.empty", "Database is empty", "db.pooler", "Connection pooler")
	if f, ok := networkFact(r); ok {
		fs = append(fs, f)
	}
	fs = addFacts(fs, byID, "net.app", "Your Databrain address")
	return fs, nil
}

func upgradeFacts(r *Report, byID map[string]Check) ([]fact, []*table) {
	var fs []fact
	fs = addFacts(fs, byID, "platform.version", "Databrain version")
	var ts []*table
	if c, ok := byID["platform.found"]; ok {
		if c.Data == nil {
			fs = append(fs, fact{Label: "Services", Value: c.Detail, Sub: c.Fix})
		} else if t := dataTable(c); t != nil {
			fs = append(fs, fact{Label: "Services", Value: servicesSummary(c)})
			t.Title = "Databrain services"
			ts = append(ts, t)
		}
	}
	fs = addFacts(fs, byID, "platform.helm", "Helm", "platform.hosted_app_url", "HOSTED_APP_URL",
		"platform.registry", "Image registry", "platform.engine", "App database images", "platform.keycloak", "Sign-in",
		"db.version", "App database", "db.migrations", "Migration version", "db.counts", "Your Databrain data",
		"db.size", "Database size", "db.can_write", "Database login")
	fs = machineFacts(fs, byID)
	if f, ok := networkFact(r); ok {
		fs = append(fs, f)
	}
	fs = addFacts(fs, byID, "net.app", "Your Databrain address")
	if c, ok := byID["platform.helm"]; ok && c.Data != nil {
		if t := dataTable(c); t != nil {
			t.Title = "Helm releases"
			ts = append(ts, t)
		}
	}
	return fs, ts
}

func servicesSummary(c Check) string {
	var svcs []struct {
		Platform, Group string
	}
	decode(c.Data, &svcs)
	where := map[string]bool{}
	var places []string
	for _, s := range svcs {
		k := s.Platform + " " + s.Group
		if !where[k] {
			where[k] = true
			places = append(places, k)
		}
	}
	sort.Strings(places)
	return fmt.Sprintf("%s in %s.", plural(len(svcs), "service", "services"), strings.Join(places, ", "))
}

// dataTable renders the known data shapes as a table. It returns nil when the
// shape is unknown; the page then shows only the raw data.
func dataTable(c Check) *table {
	t := shapeTable(c)
	if t != nil {
		t.Count = plural(len(t.Rows), "row", "rows")
	}
	return t
}

func shapeTable(c Check) *table {
	switch c.ID {
	case "shape.largest":
		var rows []struct {
			Table       string `json:"table"`
			Rows, Bytes int64
		}
		if !decode(c.Data, &rows) || len(rows) == 0 {
			return nil
		}
		t := &table{Head: []string{"Table", "Rows (about)", "Size (about)"}, Num: []bool{false, true, true}}
		for _, x := range rows {
			t.Rows = append(t.Rows, []string{x.Table, thousands(x.Rows), bytesHuman(x.Bytes)})
		}
		return t
	case "shape.tenancy":
		var x struct {
			Candidates map[string]float64 `json:"candidates"`
		}
		if !decode(c.Data, &x) || len(x.Candidates) == 0 {
			return nil
		}
		names := make([]string, 0, len(x.Candidates))
		for k := range x.Candidates {
			names = append(names, k)
		}
		sort.Slice(names, func(i, j int) bool {
			if x.Candidates[names[i]] != x.Candidates[names[j]] {
				return x.Candidates[names[i]] > x.Candidates[names[j]]
			}
			return names[i] < names[j]
		})
		t := &table{Head: []string{"Tenant column looked for", "Share of tables"}, Num: []bool{false, true}}
		for _, n := range names {
			t.Rows = append(t.Rows, []string{n, fmt.Sprintf("%.0f%%", x.Candidates[n]*100)})
		}
		return t
	case "platform.found":
		var svcs []struct {
			Platform, Group, Name, Component, Image, Registry, Tag string
			Replicas                                               int
		}
		if !decode(c.Data, &svcs) || len(svcs) == 0 {
			return nil
		}
		t := &table{Head: []string{"Where", "Service", "Image", "Tag", "Count"}, Num: []bool{false, false, false, false, true},
			Keep: []bool{false, false, false, true, true}}
		for _, s := range svcs {
			img := s.Image
			if s.Registry != "" {
				img = s.Registry + "/" + s.Image
			}
			t.Rows = append(t.Rows, []string{s.Platform + " " + s.Group, s.Name, img, s.Tag, orDash(CountLabel(s.Platform, s.Name, s.Replicas))})
		}
		return t
	case "platform.helm":
		var rels []struct {
			Name, Namespace, Chart, ChartVersion, AppVersion, Status string
		}
		if !decode(c.Data, &rels) || len(rels) == 0 {
			return nil
		}
		t := &table{Head: []string{"Release", "Namespace", "Chart", "Chart version", "App version", "Status"}}
		for _, h := range rels {
			t.Rows = append(t.Rows, []string{h.Name, h.Namespace, h.Chart, h.ChartVersion, h.AppVersion, h.Status})
		}
		return t
	case "db.dup_tokens":
		var groups []struct {
			CompanyID string `json:"companyId"`
			Tokens    string `json:"tokens"`
		}
		if !decode(c.Data, &groups) || len(groups) == 0 {
			return nil
		}
		t := &table{Head: []string{"Company id", "Tokens with the same name"}}
		for _, g := range groups {
			t.Rows = append(t.Rows, []string{g.CompanyID, g.Tokens})
		}
		return t
	}
	// A flat object of plain values (machine, cloud, counts, platform facts) reads
	// best as a two-column table.
	var flat map[string]any
	if decode(c.Data, &flat) && len(flat) > 0 {
		keys := make([]string, 0, len(flat))
		for k, v := range flat {
			switch v.(type) {
			case map[string]any, []any:
				return nil
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		t := &table{Head: []string{"Name", "Value"}}
		for _, k := range keys {
			t.Rows = append(t.Rows, []string{k, fmt.Sprint(flat[k])})
		}
		return t
	}
	return nil
}

func pretty(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ""
	}
	return string(b)
}

func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}

func bytesHuman(n int64) string {
	f := float64(n)
	for _, u := range []string{"B", "KiB", "MiB", "GiB", "TiB"} {
		if f < 1024 {
			if u == "B" {
				return fmt.Sprintf("%.0f B", f)
			}
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1024
	}
	return fmt.Sprintf("%.1f PiB", f)
}

// CountLabel says what the service count is: Docker lists one row per running
// container; Kubernetes and ECS give the desired count. Jobs, CronJobs and
// DaemonSets have no replica count, so it is "".
func CountLabel(platform, name string, n int) string {
	switch {
	case platform == "docker":
		return strconv.Itoa(n) + " running"
	case strings.HasPrefix(name, "cronjob/"), strings.HasPrefix(name, "job/"), strings.HasPrefix(name, "daemonset/"):
		return ""
	default:
		return strconv.Itoa(n) + " desired"
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
