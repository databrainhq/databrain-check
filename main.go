// databrain-check reads a machine, a Databrain install or a data warehouse and
// writes one report a person can read and choose to share. It only reads.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/databrainhq/databrain-check/internal/checks"
	"github.com/databrainhq/databrain-check/internal/db"
	"github.com/databrainhq/databrain-check/internal/probe"
	"github.com/databrainhq/databrain-check/internal/redact"
	"github.com/databrainhq/databrain-check/internal/report"
	"github.com/databrainhq/databrain-check/internal/runbook"
)

// version is set at build time.
var version = "dev"

const usage = `databrain-check: read-only checks for Databrain

Usage:
  databrain-check install   [flags]   Can this machine (and database) run Databrain?
  databrain-check upgrade   [flags]   Is this Databrain install ready for 2.0?
  databrain-check prospect  [flags]   What does this warehouse look like to Databrain?
  databrain-check runbook   report.json   Write the 2.0 upgrade runbook from a saved upgrade report
  databrain-check version

It only reads. It changes nothing and sends nothing. It writes report.html and
report.json into a new folder; read them, then share report.json if you want to.
The upgrade mode also writes runbook.md: the 2.0 upgrade steps for this install,
with its own names and counts filled in.

Give a database without putting the password on the command line:
  export DATABRAIN_CHECK_DB_URL='postgres://user:pass@host:5432/db'
or leave it unset and the tool asks for it (input hidden).

Database URLs:
  ` + db.SupportedSchemes + `

Run "databrain-check <mode> -h" for the flags of one mode.
`

