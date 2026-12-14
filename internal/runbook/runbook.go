// Package runbook turns an upgrade report into the 2.0 upgrade steps for that one
// install: only its platform's path, with its own names, counts and images filled in.
//
// The upgrade guide stays the source of truth. Every step here names the guide
// section it comes from, and the commands are the guide's commands with this
// install's values in place of the examples. When the guide changes, change this
// file in the same release.
package runbook

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/databrainhq/databrain-check/internal/checks"
	"github.com/databrainhq/databrain-check/internal/probe"
	"github.com/databrainhq/databrain-check/internal/report"
)

// GuideURL is the online 2.0 upgrade guide the runbook follows.
const GuideURL = "https://docs.usedatabrain.com/developer-docs/self-hosted-upgrade"

// Target is the Databrain version the runbook upgrades to.
const Target = "2.0.0"

type check struct {
	ID     string          `json:"id"`
	Title  string          `json:"title"`
	Status string          `json:"status"`
	Detail string          `json:"detail"`
	Fix    string          `json:"fix"`
	Data   json.RawMessage `json:"data"`
}

type rep struct {
	ToolVersion string            `json:"toolVersion"`
	Mode        string            `json:"mode"`
	StartedAt   time.Time         `json:"startedAt"`
	Options     map[string]string `json:"options"`
	Sections    []struct {
		Name   string  `json:"name"`
		Checks []check `json:"checks"`
	} `json:"sections"`
}

func (r *rep) find(id string) *check {
	for i := range r.Sections {
		for j := range r.Sections[i].Checks {
			if r.Sections[i].Checks[j].ID == id {
				return &r.Sections[i].Checks[j]
			}
		}
	}
	return nil
}

// install is one Databrain install: a Compose project, a namespace or an ECS cluster.
type install struct {
	Platform, Group string
	Services        []probe.Service
	Cockroach       bool
	Helm            *probe.HelmRelease
	Release         string
	// Releases lists every Helm release that owns a workload here. More than one,
	// or a mix of Helm and plain workloads, gets no generated commands.
	Releases []string
	Mixed    bool
	DBName   string
	Region   string
	// Unsure lists why the runbook will not write commands for this install.
	Unsure []string
}

// FromJSON writes the runbook for a report.json made by the upgrade mode.
func FromJSON(b []byte) (string, error) {
	var r rep
	if err := json.Unmarshal(b, &r); err != nil {
		return "", fmt.Errorf("not a databrain-check report: %w", err)
	}
	if r.Mode != "upgrade" {
		return "", fmt.Errorf("the runbook needs a report from the upgrade mode, this one is %q", r.Mode)
	}
	var svcs []probe.Service
	if c := r.find("platform.found"); c != nil && len(c.Data) > 0 {
		if err := json.Unmarshal(c.Data, &svcs); err != nil {
			return "", fmt.Errorf("read the services in the report: %w", err)
		}
	}
	var helm []probe.HelmRelease
	if c := r.find("platform.helm"); c != nil && len(c.Data) > 0 {
		_ = json.Unmarshal(c.Data, &helm)
	}
	for _, s := range svcs {
		if (s.Platform == "kubernetes" && s.Kind == "") || (s.Platform == "ecs" && s.TaskDefinition == "") {
			return "", fmt.Errorf("this report was made by an older databrain-check that does not record workload names. " +
				"Run the latest version again (npx @databrainhq/check@latest upgrade) and use its report")
		}
	}
	b2 := &builder{}
	installs := group(svcs, helm, &r)
	if len(installs) > 1 {
		for _, in := range installs {
			in.Unsure = append(in.Unsure, fmt.Sprintf("The report covers %d installs, and the database checks ran for one database at most. "+
				"Run the check once per install, with that install's database in `DATABRAIN_CHECK_DB_URL`.", len(installs)))
		}
	}
	writeHeader(b2, &r)
	allOn2 := len(installs) > 0
	for _, in := range installs {
		allOn2 = allOn2 && alreadyOn2(in)
	}
	if allOn2 {
		// An install already on 2.x has no window to plan: listing "fix before the
		// window" items and the 2.0 preflight there reads as an upgrade to do.
		b2.p("## 1. Already on Databrain 2.x\n")
		b2.p("Every Databrain service the check found already runs 2.x, so there is no upgrade window to plan. " +
			"The warnings in report.html still apply to the running install.\n")
	} else {
		writeFixFirst(b2, &r)
	}
	for _, in := range installs {
		in.DBName = "<app database of this install>"
		if len(installs) == 1 {
			in.DBName = dbNameFrom(&r)
		}
		for _, s := range in.Services {
			if parts := strings.Split(s.TaskDefinition, ":"); in.Region == "" && len(parts) > 3 && strings.HasPrefix(s.TaskDefinition, "arn:") {
				in.Region = parts[3]
			}
		}
		if in.Platform == "ecs" && in.Region == "" {
			in.Region = r.Options["region"]
		}
	}
	if len(installs) == 0 {
		b2.p("## 2. Your install\n")
		b2.p("The check found no Databrain services from the machine it ran on, so this runbook cannot name your services. "+
			"Run it again where `docker` or `kubectl` can see Databrain, or add `--ecs <cluster>` for Amazon ECS. "+
			"Until then, follow the guide for your platform: %s\n", GuideURL)
		return b2.String(), nil
	}
	for i, in := range installs {
		writeInstall(b2, &r, in, i+2, len(installs) > 1)
	}
	return b2.String(), nil
}

type builder struct{ strings.Builder }

func (b *builder) p(format string, a ...any) {
	if len(a) == 0 {
		b.WriteString(format)
	} else {
		fmt.Fprintf(&b.Builder, format, a...)
	}
	b.WriteString("\n")
}

func writeHeader(b *builder, r *rep) {
	b.p("# Your Databrain %s upgrade runbook\n", Target)
	b.p("Made by databrain-check %s on %s from this install's upgrade report. It follows the Databrain %s upgrade guide "+
		"(%s) and keeps only the steps for your platform, with your names, counts and images filled in. "+
		"Each step names the guide section it comes from. If this file and the guide ever differ, follow the guide and tell your Databrain contact.\n",
		r.ToolVersion, r.StartedAt.Format("2 Jan 2006 15:04 UTC"), Target, GuideURL)
	b.p("Values in `<angle brackets>` are ones the check could not read. Fill them in before the window.\n")
}

func writeFixFirst(b *builder, r *rep) {
	b.p("## 1. Fix these before the window\n")
	n := 0
	for _, want := range []string{"FAIL", "WARN", "SKIP"} {
		for _, s := range r.Sections {
			for _, c := range s.Checks {
				if c.Status != want || (want == "SKIP" && !guideChecks[c.ID]) {
					continue
				}
				n++
				var line string
				switch want {
				case "FAIL":
					line = fmt.Sprintf("- **Blocker: %s.** Found: %s.", c.Title, oneLine(c.Detail))
				case "WARN":
					line = fmt.Sprintf("- **Check: %s.** Found: %s.", c.Title, oneLine(c.Detail))
				default:
					line = fmt.Sprintf("- **Check by hand: %s.** The check could not run it (%s). Run the guide's query for it on the app database.", c.Title, oneLine(c.Detail))
				}
				if c.Fix != "" && want != "SKIP" {
					line += " Fix: " + oneLine(c.Fix)
				}
				b.p("%s", line)
			}
		}
	}
	if c := r.find("db.readonly"); c != nil {
		n++
		b.p("- **Check: the database checks did not run.** The check reached the app database but could not start a read-only transaction (%s). "+
			"Fix that and run `databrain-check upgrade` again, or run the guide's database checks by hand.", oneLine(c.Detail))
	}
	if c := r.find("db.skipped"); c != nil {
		n++
		b.p("- **Check: the database checks did not run.** Set `DATABRAIN_CHECK_DB_URL` to the Databrain app database " +
			"(a read-only login is enough) and run `databrain-check upgrade` again. It runs the guide's database checks for you, " +
			"including copied client dashboards.")
	}
	if n == 0 {
		b.p("Nothing the check can see blocks the upgrade.")
	}
	b.p("\nThe check cannot do these for you. Do them before the window too:\n")
	b.p("- **Check your settings with the 2.0 image** (guide step 3): run the 2.0 backend's `node dist/preflight.js` with the settings you plan to deploy. Continue when it prints `PREFLIGHT OK`.")
	b.p("- **Check where client tenancy is set** (guide step 3). If a client-tenancy warning appears, keep your settings and contact Databrain support before upgrading.")
	b.p("- **Choose your go-back time**: the time when you roll back if 2.0 is not working.\n")
}

// guideChecks are the database checks the guide asks for before the window. When
// the tool could not run one, the runbook asks the customer to run it by hand.
var guideChecks = map[string]bool{"db.version": true, "db.vector": true, "db.read_committed": true,
	"db.column_order": true, "db.dup_tokens": true, "db.copied_dashboards": true}

