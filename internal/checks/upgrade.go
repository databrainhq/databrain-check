// Package checks holds the judgement for each mode: what is fine, what to look
// at, and what blocks the upgrade, install or proof of concept.
package checks

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/databrainhq/databrain-check/internal/db"
	"github.com/databrainhq/databrain-check/internal/probe"
	"github.com/databrainhq/databrain-check/internal/report"
)

// Upgrade SQL. Copied from the Databrain 2.0 upgrade guide so the results match.
const (
	QVersion       = `SELECT version()`
	QVector        = `SELECT count(*) FROM pg_available_extensions WHERE name = 'vector'`
	QReadCommitted = `SHOW CLUSTER SETTING sql.txn.read_committed_isolation.enabled`
	QDupTokens     = `SELECT "companyId", lower(btrim("name")) AS normalized_name, count(*) AS token_count
FROM public."apiTokens"
GROUP BY "companyId", lower(btrim("name"))
HAVING count(*) > 1`
	QColumnOrder = `WITH expected(table_name, visible_columns) AS (
  VALUES
    ('scheduleEmailReports', ARRAY['id','guestToken','externalDashboardId','emails','timeConfigurations','nextScheduledAt',
      'subject','sharingSettingsId','createdAt','updatedAt','isInternal','isDownloadFile','downloadFileFormat','embedId',
      'createdByIdentifier','lastSendPdfDelivery','unsubscribeToken','isDisabled','disabledAt','disabledReason','lastSendStatus',
      'lastSendAt','lastSendError','consecutiveFailures','reportAccessToken','reportAccessExpiresAt','clientId','writeNonce',
      'createdByUserId']::STRING[]),
    ('revisions', ARRAY['id','companyId','objectType','objectId','version','snapshot','snapshotHash','authorId','authorKind',
      'source','note','name','restoredFromVersion','createdAt','summary','expectedUpdatedAt']::STRING[])
), observed AS (
  SELECT table_name, column_name, row_number() OVER (PARTITION BY table_name ORDER BY ordinal_position) AS position
  FROM information_schema.columns
  WHERE table_schema = 'public' AND table_name IN ('scheduleEmailReports', 'revisions') AND is_hidden = 'NO'
)
SELECT observed.table_name, position, column_name AS found, visible_columns[position] AS expected
FROM observed JOIN expected USING (table_name)
WHERE column_name IS DISTINCT FROM visible_columns[position]
ORDER BY observed.table_name, position`
	QCopiedDashboards = `SELECT DISTINCT d.id AS dashboard_id, m.id AS metric_id
FROM "externalDashboards" AS d
JOIN "externalDashboardMetrics" AS dm ON dm."externalDashboardId" = d.id
JOIN "externalMetrics" AS m ON m.id = dm."externalMetricId" AND m."companyId" = d."companyId"
CROSS JOIN LATERAL unnest(regexp_split_to_array(
  m.query,
  $re$(?i)(?:"client_id"|(?:^|[^[:alnum:]_])client_id)\s*=\s*'$re$
)) WITH ORDINALITY AS part(sql_tail, position)
WHERE d."isClientScopeEnabled" IS TRUE
  AND NULLIF(d."defaultClientId", '') IS NOT NULL
  AND m."isCreatedByClient" IS TRUE
  AND m."isMarkedDeleted" IS FALSE
  AND m."clientId" = d."defaultClientId"
  AND part.position > 1
  AND replace(substring(part.sql_tail FROM $re$^((?:''|[^'])*)'$re$), chr(39) || chr(39), chr(39))
      NOT IN (d."defaultClientId", 'client_id_variable')
  AND COALESCE(m."datasetMetricSettings" ->> 'isUseRawSQL', 'false') <> 'true'
  AND COALESCE(m."datasetMetricSettings" #>> '{newDatasetSettings,isSqlMode}', 'false') <> 'true'
ORDER BY dashboard_id, metric_id`
	QMigrations = `SELECT version, dirty FROM hdb_catalog.schema_migrations ORDER BY version DESC LIMIT 1`
	QCounts     = `SELECT
  (SELECT count(*) FROM public."companies") AS companies,
  (SELECT count(*) FROM public."externalDashboards") AS dashboards,
  (SELECT count(*) FROM public."externalMetrics") AS metrics,
  (SELECT count(*) FROM public."scheduleEmailReports") AS scheduled_reports`
	QSessionsPG = `SELECT coalesce(application_name, ''), count(*)
FROM pg_stat_activity
WHERE backend_type = 'client backend' AND pid <> pg_backend_pid() AND datname IS NOT NULL
GROUP BY 1 ORDER BY 2 DESC`
	QSizePG     = `SELECT pg_database_size(current_database())`
	QCanWritePG = `SELECT coalesce(bool_or(has_table_privilege(c.oid, 'INSERT')), false)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind = 'r' AND n.nspname = 'public'`
)