type opts struct {
	out, dbFlag, dbEnv, namespace, ecs, region, appURL, diskPath                     string
	noColor, jsonOut, showQueries, noCloud, noNetwork, noDocker, noKube, hide, askDB bool
	maxTables                                                                        int
	timeout                                                                          time.Duration
}

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(64)
	}
	mode := os.Args[1]
	switch mode {
	case "version", "--version", "-v":
		fmt.Println("databrain-check", version)
		return
	case "help", "-h", "--help":
		fmt.Print(usage)
		return
	case "runbook":
		if len(os.Args) != 3 {
			fmt.Fprintln(os.Stderr, "Usage: databrain-check runbook path/to/report.json\nWrites runbook.md beside the report.")
			os.Exit(64)
		}
		rb, err := writeRunbook(os.Args[2], filepath.Join(filepath.Dir(os.Args[2]), "runbook.md"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "could not write the runbook:", err)
			os.Exit(65)
		}
		fmt.Println("Runbook:", abs(rb))
		return
	case "install", "upgrade", "prospect":
	default:
		fmt.Fprintf(os.Stderr, "unknown mode %q\n\n%s", mode, usage)
		os.Exit(64)
	}

	o := opts{}
	fs := flag.NewFlagSet(mode, flag.ExitOnError)
	fs.StringVar(&o.out, "out", "", "folder for the report (default ./databrain-check-<mode>-<time>)")
	fs.StringVar(&o.dbFlag, "db-url", "", "database URL (prefer the DATABRAIN_CHECK_DB_URL variable: flags show in the process list)")
	fs.StringVar(&o.dbEnv, "db-url-env", "DATABRAIN_CHECK_DB_URL", "environment variable that holds the database URL")
	fs.BoolVar(&o.askDB, "ask-db", mode == "prospect", "ask for the database URL when none is given")
	fs.BoolVar(&o.noColor, "no-color", os.Getenv("NO_COLOR") != "", "plain terminal output")
	fs.BoolVar(&o.jsonOut, "json", false, "also print report.json to stdout")
	fs.BoolVar(&o.showQueries, "show-queries", false, "print every query this mode can run, then stop")
	fs.DurationVar(&o.timeout, "timeout", 5*time.Minute, "stop after this long")
	if mode != "prospect" {
		fs.StringVar(&o.appURL, "app-url", "", "the address people open for Databrain (found from HOSTED_APP_URL when not given)")
		fs.StringVar(&o.diskPath, "disk-path", defaultDisk(), "the disk to check for free space")
		fs.BoolVar(&o.noCloud, "no-cloud-metadata", false, "do not ask the cloud metadata service for the instance type and region")
		fs.BoolVar(&o.noNetwork, "no-network", false, "make no call to the internet: skip the registry, licence and CDN checks and the cloud metadata service (your own app URL is still checked)")
		fs.BoolVar(&o.noDocker, "no-docker", false, "do not look at Docker")
		fs.BoolVar(&o.noKube, "no-kubernetes", false, "do not look at Kubernetes")
		fs.StringVar(&o.namespace, "namespace", "", "Kubernetes namespace (default: all you can read)")
	}
	if mode == "upgrade" {
		fs.StringVar(&o.ecs, "ecs", "", `look at Amazon ECS through the aws CLI: a cluster name, or "all"`)
		fs.StringVar(&o.region, "region", "", "AWS region for --ecs")
	}
	if mode == "prospect" {
		fs.BoolVar(&o.hide, "hide-names", false, "replace schema and table names with short hashes in the report")
		fs.IntVar(&o.maxTables, "max-tables", 2000, "most tables to read on BigQuery")
	}
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: databrain-check %s [flags]\n\n", mode)
		fs.PrintDefaults()
	}
	_ = fs.Parse(os.Args[2:])

	if o.showQueries {
		printQueries(mode)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	r := report.New(mode, version)
	dbURL := resolveDB(&o)
	if o.dbFlag != "" {
		fmt.Fprintln(os.Stderr, "note: --db-url shows in the process list. Next time use DATABRAIN_CHECK_DB_URL.")
	}
	fmt.Fprintf(os.Stderr, "databrain-check %s: %s (read only)...\n", version, mode)

	switch mode {
	case "install":
		runInstall(ctx, r, o, dbURL)
	case "upgrade":
		runUpgrade(ctx, r, o, dbURL)
	case "prospect":
		if dbURL == "" {
			fmt.Fprintln(os.Stderr, "prospect needs a warehouse URL: set DATABRAIN_CHECK_DB_URL or pass --db-url")
			os.Exit(64)
		}
		runProspect(ctx, r, o, dbURL)
	}
	r.Finish()

	dir := o.out
	if dir == "" {
		dir = fmt.Sprintf("databrain-check-%s-%s", mode, time.Now().Format("20060102-150405"))
	}
	jp, hp, err := r.WriteFiles(dir)
	color := !o.noColor && term.IsTerminal(int(os.Stdout.Fd()))
	r.PrintSummary(os.Stdout, color)
	if err != nil {
		fmt.Fprintln(os.Stderr, "could not write the report:", err)
		os.Exit(70)
	}
	fmt.Printf("\nReport: %s\n        %s\n", abs(hp), abs(jp))
	if mode == "upgrade" {
		if rb, err := writeRunbook(jp, filepath.Join(dir, "runbook.md")); err != nil {
			fmt.Fprintln(os.Stderr, "could not write the runbook:", err)
		} else {
			fmt.Printf("Runbook: %s\n", abs(rb))
		}
	}
	fmt.Println("Read it first. Then send report.json to your Databrain contact if you want to.")
	if o.jsonOut {
		b, _ := os.ReadFile(jp)
		os.Stdout.Write(b)
	}
	os.Exit(r.ExitCode())
}

func runInstall(ctx context.Context, r *report.Report, o opts, dbURL string) {
	cloud := cloudOf(ctx, o)
	where := r.Section("Where it runs")
	checks.AddCloudCheck(where, cloud)
	h := probe.ReadHost(ctx, o.diskPath)
	probe.AddHostChecks(r.Section("Machine"), h, 40)
	checks.AddToolChecks(ctx, r.Section("Container platform"), cloud)
	svcs, facts := platform(ctx, o, r)
	if len(svcs) > 0 {
		r.Section("Container platform").Add(report.Check{ID: "platform.existing", Title: "Databrain already runs here", Status: report.Info,
			Detail: fmt.Sprintf("%d services found", len(svcs)), Fix: "To check it for 2.0, run: databrain-check upgrade", Data: facts})
	}
	net := r.Section("Network")
	checkInternet(ctx, net, o)
	if o.appURL != "" {
		probe.CheckAppURL(ctx, net, o.appURL)
	}
	if dbURL != "" {
		withDB(ctx, r, dbURL, func(c *db.Conn) { checks.AddInstallDBChecks(ctx, r.Section("App database"), c) })
	} else {
		r.Section("App database").Add(report.Check{ID: "db.skipped", Title: "App database", Status: report.Skip,
			Detail: "no database given", Fix: "Set DATABRAIN_CHECK_DB_URL to an empty Postgres or CockroachDB database to check it too."})
	}
}