func group(svcs []probe.Service, helm []probe.HelmRelease, r *rep) []*install {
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
		in.Services = append(in.Services, s)
	}
	dbIsCockroach := false
	if c := r.find("db.version"); c != nil && strings.HasPrefix(c.Detail, "CockroachDB") {
		dbIsCockroach = true
	}
	sort.Strings(keys)
	var out []*install
	for _, k := range keys {
		in := byKey[k]
		// The serving Hasura image says which engine this install runs. Without
		// one, the database the check connected to decides (one install only).
		if h := servingOf(in, "hasura", "hasura-cdb"); h != nil {
			in.Cockroach = h.Component == "hasura-cdb"
		} else {
			in.Cockroach = dbIsCockroach && len(byKey) == 1
		}
		releases := map[string]bool{}
		plain := false
		for _, s := range in.Services {
			if s.Release != "" {
				releases[s.Release] = true
			} else if s.Platform == "kubernetes" && s.Kind != "job" {
				plain = true
			}
		}
		for name := range releases {
			in.Releases = append(in.Releases, name)
		}
		sort.Strings(in.Releases)
		in.Mixed = len(in.Releases) > 1 || (len(in.Releases) == 1 && plain)
		if len(in.Releases) == 1 && !in.Mixed {
			in.Release = in.Releases[0]
			for i := range helm {
				if helm[i].Namespace == in.Group && helm[i].Name == in.Release {
					in.Helm = &helm[i]
				}
			}
		}
		in.Unsure = unsure(in, r)
		out = append(out, in)
	}
	return out
}

// startOrder is the order the guide starts services in after Hasura.
var startOrder = []string{"express", "forecast", "csv", "app", "mcp"}

var componentName = map[string]string{
	"app": "App", "express": "Backend", "hasura": "Hasura", "hasura-cdb": "Hasura (CockroachDB)",
	"hasura-cdb-migration": "CockroachDB migration", "forecast": "Forecast", "csv": "CSV", "mcp": "MCP", "other": "Other",
}

// image20 is the 2.0 image for a service, keeping the repository name it uses today.
func image20(s probe.Service) string {
	base := path.Base(s.Image)
	switch s.Component {
	case "hasura-cdb":
		base = "dbn-hasura-cdb-plain"
	case "hasura-cdb-migration":
		base = "dbn-hasura-cdb-migration"
	case "mcp":
		base = "dbn-mcp-multix"
	case "other":
		return "see the guide"
	}
	return "public.ecr.aws/databrain/" + base + ":" + Target
}

// mirror is where the 2.0 image goes in the customer's own registry, if they use one.
func mirror(s probe.Service) string {
	// public.ecr.aws is a shared host: only Databrain's own repository there is the
	// upstream. A customer repository on it (public.ecr.aws/acme/...) is kept.
	if (s.Registry == "public.ecr.aws" && strings.HasPrefix(s.Image, "databrain/")) || s.Component == "other" {
		return ""
	}
	pub := image20(s)
	return s.Registry + "/" + path.Join(path.Dir(s.Image), path.Base(strings.TrimSuffix(pub, ":"+Target))) + ":" + Target
}

func writeInstall(b *builder, r *rep, in *install, n int, many bool) {
	title := map[string]string{"kubernetes": "Kubernetes namespace", "docker": "Docker Compose project", "ecs": "Amazon ECS cluster"}[in.Platform]
	b.p("## %d. Your install: %s `%s`\n", n, title, in.Group)
	if many {
		b.p("The check found more than one Databrain install. If two of them use the same app database, stop all of them " +
			"before any one starts 2.0, and upgrade them together. Upgrade them one at a time only when each has its own database.\n")
	}
	db := "Postgres"
	if in.Cockroach {
		db = "CockroachDB"
	}
	if c := r.find("db.version"); c != nil && !many {
		db = c.Detail
	}
	b.p("| What | Value |\n|---|---|")
	b.p("| Platform | %s |", map[string]string{"kubernetes": "Kubernetes", "docker": "Docker Compose", "ecs": "Amazon ECS"}[in.Platform])
	b.p("| App database | %s |", db)
	b.p("| Databrain today | %s |", versionsOf(in))
	if in.Platform == "kubernetes" {
		if in.Mixed {
			b.p("| Helm release | more than one owner: %s%s |", "`"+strings.Join(in.Releases, "`, `")+"`", map[bool]string{true: ", and plain manifests", false: ""}[len(in.Releases) == 1])
		} else if in.Helm != nil {
			b.p("| Helm release | `%s`, chart `%s` version `%s` |", in.Helm.Name, in.Helm.Chart, in.Helm.ChartVersion)
		} else if in.Release != "" {
			b.p("| Helm release | `%s` (chart and version not read: run the check where `helm` can read the release) |", in.Release)
		} else {
			b.p("| Helm release | none found: the workloads look like plain manifests |")
		}
	}
	if in.Platform == "docker" {
		if d := composeDir(in); d != "" {
			b.p("| Compose folder | `%s` |", d)
		}
		if f := composeFiles(in); len(f) > 0 {
			b.p("| Compose files | `%s` |", strings.Join(f, "`, `"))
		}
	}
	b.p("")
	b.p("| Service | Workload | Count today | Image today | Image for %s |\n|---|---|---|---|---|", Target)
	var mirrors []string
	for _, s := range sorted(in.Services) {
		s := s
		b.p("| %s | `%s` | %d | `%s:%s` | `%s` |", componentName[s.Component], workloadLabel(s), s.Replicas, s.Image, s.Tag, img20(&s, "", ""))
		if m := mirror(s); m != "" {
			mirrors = append(mirrors, fmt.Sprintf("`%s` to `%s`", image20(s), m))
		}
	}
	if in.Cockroach && !hasComponent(in, "hasura-cdb-migration") {
		b.p("| CockroachDB migration | a new Job | 1 | none | `%s` |", migrationImage(in))
		if m := mirror(migrationLike(in)); m != "" {
			mirrors = append(mirrors, fmt.Sprintf("`public.ecr.aws/databrain/dbn-hasura-cdb-migration:%s` to `%s`", Target, m))
		}
	}
	b.p("")
	if len(in.Unsure) > 0 {
		b.p("### Your steps\n")
		b.p("This install has a shape the runbook does not write commands for, because a generated step could leave part of it stopped:\n")
		for _, u := range in.Unsure {
			b.p("- %s", u)
		}
		b.p("\nSend this runbook and report.json to your Databrain contact and book a time: we write the steps for your setup with you. Until then, the guide covers each step: %s\n", GuideURL)
		return
	}
	if alreadyOn2(in) {
		b.p("This install already runs Databrain 2.x. There is nothing to upgrade here.\n")
		return
	}
	if len(mirrors) > 0 {
		b.p("You pull images from your own registry. Copy these before the window:\n")
		for _, m := range uniq(mirrors) {
			b.p("- %s", m)
		}
		b.p("")
	}
	switch {
	case in.Platform == "docker" && !in.Cockroach && composeDir(in) == "" && in.Group == "(no compose project)":
		b.p("### Your steps\n")
		b.p("These containers do not belong to a Docker Compose project, so the `databrain` command cannot upgrade them. " +
			"Send this runbook and report.json to your Databrain contact and book a time: we write the steps for how you start them.\n")
	case in.Platform == "docker" && !in.Cockroach:
		writeCompose(b, r, in)
	case in.Platform == "kubernetes":
		writeKubernetes(b, r, in)
	case in.Platform == "ecs" && !in.Cockroach:
		writeECS(b, r, in)
	default:
		b.p("### Your steps\n")
		b.p("CockroachDB on Docker Compose or Amazon ECS: Databrain support runs this upgrade with you. " +
			"Send this runbook and report.json to your Databrain contact and book a time before you stop anything.\n")
	}
}

func writeCompose(b *builder, r *rep, in *install) {
	b.p("### Your steps: the `databrain` command (guide: Upgrade with one command)\n")
	b.p("On Docker Compose with Postgres, one command does the upgrade. If Postgres runs outside your Compose files, " +
		"the command checks, backs up and upgrades, and you roll back by hand (guide: Roll back).\n")
	dir := composeDir(in)
	if dir == "" {
		dir = "<the folder where you run docker compose>"
	}
	b.p("Before the window, in `%s`:\n", dir)
	b.p("```bash\ncd %s\ndocker run --rm --entrypoint tar %s \\\n  -C /usr/local/share -c databrain | tar -x\n"+
		"./databrain/databrain init     # writes databrain.yaml from your running install\n"+
		"./databrain/databrain check    # tests everything, changes nothing\n"+
		"./databrain/databrain plan     # pulls the 2.0 images and shows each change\n```\n", shq(dir), img20(servingOf(in, "hasura"), "public.ecr.aws/databrain/dbn-hasura-multix:"+Target, ""))
	b.p("Expect exit 0 and no `FAIL` line.\n")
	b.p("Hold scheduled reports until you have checked 2.0 (guide: Pause and resume scheduled reports). In your Compose files, "+
		"set this on the backend and on every scheduled-report worker. Today the backend has it %s.\n", reportsNow(in))
	b.p("```yaml\nenvironment:\n  IS_ENABLE_SCHEDULE_REPORT: \"pause\"\n```\n")
	confirmDB(b, in, r)
	b.p("Then, in the window, with traffic closed:\n")
	b.p("```bash\n./databrain/databrain upgrade\n```\n")
	b.p("If it stops, its last line, `NEXT`, says what to run. When it says done, do the guide's checks (step 7) and embed checks (step 8), then reopen traffic. " +
		"Then put `IS_ENABLE_SCHEDULE_REPORT` back to its value from before the window and recreate the backend and the workers " +
		"(`docker compose up -d --no-deps --force-recreate <service>`). " +
		"To go back: `./databrain/databrain rollback` when Postgres runs in your Compose files. When Postgres runs outside them, restore your backup by hand (guide: Roll back).\n")
}