// UpgradeQueries lists the SQL the upgrade mode may run, for --show-queries.
func UpgradeQueries() map[string]string {
	return map[string]string{
		"version": QVersion, "vector (Postgres)": QVector, "read committed (CockroachDB)": QReadCommitted,
		"duplicate API token names": QDupTokens, "report and revision column order (CockroachDB)": QColumnOrder,
		"copied client dashboards": QCopiedDashboards, "Hasura migration version": QMigrations,
		"object counts": QCounts, "open sessions (Postgres)": QSessionsPG, "database size (Postgres)": QSizePG,
		"login can write (Postgres)":                   QCanWritePG,
		"columns the upgrade makes NOT NULL":           QNotNullColumns,
		"empty values, counted per column":             countNullSQL("<table>", "<column>"),
		"client column types read through another row": QClientTypeFallThrough,
	}
}

var semverRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)

// Ver is a parsed X.Y.Z.
type Ver struct{ Major, Minor, Patch int }

// ParseVer reads "1.2.49" or "v25.4.8"; ok is false for tags like "latest".
func ParseVer(s string) (Ver, bool) {
	m := semverRe.FindStringSubmatch(s)
	if m == nil {
		return Ver{}, false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	c, _ := strconv.Atoi(m[3])
	return Ver{a, b, c}, true
}

func (v Ver) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

// AddPlatformChecks judges the Databrain services found on Docker, Kubernetes or ECS.
func AddPlatformChecks(s *report.Section, svcs []probe.Service, facts map[string]string) {
	if len(svcs) == 0 {
		s.Add(report.Check{ID: "platform.found", Title: "Databrain services", Status: report.Info,
			Detail: "none found from this machine",
			Fix:    "Run the check where docker or kubectl can see Databrain, or add --ecs for Amazon ECS. The database checks below still work."})
		return
	}
	groups := map[string][]string{}
	tags := map[string]int{}
	registries := map[string]bool{}
	cockroach := false
	appURL := ""
	keycloakOff := false
	for _, v := range svcs {
		key := v.Platform + ": " + v.Group
		groups[key] = append(groups[key], strings.TrimSuffix(fmt.Sprintf("%s (%s:%s, %s", v.Component, v.Image, v.Tag, report.CountLabel(v.Platform, v.Name, v.Replicas)), ", ")+")")
		if v.Component != "other" && v.Component != "hasura-cdb-migration" {
			tags[v.Tag]++
		}
		registries[v.Registry] = true
		if strings.Contains(v.Component, "cdb") {
			cockroach = true
		}
		if u := v.EnvSafe["HOSTED_APP_URL"]; u != "" {
			appURL = u
		}
		if strings.EqualFold(v.EnvSafe["DBN_KEYCLOAK"], "off") {
			keycloakOff = true
		}
	}
	var lines []string
	for k, v := range groups {
		sort.Strings(v)
		lines = append(lines, k+": "+strings.Join(v, ", "))
	}
	sort.Strings(lines)
	s.Add(report.Check{ID: "platform.found", Title: "Databrain services", Status: report.Info, Detail: strings.Join(lines, "; "), Data: svcs})
	if len(facts) > 0 {
		s.Add(report.Check{ID: "platform.facts", Title: "Platform", Status: report.Info, Data: facts, Detail: joinMap(facts)})
		if facts["openshift"] == "yes" {
			s.Add(report.Check{ID: "platform.openshift", Title: "OpenShift", Status: report.Warn, Detail: "OpenShift found",
				Fix: "The App cannot bind port 80 on OpenShift. Use the non-root port settings from the guide."})
		}
	}

	var versions []string
	for t := range tags {
		versions = append(versions, t)
	}
	sort.Strings(versions)
	switch on2 := servingTags(svcs); {
	case AllOn2(svcs) && len(on2) > 1:
		// Already on 2.x, with different patch tags: there is no 2.0.0 upgrade to
		// do, but the tags should still match. Only the workloads On2 counts are
		// named, so a finished 1.2.x Job is not a "different tag".
		s.Add(report.Check{ID: "platform.version", Title: "Databrain version", Status: report.Pass, Detail: strings.Join(on2, ", ") + ": already on 2.x"})
		s.Add(report.Check{ID: "platform.tags", Title: "Databrain tags", Status: report.Warn, Detail: "services run different 2.x tags: " + strings.Join(on2, ", "),
			Fix: "Move every Databrain service to the same 2.x tag."})
	case AllOn2(svcs):
		v, _ := ParseVer(on2[0])
		s.Add(report.Check{ID: "platform.version", Title: "Databrain version", Status: report.Pass, Detail: v.String() + ": already on 2.x"})
	case len(versions) > 1:
		s.Add(report.Check{ID: "platform.version", Title: "Databrain version", Status: report.Warn, Detail: "services run different tags: " + strings.Join(versions, ", "),
			Fix: "Move every Databrain service to the same tag before the upgrade."})
	case len(versions) == 1:
		v, ok := ParseVer(versions[0])
		switch {
		case !ok:
			s.Add(report.Check{ID: "platform.version", Title: "Databrain version", Status: report.Warn, Detail: "tag " + versions[0] + " has no version number",
				Fix: "Pin a numbered tag such as 1.2.49, so you know what runs and can roll back."})
		case v.Major == 1 && v.Minor < 2:
			s.Add(report.Check{ID: "platform.version", Title: "Databrain version", Status: report.Fail, Detail: v.String(),
				Fix: "Move to 1.2.49 first and check it, then upgrade to 2.0."})
		case v.Major >= 2:
			s.Add(report.Check{ID: "platform.version", Title: "Databrain version", Status: report.Pass, Detail: v.String() + ": already on 2.x"})
		default:
			s.Add(report.Check{ID: "platform.version", Title: "Databrain version", Status: report.Pass, Detail: v.String() + ": can upgrade to 2.0 directly"})
		}
	}
	var regs []string
	for r := range registries {
		regs = append(regs, r)
	}
	sort.Strings(regs)
	if !(len(regs) == 1 && regs[0] == "public.ecr.aws") {
		s.Add(report.Check{ID: "platform.registry", Title: "Image registry", Status: report.Info, Detail: strings.Join(regs, ", "),
			Fix: "You use your own registry: copy the 2.0 images into it before the window."})
	}
	if cockroach {
		s.Add(report.Check{ID: "platform.engine", Title: "App database", Status: report.Info, Detail: "CockroachDB images in use (dbn-hasura-cdb)"})
	}
	if appURL == "" {
		s.Add(report.Check{ID: "platform.hosted_app_url", Title: "HOSTED_APP_URL", Status: report.Warn, Detail: "not set on any service found",
			Fix: "2.0 needs HOSTED_APP_URL on the backend: the exact address people open, for example https://analytics.example.com. Without it, sign-in returns HTTP 403."})
	} else {
		s.Add(report.Check{ID: "platform.hosted_app_url", Title: "HOSTED_APP_URL", Status: report.Pass, Detail: appURL})
	}
	if keycloakOff {
		s.Add(report.Check{ID: "platform.keycloak", Title: "Sign-in", Status: report.Info, Detail: "built-in sign-in (DBN_KEYCLOAK=off)"})
	}
}

// On2 is true when every serving Databrain service of one install runs a 2.x or
// later tag. Init containers, Jobs and unknown images do not count. The runbook
// uses the same rule, so the report and the runbook agree.
func On2(svcs []probe.Service) bool {
	n := 0
	for _, s := range svcs {
		if s.Component == "other" || s.Init || s.Kind == "job" {
			continue
		}
		v, ok := ParseVer(s.Tag)
		if !ok || v.Major < 2 {
			return false
		}
		n++
	}
	return n > 0
}

// servingTags lists the tags of the workloads On2 counts, sorted.
func servingTags(svcs []probe.Service) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range svcs {
		if s.Component == "other" || s.Init || s.Kind == "job" || seen[s.Tag] {
			continue
		}
		seen[s.Tag] = true
		out = append(out, s.Tag)
	}
	sort.Strings(out)
	return out
}

