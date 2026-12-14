package report

import (
	"strings"
	"testing"
)

// TestDecide pins the verdict rules: the words a person reads first, per mode.
func TestDecide(t *testing.T) {
	c := func(id string, st Status, detail string) Check {
		return Check{ID: id, Title: id, Status: st, Detail: detail}
	}
	services := Check{ID: "platform.found", Status: Info, Detail: "kubernetes: bi: app", Data: []map[string]any{{"platform": "kubernetes"}}}
	noServices := Check{ID: "platform.found", Status: Info, Detail: "none found from this machine"}
	dbOK := c("db.version", Pass, "PostgreSQL 16.4")
	twoInstalls := Check{ID: "platform.found", Status: Info, Detail: "kubernetes: analytics, bi",
		Data: []map[string]any{{"platform": "kubernetes", "group": "analytics"}, {"platform": "kubernetes", "group": "bi"}}}
	ecsServices := Check{ID: "platform.found", Status: Info, Detail: "ecs: prod", Data: []map[string]any{{"platform": "ecs", "group": "prod"}}}
	canUpgrade := c("platform.version", Pass, "1.2.47: can upgrade to 2.0 directly")

	cases := []struct {
		name   string
		mode   string
		checks []Check
		level  Level
		title  string
		items  int
	}{
		{"install ready", "install", []Check{c("host.cpu", Pass, "8 vCPU"), dbOK}, Ready, "Ready to install", 0},
		{"install warns", "install", []Check{c("host.cpu", Warn, "2 vCPU"), c("db.empty", Warn, "3 tables"), dbOK}, ToFix, "Ready after 2 fixes", 2},
		{"install fail beats warn", "install", []Check{c("host.cpu", Warn, "2 vCPU"), c("host.arch", Fail, "386"), dbOK}, Blocked, "Not ready", 2},
		{"install without database", "install", []Check{c("host.cpu", Pass, ""), c("db.skipped", Skip, "no database given")}, Partial, "Not fully checked", 0},
		{"upgrade ready", "upgrade", []Check{services, c("platform.version", Pass, "1.2.47: can upgrade to 2.0 directly"), dbOK}, Ready, "Ready to upgrade to 2.0.0", 0},
		{"upgrade one fix", "upgrade", []Check{services, c("platform.hosted_app_url", Warn, "not set"), dbOK}, ToFix, "Ready after 1 fix", 1},
		{"upgrade blocker", "upgrade", []Check{services, c("db.dup_tokens", Fail, "2 groups"), dbOK}, Blocked, "Not ready", 1},
		{"upgrade already 2.x", "upgrade", []Check{services, c("platform.version", Pass, "2.0.1: already on 2.x"), c("db.dup_tokens", Fail, "2 groups")}, Already, "Already on 2.x", 1},
		{"upgrade database not given", "upgrade", []Check{services, c("db.skipped", Skip, "no database given")}, Partial, "Not fully checked", 0},
		{"upgrade database not given still lists fixes", "upgrade", []Check{services, c("net.app", Warn, "no answer"), c("db.skipped", Skip, "")}, Partial, "Not fully checked", 1},
		{"upgrade no services found", "upgrade", []Check{noServices, dbOK}, Partial, "Not fully checked", 0},
		{"upgrade two installs, one database check", "upgrade", []Check{twoInstalls, canUpgrade, dbOK}, Partial, "Not fully checked", 0},
		{"upgrade ECS check did not finish", "upgrade", []Check{ecsServices, c("platform.ecs", Skip, "could not read these services"), canUpgrade, dbOK}, Partial, "Not fully checked", 1},
		{"upgrade ECS check did not finish on 2.x", "upgrade", []Check{ecsServices, c("platform.ecs", Skip, "could not read these services"), c("platform.version", Pass, "2.0.1: already on 2.x"), dbOK}, Partial, "Not fully checked", 1},
		{"upgrade Kubernetes check did not finish", "upgrade", []Check{services, c("platform.kubernetes", Skip, "forbidden: cannot list deployments"), canUpgrade, dbOK}, Partial, "Not fully checked", 1},
		{"upgrade database answered no check", "upgrade", []Check{services, canUpgrade}, Partial, "Not fully checked", 0},
		{"upgrade database transaction failed", "upgrade", []Check{services, canUpgrade, c("db.readonly", Skip, "context deadline exceeded")}, Partial, "Not fully checked", 1},
		{"upgrade one database query skipped", "upgrade", []Check{services, canUpgrade, dbOK, c("db.vector", Skip, "permission denied")}, Partial, "Not fully checked", 1},
		{"install database answered no check", "install", []Check{c("host.cpu", Pass, "8 vCPU")}, Partial, "Not fully checked", 0},
		{"prospect good fit", "prospect", []Check{c("wh.login", Pass, "read-only"), c("shape.size", Info, "1 schemas"), c("shape.tenancy", Info, "a tenant column: tenant")}, Ready, "Good fit", 0},
		{"prospect write login", "prospect", []Check{c("wh.login", Warn, "can change data"), c("shape.size", Info, "1 schemas")}, ToFix, "Fit, with 1 thing to sort out", 1},
		{"prospect tenancy unclear", "prospect", []Check{c("wh.login", Warn, "can change data"), c("shape.size", Info, ""),
			{ID: "shape.tenancy", Status: Info, Detail: "no clear pattern from names alone", Data: map[string]any{"pattern": "none"}}}, ToFix, "Fit, with 2 things to sort out", 2},
		{"prospect cannot connect", "prospect", []Check{c("db.connect", Fail, "refused")}, Blocked, "Needs a talk with us", 1},
		{"prospect sees no tables", "prospect", []Check{c("wh.login", Pass, ""), c("shape.size", Warn, "none")}, Blocked, "Needs a talk with us", 1},
	}
	// lineHas and lineLacks pin words in the line under the title.
	lineHas := map[string]string{
		"upgrade two installs, one database check": "none of them is fully checked",
		"upgrade ECS check did not finish":         "ECS check did not finish",
	}
	lineLacks := map[string]string{
		"upgrade one database query skipped": "DATABRAIN_CHECK_DB_URL",
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := New(tc.mode, "test")
			for _, ch := range tc.checks {
				r.Section("S").Add(ch)
			}
			r.Finish()
			v := Decide(r)
			if v.Level != tc.level || v.Title != tc.title || len(v.Items) != tc.items {
				t.Fatalf("got %s %q with %d items, want %s %q with %d items", v.Level, v.Title, len(v.Items), tc.level, tc.title, tc.items)
			}
			if w, ok := lineHas[tc.name]; ok && !strings.Contains(v.Line, w) {
				t.Fatalf("line %q does not say %q", v.Line, w)
			}
			if w, ok := lineLacks[tc.name]; ok && strings.Contains(v.Line, w) {
				t.Fatalf("line %q must not say %q", v.Line, w)
			}
			for i := 1; i < len(v.Items); i++ {
				if v.Items[i-1].Status != Fail && v.Items[i].Status == Fail {
					t.Fatalf("blockers must come first: %v", v.Items)
				}
			}
		})
	}
}

// Two installs whose Hasura both name the host "db" may reach two different
// servers, so a match on both proves neither was checked.
func TestDecideSameHostInTwoInstalls(t *testing.T) {
	hasura := func(group string) map[string]any {
		return map[string]any{"platform": "kubernetes", "group": group, "component": "hasura", "kind": "deployment",
			"envValues": map[string]string{"HASURA_GRAPHQL_DATABASE_URL": "postgres://u@db:5432/databrain"}}
	}
	r := New("upgrade", "test")
	r.Options["database"] = "postgres://u@db:5432/databrain"
	s := r.Section("S")
	s.Add(Check{ID: "platform.found", Status: Info, Data: []map[string]any{hasura("analytics"), hasura("bi")}})
	s.Add(Check{ID: "platform.version", Status: Pass, Detail: "1.2.47: can upgrade to 2.0 directly"})
	s.Add(Check{ID: "db.version", Status: Pass, Detail: "PostgreSQL 16"})
	r.Finish()
	v := Decide(r)
	if v.Level != Partial || !strings.Contains(v.Line, "none of them is fully checked") {
		t.Fatalf("got %s %q, want Partial and none fully checked", v.Level, v.Line)
	}
}