func writeKubernetes(b *builder, r *rep, in *install) {
	ns := in.Group
	hasura := servingOf(in, "hasura", "hasura-cdb")
	backend := servingOf(in, "express")
	b.p("### Your names\n")
	b.p("```bash\nNAMESPACE=%s", shq(ns))
	if in.Release != "" {
		b.p("RELEASE=%s", shq(in.Release))
		if in.Helm != nil {
			b.p("CHART=%s   # add your chart repository in front if you install from one", shq("<repo>/"+in.Helm.Chart))
			b.p("CHART_VERSION=%s   # the chart version you run today", shq(in.Helm.ChartVersion))
		} else {
			b.p("CHART='<repo>/<chart>'\nCHART_VERSION='<the chart version you run today>'")
		}
	}
	if hasura != nil {
		b.p("HASURA_DEPLOYMENT=%s\nHASURA_CONTAINER=%s", shq(hasura.Workload), shq(hasura.Container))
	} else {
		b.p("HASURA_DEPLOYMENT='<your Hasura deployment>'   # the check did not find it\nHASURA_CONTAINER='<its container>'")
	}
	b.p("```\n")

	b.p("### Before the window (the site stays up)\n")
	step := 0
	next := func(title, guide string) { step++; b.p("**%d. %s** (guide: %s)\n", step, title, guide) }
	next("Run preflight as a Job with the 2.0 backend image", "3. Check your settings with the 2.0 image")
	b.p("Start from this Job. Copy `env` and `envFrom` from the backend%s, with the settings you plan to deploy.\n", ifName(backend, " `%s`"))
	b.p("```yaml\napiVersion: batch/v1\nkind: Job\nmetadata:\n  generateName: databrain-preflight-20-\n  namespace: %s\nspec:\n  backoffLimit: 0\n  template:\n    spec:\n      restartPolicy: Never\n      containers:\n        - name: preflight\n          image: %s\n          command: [\"node\", \"dist/preflight.js\"]\n          # Add the backend's env and envFrom here.\n```\n",
		ns, img20(backend, "public.ecr.aws/databrain/dbn-express-multix:"+Target, ""))
	b.p("Save it as `databrain-preflight-20.yaml`. Each `create` makes a new Job, so a second attempt never reads the first one's result:\n")
	b.p("```bash\nPREFLIGHT_JOB=$(kubectl -n \"$NAMESPACE\" create -f databrain-preflight-20.yaml -o name) || echo \"Job not created: fix the error above\"\n" +
		"s=\"\"\n" +
		"for i in $(seq 120); do   # 10 minutes at most\n" +
		"  [ -n \"$PREFLIGHT_JOB\" ] || break\n" +
		"  s=$(kubectl -n \"$NAMESPACE\" get \"$PREFLIGHT_JOB\" -o jsonpath='{.status.succeeded}{.status.failed}') || break\n" +
		"  [ -n \"$s\" ] && break\n" +
		"  sleep 5\n" +
		"done\n" +
		"if [ -n \"$s\" ]; then\n" +
		"  kubectl -n \"$NAMESPACE\" logs \"$PREFLIGHT_JOB\"\n" +
		"elif [ -n \"$PREFLIGHT_JOB\" ]; then\n" +
		"  kubectl -n \"$NAMESPACE\" describe \"$PREFLIGHT_JOB\"\n" +
		"  kubectl -n \"$NAMESPACE\" describe pods -l job-name=\"${PREFLIGHT_JOB#job.batch/}\"\n" +
		"fi\n```\n")
	b.p("If it prints `Job not created`, fix the error above it and run the block again. Continue when the log ends with `PREFLIGHT OK`. Fix each `PREFLIGHT FAIL <NAME>` and create a new Job again. " +
		"If there is no log after 10 minutes, read the `describe` output: often the pod cannot pull the image or is waiting for a node.\n")
	if n := ingressCount(r, ns); n > 0 {
		next("Route the new paths in your ingress", "4. Route the new paths (own ingress only)")
		b.p("The check found ingress objects in `%s`. Add the 2.0 paths before the window.\n", ns)
	}
	next("Save what you run today", "5. Upgrade, Save the deployment you run today")
	b.p("Keep the files for this install in their own folder, and run every later command from it.\n")
	b.p("```bash\nmkdir -p \"dbn-upgrade-$NAMESPACE\" && cd \"dbn-upgrade-$NAMESPACE\"\numask 077")
	if in.Release != "" {
		b.p("helm get values \"$RELEASE\" -n \"$NAMESPACE\" --all -o yaml > values-1.2-saved.yaml")
	} else {
		b.p("kubectl -n \"$NAMESPACE\" get %s -o yaml > manifests-1.2-saved.yaml", workloadRefs(in, true))
	}
	b.p("kubectl -n \"$NAMESPACE\" get %s -o wide > replicas-1.2-saved.txt\n```\n", workloadRefs(in, false))
	b.p("These save only the Databrain workloads the check found, not other apps in the namespace.\n")
	lead := "Make 2.0 manifests from your source manifests (your Git repo or pipeline). `manifests-1.2-saved.yaml` is a record for the way back: " +
		"before you apply anything from it, remove `status`, `metadata.resourceVersion`, `metadata.uid`, `metadata.creationTimestamp` and `metadata.managedFields`. In the 2.0 manifests"
	if in.Release != "" {
		lead = "Make `values-2.0-stopped.yaml` from the saved values. In it"
	}
	b.WriteString(lead + ": every Databrain workload at 0 replicas, every Databrain CronJob with `spec.suspend: true`, " +
		"Deployments with `strategy.type: Recreate` and no `strategy.rollingUpdate` block (Kubernetes refuses both together), " +
		"the 2.0 images in the table above, the 2.0 settings (guide: Settings), and `IS_ENABLE_SCHEDULE_REPORT: \"pause\"` on the backend and every scheduled-report worker, " +
		"so 2.0 sends no report before you check it (today the backend has it " + reportsNow(in) + ").")
	if hasKind(in, "statefulset") {
		b.WriteString(" StatefulSets have no `Recreate`: keep their `updateStrategy`. They stay at 0 until you start them, so no old pod runs beside a new one.")
	}
	if !in.Cockroach {
		b.p(" Add a startup probe to Hasura: it opens its port only after the migrations.\n")
		b.p("```yaml\nstartupProbe:\n  httpGet:\n    path: /healthz\n    port: 8082                   # your HASURA_GRAPHQL_SERVER_PORT\n  periodSeconds: 10\n  failureThreshold: 180          # 30 minutes for the first start\n```\n")
	} else {
		b.p(" On CockroachDB, serve with `dbn-hasura-cdb-plain:%s`. Keep `dbn-hasura-cdb:1.2.x` only in your saved rollback files.\n", Target)
	}

	b.p("### In the window (the site is down)\n")
	next("Close traffic, pause automation and stop every Databrain workload", "5. Stop all Databrain services")
	b.p("Pause Argo CD and Flux first. Then start this window's records. Run this block once per window, before you remove or pause anything. " +
		"On a retry in the same window, skip it: the first try's records must stay, or the end of the window cannot put back what the first try changed.\n")
	b.p("```bash\n%s```\n", k8sWindowRecords)
	b.p("Remove the autoscalers that scale Databrain workloads, so none starts an old pod. Remove only the ones whose target is a Databrain workload above and whose owner is not `ScaledObject` " +
		"(KEDA owns those `keda-hpa-*` autoscalers: pause the ScaledObject instead, below). Each one is saved to its own file first, and only the ones you remove are put back later:\n")
	b.p("```bash\n%s```\n", k8sRemoveHPA)
	b.p("If you use KEDA, pause each ScaledObject that scales a Databrain workload. The record gets only the ones this window pauses, so one that was paused before stays paused:\n")
	b.p("```bash\n%s```\n", k8sPauseKEDA)
	b.p("Then:\n")
	b.p("```bash")
	var crons []probe.Service
	for _, w := range workloads(in) {
		switch w.Kind {
		case "deployment", "statefulset":
			b.p("kubectl -n \"$NAMESPACE\" scale %s %s --replicas=0", w.Kind, shq(w.Workload))
		case "cronjob":
			crons = append(crons, w)
		}
	}
	if len(crons) > 0 {
		var names []string
		for _, c := range crons {
			names = append(names, shq(c.Workload))
		}
		b.p("# save which CronJobs run today, so you resume only those (once per window: a retry keeps the first list)")
		b.p("if [ ! -f cronjobs-active-1.2.txt ]; then\n  kubectl -n \"$NAMESPACE\" get cronjob %s -o custom-columns=NAME:.metadata.name,SUSPEND:.spec.suspend --no-headers > cronjobs.tmp \\\n"+
			"    && awk '$2 != \"true\" {print $1}' cronjobs.tmp > cronjobs-active.tmp \\\n    && mv cronjobs-active.tmp cronjobs-active-1.2.txt   # the list appears only when complete\nfi", strings.Join(names, " "))
		b.p("# suspend them only once the list is saved\nif [ -f cronjobs-active-1.2.txt ]; then")
	}
	for _, c := range crons {
		b.p("  kubectl -n \"$NAMESPACE\" patch cronjob %s -p '{\"spec\":{\"suspend\":true}}'", shq(c.Workload))
	}
	if len(crons) > 0 {
		b.p("else\n  echo \"STOP: the CronJob list was not saved (see the error above). Fix it, then run this block again.\"\nfi")
	}
	b.p("kubectl -n \"$NAMESPACE\" get pods\n```\n")
	b.p("Wait until every old Databrain pod is gone, terminating pods too. Keep the database pods running. Suspend any other Job or hook that can start old code.\n")
	next("Back up and test the restore", "5. Back up and test the restore")
	confirmDB(b, in, r)
	if in.Cockroach {
		id := sqlIdent(in.DBName)
		b.p("Run the two CockroachDB migration checks again, save the table list and `count(*)` per table, then:\n")
		b.p("```sql\nBACKUP DATABASE %s INTO 's3://<bucket>/dbn-pre-2.0?AUTH=implicit';\nRESTORE DATABASE %s FROM LATEST IN 's3://<bucket>/dbn-pre-2.0?AUTH=implicit'\n  WITH new_db_name = '%s_backup_check';\n```\n", id, id, in.DBName)
		b.p("Wait for both jobs to report `succeeded` and compare the counts on the restored copy. Back up the Hasura metadata Postgres (and Keycloak's database, if separate) with the guide's Postgres steps.\n")
	} else {
		b.p("Back up the app database, the Hasura metadata database (if separate) and Keycloak's database (if separate). Use the guide's Postgres steps: the backup is proved only after a test restore matches the saved counts.\n")
	}
	next(fmt.Sprintf("Apply %s at 0 replicas", Target), "Start Hasura, then the other services")
	if in.Release != "" {
		b.p("```bash\nhelm template \"$RELEASE\" \"$CHART\" --version \"$CHART_VERSION\" -n \"$NAMESPACE\" \\\n  -f values-2.0-stopped.yaml --no-hooks > plan-2.0.yaml\n```\n")
		b.p("Read `plan-2.0.yaml`: Databrain workloads at 0, CronJobs suspended, images at `%s`, no migration hook. Then:\n", Target)
		b.p("```bash\nhelm upgrade \"$RELEASE\" \"$CHART\" --version \"$CHART_VERSION\" -n \"$NAMESPACE\" \\\n  -f values-2.0-stopped.yaml --no-hooks\n```\n")
	} else {
		b.p("Apply your 2.0 manifests with every Databrain workload at 0 replicas, CronJobs suspended and no migration hook.\n")
	}
	if in.Cockroach {
		next("Run the CockroachDB migration Job", "CockroachDB migration Job")
		b.p("Copy `env` and `envFrom` from the serving Hasura%s: app database, metadata Postgres, admin and JWT secrets, action URLs.\n", ifName(firstOf(in, "hasura-cdb"), " `%s`"))
		b.p("```yaml\napiVersion: batch/v1\nkind: Job\nmetadata:\n  generateName: databrain-migrate-20-\n  namespace: %s\nspec:\n  parallelism: 1\n  completions: 1\n  backoffLimit: 0\n  template:\n    spec:\n      restartPolicy: Never\n      containers:\n        - name: migrate\n          image: %s\n          # Add your env and envFrom entries here.\n```\n",
			ns, migrationImage(in))
		b.p("Each `create` makes a new Job with a fresh name, so a second attempt never reads the first one's result.\n")
		b.p("```bash\nMIGRATION_JOB=$(kubectl -n \"$NAMESPACE\" create -f databrain-migrate-20.yaml -o name)\nkubectl -n \"$NAMESPACE\" wait --for=condition=complete \"$MIGRATION_JOB\" --timeout=60m\nkubectl -n \"$NAMESPACE\" logs \"$MIGRATION_JOB\"\n```\n")
		b.p("The Job must complete with `DBN_HASURA_READINESS` `ready` or `degraded`. If it fails, keep everything stopped and send the first `DBN-MIGRATE FAILED: <reason>` line to Databrain support.\n")
	}
	next("Start Hasura and read its readiness line", "Check Hasura before starting the backend")
	if in.Cockroach {
		b.p("Restore Hasura to its saved count (%d) through your values, with hooks still off, and wait for the rollout. Then check each serving replica's metadata with the guide's `get_inconsistent_metadata` command.\n", countOf(hasura))
	} else {
		b.p("Start one Hasura replica first and wait for its readiness line. Then restore its saved count (%d) and run the same check again: every Hasura pod must show its own line.\n", countOf(hasura))
		list := "for rs in $(owned rs Deployment \"$HASURA_DEPLOYMENT\"); do owned pods ReplicaSet \"$rs\"; done"
		if kindOf(hasura) == "statefulset" {
			list = "owned pods StatefulSet \"$HASURA_DEPLOYMENT\""
		}
		b.p("Each pod is found by who owns it, not by its labels, so pods of other workloads never mix in:\n")
		b.p("```bash\nkubectl -n \"$NAMESPACE\" rollout status %s/\"$HASURA_DEPLOYMENT\" --timeout=60m\n"+
			"# owned <resource> <owner kind> <owner name>: the names of the <resource> objects that owner owns\n"+
			"owned() { kubectl -n \"$NAMESPACE\" get \"$1\" -o go-template='{{range .items}}{{$n := .metadata.name}}{{range .metadata.ownerReferences}}{{if and (eq .kind \"'\"$2\"'\") (eq .name \"'\"$3\"'\")}}{{$n}}{{\"\\n\"}}{{end}}{{end}}{{end}}'; }\n"+
			"WANT=1   # then %d, after you restore the saved count\n"+
			"PODS=$(%s)\n"+
			"echo \"Hasura pods: $(echo \"$PODS\" | grep -c .) (want $WANT)\"\n"+
			"for p in $PODS; do\n"+
			"  echo \"$p\"; kubectl -n \"$NAMESPACE\" logs \"pod/$p\" -c \"$HASURA_CONTAINER\" | grep -E 'DBN_HASURA_READINESS|DBN-MIGRATE FAILED'\n"+
			"done\n```\n", kindOf(hasura), countOf(hasura), list)
		b.p("Go on only when the pod count equals `WANT` and every pod shows its own line. A count that is too high means old pods are still stopping: wait and run it again.\n")
	}
	b.p("Expected: `DBN_HASURA_READINESS` with `\"status\":\"ready\"` or `\"degraded\"`. Anything else: stop and read the guide's \"If something goes wrong\".\n")
	next("Run the held data updates", "6. Run the held data updates")
	if in.Cockroach {
		b.p("Use a separate Job with the migration Job's image, settings and Secret references, and the command `[\"dbn-backfill\", \"list\"]`. " +
			"Use a fresh Job name for each command. Then apply the three `run` jobs, each previewed first, then with `--apply`: " +
			"`copilot-message-order`, `companies-plan`, `theme-logo`.\n")
	} else {
		b.p("```bash\nkubectl -n \"$NAMESPACE\" exec %s/\"$HASURA_DEPLOYMENT\" -c \"$HASURA_CONTAINER\" -- dbn-backfill list\n```\n", kindOf(hasura))
		b.p("Apply each job in the `run` group: preview it with its name, then run it again with `--apply`.\n")
	}
	next("Start the other services in this order", "Start the other services")
	b.p("Restore each count through your values (hooks still off). Start Keycloak first if you run it. Check the backend's `/health/ready` at its private address before you start Forecast or the App.\n")
	b.p("| Order | Service | Workload | Count to restore |\n|---|---|---|---|")
	order := 0
	for _, comp := range append(startOrder, "other") {
		for _, s := range workloads(in) {
			if s.Component == comp && s.Kind != "cronjob" && s.Kind != "job" {
				order++
				b.p("| %d | %s | `%s` | %d |", order, componentName[comp], s.Workload, s.Replicas)
			}
		}
	}
	b.p("")
	if hasComponent(in, "other") {
		b.p("Rows named Other run a Databrain image the check does not know. Ask your Databrain contact which 2.0 image they take before the window.\n")
	}
	next("Check it yourself, then reopen", "7. Check it yourself and 8. Check your embed")
	b.p("Check readiness, sign-in, a dashboard, an embed and an export. Put the 2.0 values in your Git repo or pipeline before you resume Argo CD or Flux, with `spec.suspend: false` again for the CronJobs listed in `cronjobs-active-1.2.txt`, or the controller suspends them again. Then reopen traffic. Put the autoscalers back (below), " +
		"and set `IS_ENABLE_SCHEDULE_REPORT` on the backend and the workers back to its value from before the window.\n")
	b.p(k8sAutoscalersBack)
	if len(crons) > 0 {
		b.p("Resume only the CronJobs that ran before the window, once their 2.0 image is in place:\n")
		b.p("```bash\nwhile read -r cj; do\n  kubectl -n \"$NAMESPACE\" patch cronjob \"$cj\" -p '{\"spec\":{\"suspend\":false}}'\ndone < cronjobs-active-1.2.txt\n```\n")
	}
	b.p("### Way back (guide: Roll back)\n")
	if in.Release != "" {
		ver := "<the chart version you ran before>"
		if in.Helm != nil {
			ver = in.Helm.ChartVersion
		}
		b.p("Stop 2.0, restore the backups into fresh databases, point `values-1.2-saved.yaml` at them and apply it with chart version `%s`, hooks off, all at 0. Start Hasura first, check it, then restore the other counts in the order above, and put the autoscalers back:\n", ver)
		b.p(k8sAutoscalersBack)
	} else {
		b.p("Stop 2.0, restore the backups into fresh databases, point your saved 1.2.x manifests at them and apply at 0. Start Hasura first, check it, then restore the other counts in the order above, and put the autoscalers back:\n")
		b.p(k8sAutoscalersBack)
	}
}