// AllOn2 is On2 for every install (platform and group) in svcs.
func AllOn2(svcs []probe.Service) bool {
	byInstall := map[string][]probe.Service{}
	for _, s := range svcs {
		k := s.Platform + "\x00" + s.Group
		byInstall[k] = append(byInstall[k], s)
	}
	for _, in := range byInstall {
		if !On2(in) {
			return false
		}
	}
	return len(byInstall) > 0
}

// AppURLFrom returns the HOSTED_APP_URL found on the services, if any.
func AppURLFrom(svcs []probe.Service) string {
	for _, v := range svcs {
		if u := v.EnvSafe["HOSTED_APP_URL"]; u != "" {
			return u
		}
	}
	return ""
}

// AddUpgradeDBChecks runs the read-only database checks from the 2.0 guide.
func AddUpgradeDBChecks(ctx context.Context, s *report.Section, c *db.Conn) {
	if c.Engine != db.Postgres && c.Engine != db.Cockroach {
		s.Add(report.Check{ID: "db.engine", Title: "App database", Status: report.Fail, Detail: c.Engine,
			Fix: "The Databrain app database must be Postgres or CockroachDB. Point --db-url at the app database, not a warehouse."})
		return
	}
	err := c.ReadOnly(ctx, func(q db.Querier) error {
		dbVersion(ctx, s, q, c)
		pooler(s, c)
		if c.Engine == db.Postgres {
			one(ctx, s, q, "db.vector", "pgvector extension", QVector, func(v string) report.Check {
				if v == "0" {
					return report.Check{Status: report.Fail, Detail: "not available on this server",
						Fix: "Install pgvector on the Postgres server (or use an image that has it), then check again. Contact Databrain support if you cannot."}
				}
				return report.Check{Status: report.Pass, Detail: "available"}
			})
		} else {
			one(ctx, s, q, "db.read_committed", "Read committed isolation", QReadCommitted, func(v string) report.Check {
				if strings.EqualFold(v, "false") {
					return report.Check{Status: report.Pass, Detail: "false"}
				}
				return report.Check{Status: report.Fail, Detail: v,
					Fix: "Ask your cluster admin to run: SET CLUSTER SETTING sql.txn.read_committed_isolation.enabled = false; The migration Job cannot run while it is true."}
			})
		}
		blocker := report.Warn
		if c.Engine == db.Cockroach {
			blocker = report.Fail
		}
		rows(ctx, s, q, "db.dup_tokens", "Duplicate API token names", QDupTokens, func(r [][]string) report.Check {
			if len(r) == 0 {
				return report.Check{Status: report.Pass, Detail: "none"}
			}
			var data []map[string]string
			for _, x := range r {
				data = append(data, map[string]string{"companyId": x[0], "tokens": x[2]})
			}
			return report.Check{Status: blocker, Detail: fmt.Sprintf("%d groups of tokens share a name in the same company", len(r)), Data: data,
				Fix: "Rename all but one token in each group (see \"Before the window\" in the upgrade guide). Names must be unique per company, ignoring case and spaces."}
		})
		if c.Engine == db.Cockroach {
			rows(ctx, s, q, "db.column_order", "Report and revision columns", QColumnOrder, func(r [][]string) report.Check {
				if len(r) == 0 {
					return report.Check{Status: report.Pass, Detail: "layout matches"}
				}
				return report.Check{Status: report.Fail, Detail: fmt.Sprintf("%d columns differ from the supported layout", len(r)), Data: r,
					Fix: "Do not drop or recreate the tables. Send this report and your version to Databrain support."}
			})
		}
		copied := QCopiedDashboards
		rows(ctx, s, q, "db.copied_dashboards", "Copied client dashboards", copied, func(r [][]string) report.Check {
			if len(r) == 0 {
				return report.Check{Status: report.Pass, Detail: "no matches"}
			}
			return report.Check{Status: report.Warn, Detail: fmt.Sprintf("%d charts compare client_id to a different client", len(r)), Data: r,
				Fix: "Keep the current settings and charts. Send this report to Databrain support before upgrading."}
		}, `isClientScopeEnabled`, strings.Replace(copied, `d."isClientScopeEnabled" IS TRUE`, `d."createdBy" = d."defaultClientId"`, 1))
		emptyDefaults(ctx, s, q)
		rows(ctx, s, q, "db.migrations", "Hasura migration version", QMigrations, func(r [][]string) report.Check {
			if len(r) == 0 {
				return report.Check{Status: report.Info, Detail: "no row"}
			}
			if r[0][1] == "true" {
				return report.Check{Status: report.Fail, Detail: r[0][0] + " is marked dirty (a migration stopped half way)",
					Fix: "Send this report to Databrain support before the upgrade."}
			}
			return report.Check{Status: report.Info, Detail: r[0][0]}
		}, "schema_migrations", `SELECT 'not recorded in this database (Hasura can keep it in its metadata database)', 'false'`)
		rows(ctx, s, q, "db.counts", "Size of your Databrain data", QCounts, func(r [][]string) report.Check {
			if len(r) == 0 {
				return report.Check{Status: report.Info}
			}
			x := r[0]
			return report.Check{Status: report.Info, Detail: fmt.Sprintf("%s companies, %s dashboards, %s metrics, %s scheduled reports", x[0], x[1], x[2], x[3]),
				Data: map[string]string{"companies": x[0], "dashboards": x[1], "metrics": x[2], "scheduledReports": x[3]}}
		})
		if c.Engine == db.Postgres {
			rows(ctx, s, q, "db.size", "Database size", QSizePG, func(r [][]string) report.Check {
				n, _ := strconv.ParseFloat(r[0][0], 64)
				return report.Check{Status: report.Info, Detail: fmt.Sprintf("%.1f GiB: keep at least twice this free for a backup and a test restore", n/(1<<30))}
			})
			rows(ctx, s, q, "db.sessions", "Open connections", QSessionsPG, func(r [][]string) report.Check {
				var parts []string
				for _, x := range r {
					name := x[0]
					if name == "" {
						name = "(no name)"
					}
					parts = append(parts, name+" "+x[1])
				}
				if len(parts) == 0 {
					parts = []string{"none besides this check"}
				}
				return report.Check{Status: report.Info, Detail: strings.Join(parts, ", "),
					Fix: "During the window, stop every service that uses this database before the backup."}
			})
			rows(ctx, s, q, "db.can_write", "This login", QCanWritePG, func(r [][]string) report.Check {
				if len(r) > 0 && r[0][0] == "true" {
					return report.Check{Status: report.Info, Detail: "can write. This tool still only reads; a read-only login is enough for it."}
				}
				return report.Check{Status: report.Info, Detail: "read-only"}
			})
		}
		return nil
	})
	readOnlyFailed(s, err)
}

