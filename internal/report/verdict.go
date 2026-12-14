package report

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// Level is the kind of answer a verdict gives. The HTML page colours it, and
// always prints the words too.
type Level string

const (
	Ready   Level = "ready"   // nothing to fix
	ToFix   Level = "fix"     // works after the listed fixes
	Blocked Level = "blocked" // at least one blocker
	Partial Level = "partial" // the main part could not be checked
	Already Level = "already" // upgrade only: already on 2.x
)

// Verdict is the one answer a person needs from a run.
type Verdict struct {
	Level Level
	Title string // for example "Ready after 2 fixes"
	Line  string // one short sentence under the title
	// Items is what to fix first: blockers, then warnings, then (prospect only)
	// what to agree on the call. Each item is a copy of its check.
	Items []Check
}

// Decide turns a finished report into its verdict. The rules per mode:
//
//	install:  FAIL -> Not ready; app database not checked (no URL, its checks
//	          did not run, or one of them could not run) -> Not fully checked;
//	          WARN -> Ready after N fixes; else Ready to install.
//	upgrade:  platform.version says "already on 2.x" (and the service list is
//	          complete) -> Already on 2.x; FAIL -> Not ready; app database not
//	          checked, no Databrain services found, an unfinished ECS check, or
//	          more than one install -> Not fully checked; WARN -> Ready after N
//	          fixes; else Ready to upgrade to 2.0.0.
//	prospect: FAIL, or no tables visible (shape.size WARN) -> Needs a talk with us;
//	          WARN or no clear tenancy -> Fit, with N things to sort out;
//	          else Good fit.
func Decide(r *Report) Verdict {
	var fails, warns, dbSkips []Check
	var byID = map[string]Check{}
	noDBURL := false
	for _, s := range r.Sections {
		for _, c := range s.Checks {
			if _, seen := byID[c.ID]; !seen {
				byID[c.ID] = c
			}
			switch c.Status {
			case Fail:
				fails = append(fails, c)
			case Warn:
				warns = append(warns, c)
			case Skip:
				switch {
				case c.ID == "db.skipped":
					noDBURL = true
				case strings.HasPrefix(c.ID, "db."):
					dbSkips = append(dbSkips, c)
				}
			}
		}
	}
	items := append(append([]Check{}, fails...), warns...)
	n := len(items)
	v := Verdict{Items: items}
	// The database checks ran only when the database answered its first query.
	dbv, sawDBV := byID["db.version"]
	db := dbState{noURL: noDBURL, skipped: dbSkips, ran: sawDBV && dbv.Status != Skip}

	switch r.Mode {
	case "prospect":
		if t, ok := byID["shape.tenancy"]; ok && t.Status == Info && tenancyPattern(t) == "none" {
			t.Fix = "Tell us on the call how one customer's rows are kept apart: a column, a schema, a database or a separate warehouse."
			v.Items = append(v.Items, t)
		}
		size, sawSize := byID["shape.size"]
		switch {
		case len(fails) > 0 || (sawSize && size.Status == Warn):
			v.Level, v.Title = Blocked, "Needs a talk with us"
			v.Line = "We could not read enough of this warehouse to judge the fit. Fix the items below, or talk to us."
		case len(v.Items) > 0:
			v.Level, v.Title = ToFix, fmt.Sprintf("Fit, with %s to sort out", plural(len(v.Items), "thing", "things"))
			v.Line = "Databrain can work with this warehouse. Sort out the items below before the trial."
		default:
			v.Level, v.Title = Ready, "Good fit"
			v.Line = "Databrain can work with this warehouse as it is."
		}
	case "upgrade":
		pv, hasVersion := byID["platform.version"]
		found, hasFound := byID["platform.found"]
		noServices := !hasFound || found.Data == nil
		// A platform scan that did not finish (ECS or Kubernetes) may have missed services.
		var scans []Check
		var scanNames []string
		for _, p := range []struct{ id, name string }{{"platform.ecs", "Amazon ECS"}, {"platform.kubernetes", "Kubernetes"}} {
			if c, ok := byID[p.id]; ok && c.Status == Skip {
				scans = append(scans, c)
				scanNames = append(scanNames, p.name)
			}
		}
		ecsUnfinished := len(scans) > 0
		scanWhat := strings.Join(scanNames, " and ")
		installs := installsOf(found)
		already := hasVersion && pv.Status == Pass && strings.HasSuffix(pv.Detail, "already on 2.x")
		var why, next []string
		if noServices {
			why = append(why, "no Databrain services were found from here")
		}
		if ecsUnfinished {
			why = append(why, "the "+scanWhat+" check did not finish, so the list of services may be incomplete")
			next = append(next, "Give the read access the "+scanWhat+" item says, then run the check again.")
		}
		if len(installs) > 1 {
			why = append(why, manyInstalls(installs, r.Options["database"], db))
			next = append(next, "Run the check once per install, with that install's app database in DATABRAIN_CHECK_DB_URL.")
		}
		w, nx := db.missing("most upgrade checks need it",
			"Run the check again with DATABRAIN_CHECK_DB_URL set to the app database (a read-only login is enough).")
		why = append(why, w...)
		if len(installs) <= 1 || !db.noURL { // with many installs, the line above already says which URL to set
			next = append(next, nx...)
		}
		switch {
		case already && !ecsUnfinished:
			v.Level, v.Title = Already, "Already on 2.x"
			v.Line = "This install already runs Databrain 2. There is no 2.0.0 upgrade to do."
		case already:
			v.Level, v.Title = Partial, "Not fully checked"
			v.Items = append(v.Items, scans...)
			v.Line = "The services found run Databrain 2, but the " + scanWhat + " check did not finish, so some services may not have been read. " +
				"Give the read access the " + scanWhat + " item says, then run the check again."
		case len(fails) > 0:
			v.Level, v.Title = Blocked, "Not ready"
			v.Line = fmt.Sprintf("%s must be fixed before the upgrade to 2.0.0.", plural(len(fails), "blocker", "blockers"))
			v.Items = append(v.Items, db.skipped...)
		case len(why) > 0:
			v.Level, v.Title = Partial, "Not fully checked"
			v.Items = append(v.Items, scans...)
			if len(next) == 0 {
				next = []string{"Run the check again to finish."}
			}
			v.Line = "Nothing blocks the upgrade so far, but " + strings.Join(why, "; ") + ". " + strings.Join(uniqStrings(next), " ")
			v.Items = append(v.Items, db.skipped...)
		case n > 0:
			v.Level, v.Title = ToFix, fmt.Sprintf("Ready after %s", plural(n, "fix", "fixes"))
			v.Line = "This install can upgrade to 2.0.0 after the items below."
		default:
			v.Level, v.Title = Ready, "Ready to upgrade to 2.0.0"
			v.Line = "Every check for the 2.0.0 upgrade passed."
		}
	default: // install
		why, next := db.missing("a new install needs it",
			"Run the check again with DATABRAIN_CHECK_DB_URL set to the empty database Databrain will use, with the login Databrain will use.")
		switch {
		case len(fails) > 0:
			v.Level, v.Title = Blocked, "Not ready"
			v.Line = fmt.Sprintf("%s must be fixed before you install Databrain.", plural(len(fails), "blocker", "blockers"))
			v.Items = append(v.Items, db.skipped...)
		case len(why) > 0:
			v.Level, v.Title = Partial, "Not fully checked"
			v.Line = "This machine can run Databrain, but " + strings.Join(why, "; ") + ". " + strings.Join(next, " ")
			v.Items = append(v.Items, db.skipped...)
		case n > 0:
			v.Level, v.Title = ToFix, fmt.Sprintf("Ready after %s", plural(n, "fix", "fixes"))
			v.Line = "This machine can run Databrain after the items below."
		default:
			v.Level, v.Title = Ready, "Ready to install"
			v.Line = "Every check for a new Databrain install passed."
		}
	}
	return v
}