func runUpgrade(ctx context.Context, r *report.Report, o opts, dbURL string) {
	cloud := cloudOf(ctx, o)
	checks.AddCloudCheck(r.Section("Where it runs"), cloud)
	h := probe.ReadHost(ctx, o.diskPath)
	probe.AddHostChecks(r.Section("Machine"), h, 30)
	svcs, facts := platform(ctx, o, r)
	if o.ecs != "" {
		es, err := probe.ECS(ctx, o.ecs, o.region)
		if err != nil {
			r.Section("Databrain install").Add(report.Check{ID: "platform.ecs", Title: "Amazon ECS", Status: report.Skip, Detail: err.Error(),
				Fix: "The aws CLI needs read access: ecs:ListClusters, ecs:ListServices, ecs:DescribeServices, ecs:DescribeTaskDefinition."})
		}
		svcs = append(svcs, es...)
	}
	checks.AddPlatformChecks(r.Section("Databrain install"), svcs, facts)
	addHelm(ctx, r.Section("Databrain install"), svcs)
	net := r.Section("Network")
	checkInternet(ctx, net, o)
	app := o.appURL
	if app == "" {
		app = checks.AppURLFrom(svcs)
	}
	if app != "" {
		probe.CheckAppURL(ctx, net, app)
	}
	if dbURL == "" {
		r.Section("App database").Add(report.Check{ID: "db.skipped", Title: "App database", Status: report.Skip, Detail: "no database given",
			Fix: "Set DATABRAIN_CHECK_DB_URL to the Databrain app database (a read-only login is enough) and run again."})
		return
	}
	withDB(ctx, r, dbURL, func(c *db.Conn) { checks.AddUpgradeDBChecks(ctx, r.Section("App database"), c) })
}

func runProspect(ctx context.Context, r *report.Report, o opts, dbURL string) {
	r.Options["hideNames"] = fmt.Sprint(o.hide)
	withDB(ctx, r, dbURL, func(c *db.Conn) {
		checks.AddProspectChecks(ctx, r.Section("Connection"), r.Section("Data shape"), c, redact.Namer{Hide: o.hide}, o.maxTables)
	})
}

func withDB(ctx context.Context, r *report.Report, dbURL string, fn func(*db.Conn)) {
	c, err := db.Open(ctx, dbURL)
	if err != nil {
		why, answered := db.Reason(err)
		fix := "Check the address, port, login and that this machine is allowed to connect (firewall, allowlist, VPN)."
		if answered {
			fix = "The database was reached and refused the login. Fix what its message says (password, user, database name, quota), then run again."
		}
		r.Section("Connection").Add(report.Check{ID: "db.connect", Title: "Connect", Status: report.Fail,
			Detail: scrub(why+". Full error: "+err.Error(), dbURL), Fix: fix})
		return
	}
	defer c.Close()
	if r.Options["hideNames"] != "true" {
		r.Options["database"] = c.Display
	}
	fn(c)
}

// scrub removes the raw URL (and its password) from driver errors.
func scrub(msg, raw string) string {
	if raw != "" {
		msg = strings.ReplaceAll(msg, raw, redact.URL(raw))
	}
	return msg
}

func platform(ctx context.Context, o opts, r *report.Report) ([]probe.Service, map[string]string) {
	var svcs []probe.Service
	facts := map[string]string{}
	if !o.noDocker {
		s, info, err := probe.Docker(ctx)
		if err == nil {
			facts["docker"] = info
			svcs = append(svcs, s...)
		}
	}
	if !o.noKube {
		s, f, err := probe.Kubernetes(ctx, o.namespace)
		for k, v := range f {
			facts["kubernetes "+k] = v
		}
		if err == nil {
			svcs = append(svcs, s...)
		} else if f["context"] != "" {
			r.Section("Databrain install").Add(report.Check{ID: "platform.kubernetes", Title: "Kubernetes", Status: report.Skip, Detail: err.Error(),
				Fix: "kubectl needs get/list on deployments, statefulsets, daemonsets, jobs and cronjobs. Use --namespace to look at one namespace."})
		}
	}
	return svcs, facts
}