// readOnlyFailed records a read-only transaction that could not start, so the
// report never reads as fully checked when no database check ran.
func readOnlyFailed(s *report.Section, err error) {
	if err == nil {
		return
	}
	s.Add(report.Check{ID: "db.readonly", Title: "App database checks", Status: report.Skip,
		Detail: "could not start a read-only transaction: " + err.Error(),
		Fix:    "The database checks did not run. Check that the login can read this database and that it answers in time, then run the check again."})
}

func dbVersion(ctx context.Context, s *report.Section, q db.Querier, c *db.Conn) {
	var v string
	if err := q.QueryRowContext(ctx, QVersion).Scan(&v); err != nil {
		s.Add(report.Check{ID: "db.version", Title: "Database version", Status: report.Skip, Detail: err.Error()})
		return
	}
	short := strings.Fields(v)
	if c.Engine == db.Cockroach {
		ver := ""
		for _, f := range short {
			if strings.HasPrefix(f, "v") {
				ver = f
				break
			}
		}
		pv, ok := ParseVer(ver)
		supported := map[string]bool{"25.2": true, "25.4": true, "26.2": true, "26.4": true}
		key := fmt.Sprintf("%d.%d", pv.Major, pv.Minor)
		st, fix := report.Pass, ""
		if !ok || !supported[key] {
			st, fix = report.Fail, "Databrain 2.0 supports CockroachDB v25.2, v25.4, v26.2 and v26.4. Upgrade the cluster first."
		}
		s.Add(report.Check{ID: "db.version", Title: "Database version", Status: st, Detail: "CockroachDB " + ver, Fix: fix})
		return
	}
	major := 0
	if len(short) > 1 {
		major, _ = strconv.Atoi(strings.SplitN(short[1], ".", 2)[0])
	}
	st, fix := report.Pass, ""
	switch {
	case major == 0:
		st = report.Info
	case major < 14:
		st, fix = report.Fail, "Use Postgres 14 or newer."
	case major == 14:
		st, fix = report.Warn, "Postgres 14 works for this upgrade but is past end of life. Plan a separate move to 16 or 17."
	}
	s.Add(report.Check{ID: "db.version", Title: "Database version", Status: st, Detail: strings.Join(short[:min(2, len(short))], " "), Fix: fix})
}