// dbState is what the report shows about the app database checks.
type dbState struct {
	noURL   bool    // no database was given (db.skipped)
	ran     bool    // the database answered its first check (db.version)
	skipped []Check // single db.* checks that could not run
}

// missing says what is missing from the database checks, and what to do next.
// need is why the checks matter, and setURL the step, for the "no URL" case.
func (d dbState) missing(need, setURL string) (why, next []string) {
	switch {
	case d.noURL:
		why = append(why, "the app database was not checked, and "+need)
		next = append(next, setURL)
	case !d.ran:
		why = append(why, "the app database checks did not run")
		next = append(next, "Read the App database and Connect sections, fix what they say, then run the check again.")
	case len(d.skipped) > 0:
		var ids []string
		for _, c := range d.skipped {
			ids = append(ids, c.Title)
		}
		why = append(why, plural(len(d.skipped), "app database check", "app database checks")+" could not run ("+strings.Join(ids, ", ")+")")
		next = append(next, "The database URL works: give its login the access the items below need, or run their queries by hand, then run the check again.")
	}
	return why, next
}

// install is one Databrain install the check found: a Compose project, a
// namespace or an ECS cluster.
type install struct {
	Platform, Group string
	// DB is Hasura's database (host:port/name), when its URL settles it and
	// every serving Hasura of the install names the same one.
	DB string
	// hasuraSeen and conflict track the serving Hasuras read so far.
	hasuraSeen, conflict bool
}

