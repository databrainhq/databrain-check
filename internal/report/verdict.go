package report

import (
	"encoding/json"
	"fmt"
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
//	install:  FAIL -> Not ready; db.* skipped -> Not fully checked;
//	          WARN -> Ready after N fixes; else Ready to install.
//	upgrade:  platform.version says "already on 2.x" -> Already on 2.x;
//	          FAIL -> Not ready; db.* skipped or no Databrain services found
//	          -> Not fully checked; WARN -> Ready after N fixes;
//	          else Ready to upgrade to 2.0.0.
//	prospect: FAIL, or no tables visible (shape.size WARN) -> Needs a talk with us;
//	          WARN or no clear tenancy -> Fit, with N things to sort out;
//	          else Good fit.
func Decide(r *Report) Verdict {
	var fails, warns []Check
	var byID = map[string]Check{}
	dbSkipped := false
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
				if strings.HasPrefix(c.ID, "db.") {
					dbSkipped = true
				}
			}
		}
	}
	items := append(append([]Check{}, fails...), warns...)
	n := len(items)
	v := Verdict{Items: items}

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
		switch {
		case hasVersion && pv.Status == Pass && strings.HasSuffix(pv.Detail, "already on 2.x"):
			v.Level, v.Title = Already, "Already on 2.x"
			v.Line = "This install already runs Databrain 2. There is no 2.0.0 upgrade to do."
		case len(fails) > 0:
			v.Level, v.Title = Blocked, "Not ready"
			v.Line = fmt.Sprintf("%s must be fixed before the upgrade to 2.0.0.", plural(len(fails), "blocker", "blockers"))
		case dbSkipped || noServices:
			v.Level, v.Title = Partial, "Not fully checked"
			v.Line = "Nothing blocks the upgrade so far, but " + missingUpgrade(dbSkipped, noServices) + " Run the check again to finish."
		case n > 0:
			v.Level, v.Title = ToFix, fmt.Sprintf("Ready after %s", plural(n, "fix", "fixes"))
			v.Line = "This install can upgrade to 2.0.0 after the items below."
		default:
			v.Level, v.Title = Ready, "Ready to upgrade to 2.0.0"
			v.Line = "Every check for the 2.0.0 upgrade passed."
		}
	default: // install
		switch {
		case len(fails) > 0:
			v.Level, v.Title = Blocked, "Not ready"
			v.Line = fmt.Sprintf("%s must be fixed before you install Databrain.", plural(len(fails), "blocker", "blockers"))
		case dbSkipped:
			v.Level, v.Title = Partial, "Not fully checked"
			v.Line = "This machine can run Databrain, but the app database was not checked. Run the check again with DATABRAIN_CHECK_DB_URL set."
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

func missingUpgrade(dbSkipped, noServices bool) string {
	switch {
	case dbSkipped && noServices:
		return "no Databrain services were found from here and the app database was not checked."
	case noServices:
		return "no Databrain services were found from here."
	}
	return "the app database was not checked, and most upgrade checks need it."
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