func pooler(s *report.Section, c *db.Conn) {
	h := strings.ToLower(c.Host)
	if c.Port == "6432" || strings.Contains(h, "pooler") || strings.Contains(h, "pgbouncer") || strings.Contains(h, "proxy") {
		s.Add(report.Check{ID: "db.pooler", Title: "Connection pooler", Status: report.Warn, Detail: "the address looks like a pooler or proxy",
			Fix: "For Hasura migrations use a direct connection or a session-mode pooler. A transaction-mode pooler can stop Hasura with a migration-lock error."})
	}
}

// one runs a single-value query and turns the value into a check.
func one(ctx context.Context, s *report.Section, q db.Querier, id, title, query string, judge func(string) report.Check) {
	rows(ctx, s, q, id, title, query, func(r [][]string) report.Check {
		if len(r) == 0 || len(r[0]) == 0 {
			return report.Check{Status: report.Skip, Detail: "no result"}
		}
		return judge(r[0][0])
	})
}

// rows runs a query and turns the rows into a check. When the error mentions
// retryOn, it runs the fallback query instead (older versions miss some columns).
// Inside a read-only transaction a failed statement aborts the transaction on
// Postgres, so a savepoint guards each query.
func rows(ctx context.Context, s *report.Section, q db.Querier, id, title, query string, judge func([][]string) report.Check, fallback ...string) {
	run := func(sqlText string) ([][]string, error) {
		_, _ = q.ExecContext(ctx, "SAVEPOINT dbc")
		r, err := db.Rows(ctx, q, 500, sqlText)
		if err != nil {
			_, _ = q.ExecContext(ctx, "ROLLBACK TO SAVEPOINT dbc")
		}
		return r, err
	}
	r, err := run(query)
	if err != nil && len(fallback) == 2 && strings.Contains(err.Error(), fallback[0]) {
		r, err = run(fallback[1])
	}
	if err != nil {
		msg := err.Error()
		if len(msg) > 200 {
			msg = msg[:200]
		}
		s.Add(report.Check{ID: id, Title: title, Status: report.Skip, Detail: "could not check: " + msg})
		return
	}
	c := judge(r)
	c.ID, c.Title = id, title
	s.Add(c)
}

func joinMap(m map[string]string) string {
	var p []string
	for k, v := range m {
		p = append(p, k+" "+v)
	}
	sort.Strings(p)
	return strings.Join(p, ", ")
}