// installsOf lists the installs in platform.found, sorted by platform and name.
func installsOf(found Check) []install {
	var svcs []struct {
		Platform  string            `json:"platform"`
		Group     string            `json:"group"`
		Component string            `json:"component"`
		Kind      string            `json:"kind"`
		Init      bool              `json:"init"`
		Env       map[string]string `json:"envValues"`
	}
	if !decode(found.Data, &svcs) {
		return nil
	}
	byKey := map[string]*install{}
	var keys []string
	for _, s := range svcs {
		k := s.Platform + "\x00" + s.Group
		in := byKey[k]
		if in == nil {
			in = &install{Platform: s.Platform, Group: s.Group}
			byKey[k] = in
			keys = append(keys, k)
		}
		serving := !s.Init && s.Kind != "job" && s.Kind != "cronjob"
		if (s.Component == "hasura" || s.Component == "hasura-cdb") && serving && !in.conflict {
			db := ""
			if ep, name, ok := DBEndpoint(s.Env["HASURA_GRAPHQL_DATABASE_URL"]); ok && ep != "" && name != "" {
				db = ep + "/" + name
			}
			switch {
			case !in.hasuraSeen:
				in.DB, in.hasuraSeen = db, true
			case db != in.DB: // two serving Hasuras on different (or unclear) databases: unproven
				in.DB, in.conflict = "", true
			}
		}
	}
	sort.Strings(keys)
	out := make([]install, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	return out
}

// manyInstalls says which install the one database check covered, if any.
func manyInstalls(ins []install, checked string, db dbState) string {
	var names []string
	for _, in := range ins {
		names = append(names, in.Platform+" `"+in.Group+"`")
	}
	head := fmt.Sprintf("the check found %d installs (%s)", len(ins), strings.Join(names, ", "))
	if db.noURL || !db.ran {
		return head + ", and each needs its own database check"
	}
	ep, name, ok := DBEndpoint(checked)
	var covered []string
	if ok && ep != "" && name != "" {
		for i, in := range ins {
			if in.DB == ep+"/"+name {
				covered = append(covered, names[i])
			}
		}
	}
	// Only one match proves anything: a short host name such as "db" can reach a
	// different server from each namespace or Compose project.
	if len(covered) != 1 {
		return head + " but read one app database, and could not tell which install uses it, so none of them is fully checked"
	}
	return head + " but read one app database, the one Hasura uses in " + covered[0] +
		": the other installs are not fully checked"
}

// DBEndpoint reads the server (host:port) and database name from a Postgres or
// CockroachDB URL. ok is false when the URL alone does not settle them: no host,
// several hosts, no port, or a query setting that picks another server, port or database
// (host, hostaddr, port, dbname, database, service, servicefile). The caller then
// cannot prove two URLs reach the same database. name is still set when only the
// server is unclear, so a different database name still shows.
func DBEndpoint(raw string) (endpoint, name string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" {
		return "", "", false
	}
	name = strings.Trim(u.Path, "/")
	ok = u.Host != "" && !strings.Contains(u.Host, ",")
	for k := range u.Query() {
		switch strings.ToLower(k) {
		case "dbname", "database", "service", "servicefile":
			name, ok = "", false // the name comes from elsewhere
		case "host", "hostaddr", "port":
			ok = false // the name still holds, the server does not
		}
	}
	if !ok {
		return "", name, false
	}
	// Without a port in the URL, the client picks it (pgx and libpq read PGPORT,
	// then use 5432), so the URL alone does not settle the server.
	port := u.Port()
	if port == "" {
		return "", name, false
	}
	return strings.ToLower(u.Hostname()) + ":" + port, name, true
}

func uniqStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// tenancyPattern reads the pattern ("column", "schema", "none") from a
// shape.tenancy check, from its data or, for a saved report, its text.
func tenancyPattern(c Check) string {
	switch d := c.Data.(type) {
	case map[string]any:
		if p, ok := d["pattern"].(string); ok && p != "" {
			return p
		}
	default:
		var t struct {
			Pattern string `json:"pattern"`
		}
		if decode(c.Data, &t) && t.Pattern != "" {
			return t.Pattern
		}
	}
	if strings.HasPrefix(c.Detail, "no clear pattern") {
		return "none"
	}
	return ""
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// decode reads any value (a Go struct from a live run, or a generic map from a
// saved report.json) into out through JSON, the same form report.json holds.
func decode(in, out any) bool {
	if in == nil {
		return false
	}
	b, err := json.Marshal(in)
	if err != nil {
		return false
	}
	return json.Unmarshal(b, out) == nil
}