func writeECS(b *builder, r *rep, in *install) {
	hasura := servingOf(in, "hasura")
	b.p("### Your names\n")
	region := in.Region
	if region == "" {
		region = "<your AWS region>"
	}
	b.p("```bash\nECS_CLUSTER=%s\nAWS_REGION=%s", shq(in.Group), shq(region))
	if hasura != nil {
		b.p("HASURA_SERVICE=%s\nHASURA_CONTAINER=%s", shq(hasura.Workload), shq(hasura.Container))
	} else {
		b.p("HASURA_SERVICE='<your Hasura service>'   # the check did not find it\nHASURA_CONTAINER='<its container>'")
	}
	b.p("```\n")
	b.p("| Service | Task definition today | Desired count today |\n|---|---|---|")
	for _, s := range workloads(in) {
		b.p("| `%s` | `%s` | %d |", s.Workload, s.TaskDefinition, s.Replicas)
	}
	b.p("")
	b.p("### Before the window (the site stays up)\n")
	b.p("**1. Run preflight as a standalone task** (guide: 3. Check your settings with the 2.0 image). Register a candidate backend revision with `%s`, run it with the command override `[\"node\", \"dist/preflight.js\"]`, and read its log.\n", img20(firstOf(in, "express"), "public.ecr.aws/databrain/dbn-express-multix:"+Target, ""))
	b.p("**2. Register a 2.0 revision for each service** with the images in the table above. Keep environment, secrets and roles, "+
		"with one change: `IS_ENABLE_SCHEDULE_REPORT=pause` on the backend and on every scheduled-report worker, so 2.0 sends no report before you check it. "+
		"Today the backend has it %s. Register one more backend (and worker) revision with today's value, for after the checks.\n", reportsNow(in))
	b.p("On Postgres, Hasura opens its port only after the migrations. If `$HASURA_SERVICE` sits behind a load balancer, plan `--health-check-grace-period-seconds 1800` for its first start. " +
		"If its 2.0 revision has a container health check, set `startPeriod` to 300 (the ECS maximum), or remove the check for this start and put it back after the readiness line (guide: Start Hasura, then the other services).\n")
	if hasura != nil && hasura.ExecEnabled != nil && !*hasura.ExecEnabled {
		b.p("**3. Turn on ECS Exec for `%s`.** The check found it off, and step 6 (held data updates) needs it. Give the Hasura task role Session Manager permissions.\n", hasura.Workload)
	}
	b.p("### In the window (the site is down)\n")
	b.p("Keep this window's files in their own folder, and run every command below from it:\n")
	b.p("```bash\nmkdir -p \"dbn-upgrade-$ECS_CLUSTER\" && cd \"dbn-upgrade-$ECS_CLUSTER\"\n```\n")
	b.p("**Pause autoscaling first.** If a service uses Application Auto Scaling (`aws application-autoscaling describe-scalable-targets --region \"$AWS_REGION\" --service-namespace ecs`), suspend it so no policy or scheduled action starts old tasks:\n")
	b.p("```bash\naws application-autoscaling register-scalable-target --region \"$AWS_REGION\" --service-namespace ecs \\\n  --resource-id \"service/$ECS_CLUSTER/<service>\" --scalable-dimension ecs:service:DesiredCount \\\n  --suspended-state DynamicScalingInSuspended=true,DynamicScalingOutSuspended=true,ScheduledScalingSuspended=true\n```\n")
	b.p("Run it only for services that already have a scalable target. First save their current settings: " +
		"`aws application-autoscaling describe-scalable-targets --region \"$AWS_REGION\" --service-namespace ecs > scaling-1.2-saved.json`. " +
		"After the checks at the end, set each target's `SuspendedState` back to the saved values, not to `false`.\n")
	b.p("**Pause the schedules that start Databrain tasks** (guide: Stop all Databrain services). A schedule that is idle now can start a 1.2.x task during the migration. " +
		"First start this window's schedule records. Run this line once per window, before the block below. On a retry in the same window, skip it: the first try's records must stay.\n")
	b.p("```bash\n: > schedules-1.2-enabled.txt; : > scheduler-1.2-enabled.txt\n```\n")
	b.p("Then run this block. It finds the EventBridge rules and EventBridge Scheduler schedules that start a Databrain task definition in this cluster " +
		"(one of the families of the services above, or one that runs a Databrain image), records the enabled ones, disables them, and checks that they are disabled. " +
		"Rules and schedules that start other applications' tasks are not changed.\n")
	b.p("```bash\n%s```\n", ecsSchedules(in))
	b.p("Go on only when it prints `SCHEDULES PAUSED`. If it prints `STOP`, do not go on: fix the error above it (often a missing `events:`, `scheduler:` or `ecs:DescribeTaskDefinition` permission) and run the block again. " +
		"If it lists rules in `schedules-1.2-shared.txt`, those rules also start tasks of other applications, so disabling them pauses those too. Decide each with its owner: " +
		"disable the whole rule (`aws events disable-rule --region \"$AWS_REGION\" --name <rule>`, then add its name to `schedules-1.2-enabled.txt`), " +
		"or, if the other application cannot pause, keep the rule on and talk to your Databrain contact before the window. Then run the block again.\n")
	b.p("A schedule that starts tasks through the Scheduler universal target (`aws-sdk:ecs:runTask`) does not name the cluster, so the block cannot find it: pause it by hand and write it down.\n")
	b.p("**Stop every service.** First save the IDs of the tasks running now, so you can prove each one stopped:\n")
	b.p("```bash")
	var names []string
	for _, s := range workloads(in) {
		names = append(names, shq(s.Workload))
	}
	b.p("for s in %s; do\n  aws ecs list-tasks --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --service-name \"$s\" --query 'taskArns' --output text\ndone | tr '\\t' '\\n' | grep . > tasks-1.2-saved.txt", strings.Join(names, " "))
	for _, n := range names {
		b.p("aws ecs update-service --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --service %s --desired-count 0 --query 'service.serviceName' --output text", n)
	}
	b.p("# wait until every saved task is STOPPED (100 at a time)")
	b.p("xargs -r -n 100 aws ecs wait tasks-stopped --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --tasks < tasks-1.2-saved.txt")
	b.p("# every service must show 0 0 0 (desired, running, pending)")
	for _, grp := range groupsOf(names, 10) {
		b.p("aws ecs describe-services --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --services %s \\\n  --query 'services[].[serviceName,desiredCount,runningCount,pendingCount]' --output text", strings.Join(grp, " "))
	}
	b.p("%s```\n", ecsStillRunning)
	b.p("The last command lists every task in the cluster that has not reached STOPPED, draining tasks included. Stop any Databrain task in it (`aws ecs stop-task`; a standalone task shows a group that is not `service:...`). " +
		"Continue only when the counts are 0 and the list shows no Databrain task. Then back up the databases and test the restore (guide: Back up and test the restore). ")
	confirmDB(b, in, r)
	b.p("**Set each service to its 2.0 revision at 0**, Hasura included, then start one Hasura task and read its `DBN_HASURA_READINESS` line (guide: Start Hasura, then the other services).\n")
	b.p("```bash\n# save Hasura's grace period today, so you can set it back after the first start\naws ecs describe-services --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --services \"$HASURA_SERVICE\" \\\n  --query 'services[0].healthCheckGracePeriodSeconds' --output text > hasura-grace-1.2-saved.txt\n" +
		"aws ecs update-service --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --service \"$HASURA_SERVICE\" --desired-count 1\n" +
		"# add --health-check-grace-period-seconds 1800 to the line above if Hasura sits behind a load balancer\n```\n")
	b.p("**Run the held data updates** through ECS Exec in that Hasura task (guide: 6. Run the held data updates), before you start the backend:\n")
	b.p("```bash\nTASK=$(aws ecs list-tasks --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --service-name \"$HASURA_SERVICE\" --query 'taskArns[0]' --output text)\n" +
		"aws ecs execute-command --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --task \"$TASK\" --container \"$HASURA_CONTAINER\" \\\n  --interactive --command \"dbn-backfill list\"\n```\n")
	b.p("For each job in the `run` group: run `dbn-backfill <job>` the same way to preview it, then `dbn-backfill <job> --apply`. Run `dbn-backfill list` again: the `run` group must show no rows left.\n")
	b.p("**Restore the counts in stages.** Run one block at a time, and pass its check before the next block:\n")
	stages := []struct {
		comps []string
		check string
	}{
		{[]string{"hasura"}, "Every new Hasura task logs its own `DBN_HASURA_READINESS` line (`ready` or `degraded`) in CloudWatch. " +
			"Then set the grace period back: `aws ecs update-service --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --service \"$HASURA_SERVICE\" --health-check-grace-period-seconds \"$(cat hasura-grace-1.2-saved.txt)\"` (skip it if the file says `None`)."},
		{[]string{"express"}, "The backend's `/health/ready` at its private address answers `200`."},
		{append(append([]string{}, startOrder[1:]...), "other"), "Each service shows its tasks running."},
	}
	for _, st := range stages {
		var lines, ids []string
		for _, comp := range st.comps {
			for _, s := range workloads(in) {
				if s.Component == comp {
					lines = append(lines, fmt.Sprintf("aws ecs update-service --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --service %s --desired-count %d", shq(s.Workload), s.Replicas))
					ids = append(ids, shq(s.Workload))
				}
			}
		}
		if len(lines) == 0 {
			continue
		}
		var waits []string
		for _, grp := range groupsOf(ids, 10) { // DescribeServices takes at most 10 services
			waits = append(waits, "aws ecs wait services-stable --region \"$AWS_REGION\" --cluster \"$ECS_CLUSTER\" --services "+strings.Join(grp, " "))
		}
		b.p("```bash\n%s\n%s\n```\n", strings.Join(lines, "\n"), strings.Join(waits, "\n"))
		b.p("Check: %s\n", st.check)
	}
	if hasComponent(in, "other") {
		b.p("Services named Other in the table run a Databrain image the check does not know. Ask your Databrain contact which 2.0 image they take before the window.\n")
	}
	b.p("Then check it yourself and the embed (guide steps 7 and 8), put the 2.0 task definitions in your Terraform or pipeline, and reopen traffic. " +
		"Then move the backend (and workers) to the revision with today's `IS_ENABLE_SCHEDULE_REPORT` value, and set the autoscaling back from `scaling-1.2-saved.json`. " +
		"Then turn the schedules back on, pointed at 2.0. Turn on only what the records list: a rule or schedule that was off before the window stays off.\n")
	b.p("- EventBridge rules: point each rule in `schedules-1.2-enabled.txt` at its 2.0 task definition (`aws events put-targets`), then enable it:\n")
	b.p("```bash\n%s```\n", ecsRulesBack)
	b.p("- EventBridge Scheduler: each line of `scheduler-1.2-enabled.txt` names a saved schedule file. Copy each file to a `scheduler-2.0-*.json` file, set its `TaskDefinitionArn` to the 2.0 revision, " +
		"and apply the copy: `aws scheduler update-schedule --region \"$AWS_REGION\" --cli-input-json 'file://scheduler-2.0-<group>@<name>.json'`. Keep the saved 1.2 files for the way back.\n")
	b.p("Way back: the saved task definitions above, on restored databases (guide: Roll back), with the Hasura grace period from `hasura-grace-1.2-saved.txt` " +
		"and the autoscaling from `scaling-1.2-saved.json`. Point each rule back at its 1.2 targets from `rule-1.2-targets-<rule>.json` " +
		"(`aws events put-targets --region \"$AWS_REGION\" --rule <rule> --cli-input-json file://rule-1.2-targets-<rule>.json`), " +
		"then turn on again only what the records list, from the saved files as they are:\n")
	b.p("```bash\n%s%s```\n", ecsRulesBack, ecsSchedulerBack)
}

