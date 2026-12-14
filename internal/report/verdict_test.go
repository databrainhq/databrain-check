package report

import "testing"

// TestDecide pins the verdict rules: the words a person reads first, per mode.
func TestDecide(t *testing.T) {
	c := func(id string, st Status, detail string) Check {
		return Check{ID: id, Title: id, Status: st, Detail: detail}
	}
	services := Check{ID: "platform.found", Status: Info, Detail: "kubernetes: bi: app", Data: []map[string]any{{"platform": "kubernetes"}}}
	noServices := Check{ID: "platform.found", Status: Info, Detail: "none found from this machine"}
	dbOK := c("db.version", Pass, "PostgreSQL 16.4")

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
		{"prospect good fit", "prospect", []Check{c("wh.login", Pass, "read-only"), c("shape.size", Info, "1 schemas"), c("shape.tenancy", Info, "a tenant column: tenant")}, Ready, "Good fit", 0},
		{"prospect write login", "prospect", []Check{c("wh.login", Warn, "can change data"), c("shape.size", Info, "1 schemas")}, ToFix, "Fit, with 1 thing to sort out", 1},
		{"prospect tenancy unclear", "prospect", []Check{c("wh.login", Warn, "can change data"), c("shape.size", Info, ""),
			{ID: "shape.tenancy", Status: Info, Detail: "no clear pattern from names alone", Data: map[string]any{"pattern": "none"}}}, ToFix, "Fit, with 2 things to sort out", 2},
		{"prospect cannot connect", "prospect", []Check{c("db.connect", Fail, "refused")}, Blocked, "Needs a talk with us", 1},
		{"prospect sees no tables", "prospect", []Check{c("wh.login", Pass, ""), c("shape.size", Warn, "none")}, Blocked, "Needs a talk with us", 1},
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
			for i := 1; i < len(v.Items); i++ {
				if v.Items[i-1].Status != Fail && v.Items[i].Status == Fail {
					t.Fatalf("blockers must come first: %v", v.Items)
				}
			}
		})
	}
}