// addHelm records the Helm releases in the namespaces that run Databrain, so the
// runbook can name the release, chart and chart version.
func addHelm(ctx context.Context, s *report.Section, svcs []probe.Service) {
	seen := map[string]bool{}
	var nss []string
	for _, v := range svcs {
		if v.Platform == "kubernetes" && !seen[v.Group] {
			seen[v.Group] = true
			nss = append(nss, v.Group)
		}
	}
	if len(nss) == 0 {
		return
	}
	sort.Strings(nss)
	rels, err := probe.HelmReleases(ctx, nss)
	switch {
	case err != nil && len(rels) == 0:
		s.Add(report.Check{ID: "platform.helm", Title: "Helm releases", Status: report.Skip, Detail: err.Error(),
			Fix: "Without helm, or without read access to the release Secrets, the runbook leaves the release and chart for you to fill in."})
	case len(rels) == 0:
		s.Add(report.Check{ID: "platform.helm", Title: "Helm releases", Status: report.Info, Detail: "none: the workloads are not managed by Helm"})
	default:
		var names []string
		for _, h := range rels {
			names = append(names, fmt.Sprintf("%s/%s (%s %s)", h.Namespace, h.Name, h.Chart, h.ChartVersion))
		}
		s.Add(report.Check{ID: "platform.helm", Title: "Helm releases", Status: report.Info, Detail: strings.Join(names, ", "), Data: rels})
	}
}

// writeRunbook turns a saved report.json into runbook.md and returns its path.
func writeRunbook(reportPath, out string) (string, error) {
	b, err := os.ReadFile(reportPath)
	if err != nil {
		return "", err
	}
	md, err := runbook.FromJSON(b)
	if err != nil {
		return "", err
	}
	return out, os.WriteFile(out, []byte(md), 0o600)
}

// checkInternet checks the public hosts a self-hosted install may use, unless
// --no-network asks for no call to the internet at all.
func checkInternet(ctx context.Context, s *report.Section, o opts) {
	if o.noNetwork {
		s.Add(report.Check{ID: "net.skipped", Title: "Internet hosts", Status: report.Skip,
			Detail: "not checked (--no-network): no call was made to public.ecr.aws, licence.usedatabrain.com or cdn.usedatabrain.com",
			Fix:    "None needed if you copy the images to your own registry and upload licence files by hand."})
		return
	}
	probe.CheckTargets(ctx, s, probe.UpgradeTargets)
}

func cloudOf(ctx context.Context, o opts) probe.Cloud {
	if o.noNetwork {
		return probe.Cloud{Provider: "not checked (--no-network)"}
	}
	if o.noCloud {
		return probe.Cloud{Provider: "not checked (--no-cloud-metadata)"}
	}
	return probe.DetectCloud(ctx)
}

func resolveDB(o *opts) string {
	if o.dbFlag != "" {
		return o.dbFlag
	}
	if v := os.Getenv(o.dbEnv); v != "" {
		return v
	}
	if !o.askDB || !term.IsTerminal(int(os.Stdin.Fd())) {
		return ""
	}
	fmt.Fprint(os.Stderr, "Database URL (input hidden, Enter to skip): ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		return strings.TrimSpace(line)
	}
	return strings.TrimSpace(string(b))
}

func printQueries(mode string) {
	var q map[string]string
	switch mode {
	case "upgrade":
		q = checks.UpgradeQueries()
	case "install":
		q = map[string]string{"version": checks.QVersion, "vector (Postgres)": checks.QVector, "read committed (CockroachDB)": checks.QReadCommitted,
			"login can create (Postgres)": checks.QCanCreatePG, "empty database": `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'`}
	case "prospect":
		q = checks.ProspectQueries()
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	w := io.Writer(os.Stdout)
	fmt.Fprintf(w, "Every query %q can run. All of them only read.\n", mode)
	for _, k := range keys {
		fmt.Fprintf(w, "\n-- %s\n%s;\n", k, strings.TrimSpace(q[k]))
	}
}

func defaultDisk() string {
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return string(filepath.Separator)
}

func abs(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}