// alreadyOn2 is true when every Databrain service runs a 2.x or later tag. The
// report's verdict uses the same rule (checks.On2).
func alreadyOn2(in *install) bool { return checks.On2(in.Services) }

// workloads returns one entry per workload (a workload can have more than one container).
func workloads(in *install) []probe.Service {
	seen := map[string]bool{}
	var out []probe.Service
	ordered := sorted(in.Services)
	sort.SliceStable(ordered, func(i, j int) bool { return !ordered[i].Init && ordered[j].Init })
	for _, s := range ordered {
		k := s.Kind + "/" + s.Workload
		if s.Workload == "" {
			k = s.Name
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		if s.Workload == "" {
			s.Workload = s.Name
		}
		out = append(out, s)
	}
	return out
}

func sorted(svcs []probe.Service) []probe.Service {
	rank := map[string]int{"hasura": 0, "hasura-cdb": 0, "hasura-cdb-migration": 1, "express": 2, "forecast": 3, "csv": 4, "app": 5, "mcp": 6, "other": 7}
	out := append([]probe.Service(nil), svcs...)
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Component] != rank[out[j].Component] {
			return rank[out[i].Component] < rank[out[j].Component]
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// firstOf returns the first workload of the given components, preferring the
// ones that serve (Deployments, StatefulSets, ECS services, containers) over Jobs.
func firstOf(in *install, comps ...string) *probe.Service {
	for _, serving := range []bool{true, false} {
		for _, c := range comps {
			for _, s := range workloads(in) {
				if s.Component == c && (s.Kind != "cronjob" && s.Kind != "job") == serving {
					s := s
					return &s
				}
			}
		}
	}
	return nil
}

func hasComponent(in *install, c string) bool { return firstOf(in, c) != nil }

// serving reports whether a workload runs all the time (not a Job or CronJob).
func serving(s probe.Service) bool {
	return !s.Init && s.Kind != "cronjob" && s.Kind != "job" && s.Kind != "daemonset" && s.Kind != "daemon"
}

// versionsOf lists the tags the serving workloads of one install run.
func versionsOf(in *install) string {
	seen := map[string]bool{}
	var tags []string
	for _, s := range in.Services {
		if serving(s) && s.Component != "other" && !seen[s.Tag] {
			seen[s.Tag] = true
			tags = append(tags, s.Tag)
		}
	}
	sort.Strings(tags)
	if len(tags) == 0 {
		return "not read"
	}
	return strings.Join(tags, ", ")
}

// engineOf is the app database engine the check connected to: cockroach, postgres or "".
func engineOf(r *rep) string {
	c := r.find("db.version")
	switch {
	case c == nil:
		return ""
	case strings.HasPrefix(c.Detail, "CockroachDB"):
		return "cockroach"
	case strings.HasPrefix(c.Detail, "PostgreSQL"):
		return "postgres"
	}
	return ""
}

// servingOf is the one serving workload of the given components, or nil.
func servingOf(in *install, comps ...string) *probe.Service {
	for _, c := range comps {
		for _, s := range workloads(in) {
			if s.Component == c && serving(s) {
				s := s
				return &s
			}
		}
	}
	return nil
}

// unsure lists the shapes the runbook does not write commands for. Each one sends
// the customer to Databrain support instead of a step that could leave part of
// the install stopped.
func unsure(in *install, r *rep) []string {
	var out []string
	if _, hn := hasuraDB(in); hn != "" && !strings.HasPrefix(dbNameFrom(r), "<") && hn != dbNameFrom(r) {
		cn := dbNameFrom(r)
		out = append(out, fmt.Sprintf("The check read the database `%s`, but Hasura uses `%s`. Run the check again with Hasura's database in `DATABRAIN_CHECK_DB_URL`.", cn, hn))
	}
	if in.Platform != "kubernetes" && in.Platform != "ecs" {
		var old, newer bool
		hasuras := 0
		for _, s := range in.Services {
			if s.Component == "other" || s.Component == "hasura-cdb-migration" {
				continue
			}
			if s.Component == "hasura" || s.Component == "hasura-cdb" {
				hasuras++
			}
			if v, ok := checks.ParseVer(s.Tag); ok && v.Major >= 2 {
				newer = true
			} else {
				old = true
			}
		}
		if old && newer {
			out = append(out, "Some Databrain containers already run 2.x and some run 1.x.")
		}
		if hasuras != 1 {
			out = append(out, fmt.Sprintf("The check found %d Hasura containers in this Compose project; the runbook needs exactly one.", hasuras))
		}
		if h := servingOf(in, "hasura", "hasura-cdb"); h != nil {
			eng := engineOf(r)
			if (eng == "postgres" && h.Component == "hasura-cdb") || (eng == "cockroach" && h.Component == "hasura") {
				out = append(out, fmt.Sprintf("The app database is %s, but Hasura (`%s`) runs the image for the other engine.", map[string]string{"postgres": "PostgreSQL", "cockroach": "CockroachDB"}[eng], h.Workload))
			}
		}
		return out
	}
	if c := r.find("platform.ecs"); c != nil && in.Platform == "ecs" {
		out = append(out, "The ECS check did not finish ("+oneLine(c.Detail)+"), so the list of services may be incomplete.")
	}
	var old, newer bool
	for _, s := range in.Services {
		if s.Init || s.Kind == "job" || s.Component == "other" {
			continue
		}
		if v, ok := checks.ParseVer(s.Tag); ok && v.Major >= 2 {
			newer = true
		} else {
			old = true
		}
	}
	if old && newer {
		out = append(out, "Some serving workloads already run 2.x and some run 1.x.")
	}
	if h := servingOf(in, "hasura", "hasura-cdb"); h != nil {
		if h.Replicas == 0 {
			out = append(out, fmt.Sprintf("Hasura (`%s`) runs 0 replicas today.", h.Workload))
		}
		eng := engineOf(r)
		if (eng == "postgres" && h.Component == "hasura-cdb") || (eng == "cockroach" && h.Component == "hasura") {
			out = append(out, fmt.Sprintf("The app database is %s, but Hasura (`%s`) runs the image for the other engine.", map[string]string{"postgres": "PostgreSQL", "cockroach": "CockroachDB"}[eng], h.Workload))
		}
	}
	hasuras := 0
	perWorkload := map[string]map[string]bool{}
	for _, s := range in.Services {
		k := s.Kind + "/" + s.Workload
		if perWorkload[k] == nil {
			perWorkload[k] = map[string]bool{}
		}
		if s.Component != "other" {
			perWorkload[k][s.Component] = true
		}
		if s.Kind == "daemonset" || s.Kind == "daemon" {
			out = append(out, fmt.Sprintf("Databrain runs as a DaemonSet (`%s`), which cannot be scaled to 0.", s.Workload))
		}
	}
	for _, s := range workloads(in) {
		if (s.Component == "hasura" || s.Component == "hasura-cdb") && serving(s) {
			hasuras++
		}
		if s.Init && s.Kind != "job" && s.Kind != "cronjob" {
			out = append(out, fmt.Sprintf("`%s` runs a Databrain image only as an init container, so the runbook cannot tell how to restart it.", s.Workload))
		}
	}
	if hasuras != 1 {
		out = append(out, fmt.Sprintf("The check found %d serving Hasura workloads; the runbook needs exactly one.", hasuras))
	}
	var shared []string
	for k, comps := range perWorkload {
		if len(comps) > 1 {
			shared = append(shared, "`"+strings.TrimPrefix(k, "/")+"`")
		}
	}
	sort.Strings(shared)
	if len(shared) > 0 {
		out = append(out, "More than one Databrain service runs in one workload ("+strings.Join(shared, ", ")+"), so they cannot start in the guide's order.")
	}
	if in.Platform == "kubernetes" {
		if in.Mixed {
			owners := strings.Join(in.Releases, ", ")
			if len(in.Releases) == 1 {
				owners += " and plain manifests"
			}
			out = append(out, "More than one owner deploys these workloads ("+owners+").")
		}
		if in.Helm != nil && in.Helm.Status != "deployed" {
			out = append(out, fmt.Sprintf("Helm release `%s` has status `%s`, not `deployed`.", in.Helm.Name, in.Helm.Status))
		}
		if in.Release != "" && in.Helm == nil {
			out = append(out, fmt.Sprintf("The workloads name Helm release `%s`, but `helm list` did not confirm it. Run the check again where `helm` can read the release, or tell us how you deploy.", in.Release))
		}
		for _, s := range in.Services {
			if s.ReleaseNS != "" && s.ReleaseNS != in.Group {
				out = append(out, fmt.Sprintf("Helm stores release `%s` in namespace `%s`, not in `%s`.", s.Release, s.ReleaseNS, in.Group))
				break
			}
		}
	}
	return out
}

// workloadRefs lists the Databrain workloads as kind/name for kubectl, with
// CronJobs when withCron is set. Jobs are left out.
func workloadRefs(in *install, withCron bool) string {
	var refs []string
	for _, s := range workloads(in) {
		if s.Kind == "deployment" || s.Kind == "statefulset" || (withCron && s.Kind == "cronjob") {
			refs = append(refs, shq(s.Kind+"/"+s.Workload))
		}
	}
	return strings.Join(refs, " ")
}

func hasKind(in *install, kind string) bool {
	for _, s := range in.Services {
		if s.Kind == kind {
			return true
		}
	}
	return false
}

// migrationImage is the CockroachDB migration Job image, in the customer's
// registry when the serving Hasura comes from one.
func migrationImage(in *install) string {
	if m := firstOf(in, "hasura-cdb-migration"); m != nil {
		return img20(m, "", "")
	}
	return img20(servingOf(in, "hasura-cdb"), "public.ecr.aws/databrain/dbn-hasura-cdb-migration:"+Target, "hasura-cdb-migration")
}

// ingressCount is the number of ingress objects the check found in a namespace.
func ingressCount(r *rep, ns string) int {
	c := r.find("platform.facts")
	if c == nil || len(c.Data) == 0 {
		return 0
	}
	var facts map[string]string
	if json.Unmarshal(c.Data, &facts) != nil {
		return 0
	}
	n := 0
	fmt.Sscan(facts["kubernetes ingresses in "+ns], &n)
	return n
}

// sqlIdent quotes a database name for SQL, leaving a <placeholder> as it is.
func sqlIdent(name string) string {
	if strings.HasPrefix(name, "<") {
		return name
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// migrationLike is the serving Hasura with its component set to the migration Job,
// so the Job image lands in the same registry.
func migrationLike(in *install) probe.Service {
	if h := servingOf(in, "hasura-cdb"); h != nil {
		c := *h
		c.Component = "hasura-cdb-migration"
		return c
	}
	return probe.Service{Component: "other"}
}

// k8sWindowRecords starts the records of one window. It also forgets the CronJob
// list of an earlier window, so the stop step saves today's list.
const k8sWindowRecords = `: > hpa-removed-by-upgrade.txt
: > keda-paused-by-upgrade.txt
rm -f cronjobs-active-1.2.txt
`

// k8sRemoveHPA saves one autoscaler without its server fields (so it can be
// created again), removes it and records its name. A retry never overwrites the
// saved file with an empty one. The name is recorded before the delete, so a
// delete that is interrupted after the server took it is still put back.
const k8sRemoveHPA = `kubectl -n "$NAMESPACE" get hpa -o custom-columns='NAME:.metadata.name,TARGET:.spec.scaleTargetRef.kind,TARGET-NAME:.spec.scaleTargetRef.name,OWNER:.metadata.ownerReferences[*].kind'
HPA=<name>   # once for each autoscaler to remove
kubectl -n "$NAMESPACE" get hpa "$HPA" -o yaml > "hpa-$HPA.tmp" \
  && sed -e '/^  resourceVersion:/d' -e '/^  uid:/d' -e '/^  creationTimestamp:/d' -e '/^status:/,$d' "hpa-$HPA.tmp" > "hpa-removed-$HPA.yaml" \
  && { grep -qxF "$HPA" hpa-removed-by-upgrade.txt || echo "$HPA" >> hpa-removed-by-upgrade.txt; } \
  && kubectl -n "$NAMESPACE" delete hpa "$HPA"   # recorded first, so an interrupted delete is still put back
`

// k8sPauseKEDA pauses one ScaledObject and records it, unless it was paused already.
const k8sPauseKEDA = `kubectl -n "$NAMESPACE" get scaledobject -o yaml > scaledobjects-1.2-saved.yaml
SO=<name>   # once for each ScaledObject to pause
if ! paused=$(kubectl -n "$NAMESPACE" get scaledobject "$SO" -o jsonpath='{.metadata.annotations.autoscaling\.keda\.sh/paused}'); then
  echo "STOP: could not read $SO (see the error above). Nothing was changed. Fix it and run this again."
elif [ "$paused" = true ]; then
  echo "$SO is paused already: leave it"   # paused before the window, or by an earlier try (then the record has it)
else
  { grep -qxF "$SO" keda-paused-by-upgrade.txt || echo "$SO" >> keda-paused-by-upgrade.txt; } \
    && kubectl -n "$NAMESPACE" annotate scaledobject "$SO" autoscaling.keda.sh/paused=true   # recorded first
fi
`

// k8sAutoscalersBack puts back only the autoscalers this window removed or
// paused, on success and on the way back. An autoscaler that exists again (the
// chart made it) is kept as it is.
const k8sAutoscalersBack = "```bash\n" +
	"[ -f hpa-removed-by-upgrade.txt ] && while read -r h; do\n" +
	"  kubectl -n \"$NAMESPACE\" create -f \"hpa-removed-$h.yaml\" || echo \"$h: not created (see above); if it exists already, it is kept as it is\"\n" +
	"done < hpa-removed-by-upgrade.txt\n" +
	"[ -f keda-paused-by-upgrade.txt ] && while read -r so; do\n" +
	"  kubectl -n \"$NAMESPACE\" annotate scaledobject \"$so\" autoscaling.keda.sh/paused-\n" +
	"done < keda-paused-by-upgrade.txt\n```\n"

func kindOf(s *probe.Service) string {
	if s == nil || s.Kind == "" {
		return "deployment"
	}
	return s.Kind
}

func countOf(s *probe.Service) int {
	if s == nil {
		return 1
	}
	return s.Replicas
}

// img20 is the image a step should use: the 2.0 image for s, in the customer's own
// registry when they use one. as, when set, swaps the component (the migration Job
// takes its registry from the serving Hasura).
func img20(s *probe.Service, fallback, as string) string {
	if s == nil {
		return fallback
	}
	if as != "" {
		c := *s
		c.Component = as
		s = &c
	}
	if m := mirror(*s); m != "" {
		return m
	}
	return image20(*s)
}

func ifName(s *probe.Service, format string) string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf(format, s.Workload)
}

func workloadLabel(s probe.Service) string {
	switch {
	case s.ComposeService != "":
		return s.ComposeService
	case s.Kind != "":
		return s.Kind + "/" + s.Workload
	case s.Workload != "":
		return s.Workload
	}
	return s.Name
}

func composeDir(in *install) string {
	for _, s := range in.Services {
		if s.ComposeDir != "" {
			return s.ComposeDir
		}
	}
	return ""
}

func composeFiles(in *install) []string {
	for _, s := range in.Services {
		if len(s.ComposeFiles) > 0 {
			return s.ComposeFiles
		}
	}
	return nil
}

// dbNameFrom reads the database name from the address the check connected to.
func dbNameFrom(r *rep) string {
	if u, err := url.Parse(r.Options["database"]); err == nil {
		n := strings.Trim(u.Path, "/")
		if q := u.Query(); q.Get("dbname") != "" || q.Get("database") != "" {
			n = "" // a query parameter picks the database: too easy to get wrong, leave it to the operator
		}
		if n != "" && !strings.ContainsAny(n, "/ ;'\"") {
			return n
		}
	}
	return "<app database>"
}

// shq quotes a value for a Bash assignment or argument.
func shq(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func uniq(in []string) []string {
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

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// hasuraDB is the host:port and database named in the serving Hasura's
// HASURA_GRAPHQL_DATABASE_URL. Both are "" when the check could not read it (for
// example when it comes from a Secret).
func hasuraDB(in *install) (endpoint, name string) {
	h := servingOf(in, "hasura", "hasura-cdb")
	if h == nil {
		return "", ""
	}
	return dbOf(h.EnvSafe["HASURA_GRAPHQL_DATABASE_URL"])
}

// checkedDB is the host:port and database the check itself read.
func checkedDB(r *rep) (endpoint, name string) { return dbOf(r.Options["database"]) }

// dbOf is the host:port and database name of a URL. The host:port is "" when the
// URL alone does not settle the server; the name is "" when it does not settle
// the database (see report.DBEndpoint).
func dbOf(raw string) (endpoint, name string) {
	endpoint, name, ok := report.DBEndpoint(raw)
	if !ok {
		return "", name // the name can still show a mismatch
	}
	return endpoint, name
}

// sameDB tells if the report proves the check read Hasura's database: same name
// on the same host and port. A service alias or a proxy cannot be proved here.
func sameDB(in *install, r *rep) bool {
	he, hn := hasuraDB(in)
	ce, cn := checkedDB(r)
	return hn != "" && he != "" && hn == cn && he == ce
}

// confirmDB asks the operator to check the backup target when the report cannot
// show that the checked database is the one Hasura uses.
func confirmDB(b *builder, in *install, r *rep) {
	if sameDB(in, r) {
		return
	}
	b.p("First confirm that `%s` is the database in Hasura's `HASURA_GRAPHQL_DATABASE_URL`, on the same server. "+
		"The check could not prove it (it could not read that setting, or Hasura reaches the database by another address). Back up the database Hasura uses.\n", in.DBName)
}

// reportsNow is today's IS_ENABLE_SCHEDULE_REPORT on the backend, for the way back to it.
func reportsNow(in *install) string {
	be := servingOf(in, "express")
	if be == nil {
		return "not read (the check did not find the backend): note each backend's and worker's setting before you change it"
	}
	if v := be.EnvSafe["IS_ENABLE_SCHEDULE_REPORT"]; v != "" {
		return "`" + v + "`"
	}
	for _, n := range be.EnvNames {
		if n == "IS_ENABLE_SCHEDULE_REPORT" {
			return "set from a secret or reference the check cannot read: keep that reference to put back later"
		}
	}
	if in.Platform == "kubernetes" {
		return "not seen (it can still come from `envFrom`): note each backend's and worker's setting before you change it"
	}
	return "not set"
}

// ecsSchedules finds the EventBridge rules and EventBridge Scheduler schedules that
// start a Databrain task definition in the cluster, records the enabled ones,
// disables them and checks that they are disabled. A Databrain task definition
// is one of the families of the services found, or one that runs a Databrain
// image. It runs in a subshell with errexit, so any failed call stops it with
// STOP and the operator does not go on with a schedule still enabled.
func ecsSchedules(in *install) string {
	var fams []string
	for _, s := range in.Services {
		if !probe.IsDatabrainImage(s.Image) {
			continue // only a family that runs a Databrain image is trusted without a look
		}
		if f := tdFamily(s.TaskDefinition); f != "" {
			fams = append(fams, f)
		}
	}
	sort.Strings(fams)
	return strings.Replace(ecsSchedulesScript, "@FAMILIES@", strings.Join(uniq(fams), " "), 1)
}

// tdFamily is the family of an ECS task definition ARN (or family:revision).
func tdFamily(td string) string {
	f := td[strings.LastIndex(td, "/")+1:]
	if i := strings.Index(f, ":"); i >= 0 {
		f = f[:i]
	}
	if strings.Trim(f, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
		return "" // not a family name: leave it to the image check
	}
	return f
}

const ecsSchedulesScript = `( set -eu -o pipefail
FAMILIES=' @FAMILIES@ '   # task definition families of the Databrain services above
# a databrain/ path part, or a Databrain image name, as whole parts of the image reference
IMAGES='(^|[[:space:]/])databrain/|(^|[[:space:]/])dbn-(app|express|hasura-cdb-migration|hasura-cdb|hasura|forecast|csv|mcp)(-[a-z0-9]+)*(:|@|[[:space:]]|$)'
[ -f schedules-1.2-enabled.txt ] && [ -f scheduler-1.2-enabled.txt ] || { echo "Run the line that starts this window's records first." >&2; exit 1; }
CLUSTER_ARN=$(aws ecs describe-clusters --region "$AWS_REGION" --clusters "$ECS_CLUSTER" --query 'clusters[0].clusterArn' --output text)
case "$CLUSTER_ARN" in arn:*) ;; *) echo "cluster $ECS_CLUSTER not found in $AWS_REGION" >&2; exit 1 ;; esac
# dbn <task definition>: true for a Databrain task definition. A failed read stops the block.
dbn() {
  fam=${1##*/}; fam=${fam%%:*}
  case "$FAMILIES" in *" $fam "*) return 0 ;; esac
  imgs=$(aws ecs describe-task-definition --region "$AWS_REGION" --task-definition "$1" \
    --query 'taskDefinition.containerDefinitions[].image' --output text) || exit 1
  grep -Eq "$IMAGES" <<< "$imgs"
}
# EventBridge rules. A rule that also starts other tasks is listed, not changed.
: > schedules-1.2-shared.txt
names=$(aws events list-rule-names-by-target --region "$AWS_REGION" --target-arn "$CLUSTER_ARN" --query 'RuleNames[]' --output text)
printf '%s\n' "$names" | tr '\t' '\n' | grep -v '^$' > rules-on-cluster.tmp || true
while read -r rule <&3; do
  state=$(aws events describe-rule --region "$AWS_REGION" --name "$rule" --query State --output text)
  [ "$state" = DISABLED ] && continue   # a rule that is off starts nothing (one this block disabled is in the record)
  aws events list-targets-by-rule --region "$AWS_REGION" --rule "$rule" \
    --query 'Targets[].[Arn, EcsParameters.TaskDefinitionArn]' --output text > targets.tmp
  mine=0 other=0
  while read -r arn td <&4; do
    if [ "$arn" = "$CLUSTER_ARN" ] && dbn "$td"; then mine=$((mine + 1)); else other=$((other + 1)); fi
  done 4< targets.tmp
  [ "$mine" -gt 0 ] || continue
  grep -qxF "$rule" schedules-1.2-enabled.txt && continue
  if [ "$other" -gt 0 ] || [ "$state" != ENABLED ]; then
    echo "$rule ($state)" >> schedules-1.2-shared.txt   # other tasks, or an enabled state enable-rule cannot put back
  else
    # save its targets as they are now (the 1.2 task definitions), for the way back
    aws events list-targets-by-rule --region "$AWS_REGION" --rule "$rule" --output json > "rule-1.2-targets-$rule.json"
    echo "$rule" >> schedules-1.2-enabled.txt
  fi
done 3< rules-on-cluster.tmp
while read -r rule; do
  aws events disable-rule --region "$AWS_REGION" --name "$rule"
  [ "$(aws events describe-rule --region "$AWS_REGION" --name "$rule" --query State --output text)" = DISABLED ] \
    || { echo "rule $rule is still enabled" >&2; exit 1; }
done < schedules-1.2-enabled.txt
# EventBridge Scheduler: save each enabled schedule whole, so it can be put back as it was.
aws scheduler list-schedules --region "$AWS_REGION" \
  --query "Schedules[?Target.Arn=='$CLUSTER_ARN'].[GroupName, Name]" --output text > schedules-on-cluster.tmp
while read -r grp name <&3; do
  f="scheduler-1.2-$grp@$name.json"   # @ is not allowed in group or schedule names
  awk -v g="$grp" -v n="$name" '($1 "") == (g "") && ($2 "") == (n "") {found = 1} END {exit !found}' scheduler-1.2-enabled.txt && continue
  out=$(aws scheduler get-schedule --region "$AWS_REGION" --group-name "$grp" --name "$name" \
    --query '[State, Target.EcsParameters.TaskDefinitionArn]' --output text)
  read -r state td <<< "$out"
  [ "$state" = ENABLED ] && dbn "$td" || continue
  aws scheduler get-schedule --region "$AWS_REGION" --group-name "$grp" --name "$name" \
    --query '{Description: Description, StartDate: StartDate, EndDate: EndDate, ScheduleExpressionTimezone: ScheduleExpressionTimezone, KmsKeyArn: KmsKeyArn, ActionAfterCompletion: ActionAfterCompletion, GroupName: GroupName, Name: Name, ScheduleExpression: ScheduleExpression, FlexibleTimeWindow: FlexibleTimeWindow, Target: Target, State: State}' \
    --output json | grep -v '": null,$' > "$f"
  echo "$grp $name $f" >> scheduler-1.2-enabled.txt
done 3< schedules-on-cluster.tmp
while read -r grp name f; do
  aws scheduler update-schedule --region "$AWS_REGION" --cli-input-json "file://$f" --state DISABLED > /dev/null
  [ "$(aws scheduler get-schedule --region "$AWS_REGION" --group-name "$grp" --name "$name" --query State --output text)" = DISABLED ] \
    || { echo "schedule $grp/$name is still enabled" >&2; exit 1; }
done < scheduler-1.2-enabled.txt
rm -f rules-on-cluster.tmp targets.tmp schedules-on-cluster.tmp
echo "Rules to enable again at the end:"; cat schedules-1.2-enabled.txt
echo "Scheduler schedules to put back at the end:"; cat scheduler-1.2-enabled.txt
if [ -s schedules-1.2-shared.txt ]; then
  echo "These enabled rules also start tasks of other applications, or are in an enabled state this block does not put back. Decide each one (below), then run this block again:" >&2
  cat schedules-1.2-shared.txt >&2; exit 2
fi
)
# not "( ... ) && ...": bash ignores set -e inside a subshell on the left of && or ||
if [ $? -eq 0 ]; then echo "SCHEDULES PAUSED"; else echo "STOP: the schedules are not all paused. Do not stop the services or go on: read the message above, fix it and run this block again."; fi
`

// ecsRulesBack enables again only the rules the stop step disabled.
const ecsRulesBack = `while read -r rule; do
  aws events enable-rule --region "$AWS_REGION" --name "$rule"
done < schedules-1.2-enabled.txt
`

// ecsSchedulerBack puts back the saved Scheduler schedules as they were (enabled).
const ecsSchedulerBack = `while read -r grp name f; do
  aws scheduler update-schedule --region "$AWS_REGION" --cli-input-json "file://$f" > /dev/null
done < scheduler-1.2-enabled.txt
`

// ecsStillRunning lists every task in the cluster that is not STOPPED yet, 100 at a time.
const ecsStillRunning = `# list every task not STOPPED yet, draining tasks included (100 at a time)
{ aws ecs list-tasks --region "$AWS_REGION" --cluster "$ECS_CLUSTER" --desired-status RUNNING --query 'taskArns' --output text
  aws ecs list-tasks --region "$AWS_REGION" --cluster "$ECS_CLUSTER" --desired-status STOPPED --query 'taskArns' --output text
} | tr '\t' '\n' | grep . | xargs -r -n 100 aws ecs describe-tasks --region "$AWS_REGION" --cluster "$ECS_CLUSTER" \
  --query 'tasks[?lastStatus!=` + "`STOPPED`" + `].[group,lastStatus,taskDefinitionArn]' --output text --tasks
`

func groupsOf(in []string, n int) [][]string {
	var out [][]string
	for len(in) > n {
		out = append(out, in[:n])
		in = in[n:]
	}
	if len(in) > 0 {
		out = append(out, in)
	}
	return out
}
