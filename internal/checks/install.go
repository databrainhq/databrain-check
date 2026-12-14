package checks

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/databrainhq/databrain-check/internal/db"
	"github.com/databrainhq/databrain-check/internal/probe"
	"github.com/databrainhq/databrain-check/internal/report"
)

const QCanCreatePG = `SELECT has_database_privilege(current_database(), 'CREATE')`

// AddToolChecks says which ways to run Databrain this machine supports.
func AddToolChecks(ctx context.Context, s *report.Section, cloud probe.Cloud) {
	found := []string{}
	if out, err := exec.CommandContext(ctx, "docker", "compose", "version", "--short").Output(); err == nil {
		v := strings.TrimSpace(string(out))
		st, fix := report.Pass, ""
		if !strings.HasPrefix(strings.TrimPrefix(v, "v"), "2") && !strings.HasPrefix(strings.TrimPrefix(v, "v"), "5") {
			st, fix = report.Warn, "Use Docker Compose v2 or newer."
		}
		s.Add(report.Check{ID: "tools.compose", Title: "Docker Compose", Status: st, Detail: v, Fix: fix})
		found = append(found, "Docker Compose")
	}
	if _, err := exec.LookPath("kubectl"); err == nil {
		found = append(found, "kubectl")
		if out, err := exec.CommandContext(ctx, "helm", "version", "--short").Output(); err == nil {
			s.Add(report.Check{ID: "tools.helm", Title: "Helm", Status: report.Info, Detail: strings.TrimSpace(string(out))})
		}
	}
	if cloud.ECSTask {
		found = append(found, "Amazon ECS")
	}
	if len(found) == 0 {
		s.Add(report.Check{ID: "tools.runtime", Title: "Container platform", Status: report.Warn, Detail: "no Docker Compose or kubectl found here",
			Fix: "Install Docker with Compose v2 for one server, or run this check where kubectl reaches your Kubernetes cluster."})
		return
	}
	s.Add(report.Check{ID: "tools.runtime", Title: "Container platform", Status: report.Pass, Detail: strings.Join(found, ", ")})
}

// AddCloudCheck reports where the machine runs.
func AddCloudCheck(s *report.Section, c probe.Cloud) {
	d := c.Provider
	if c.InstanceType != "" {
		d += ", " + c.InstanceType
	}
	if c.Region != "" {
		d += ", " + c.Region
	}
	if c.Kubernetes {
		d += ", inside Kubernetes"
	}
	s.Add(report.Check{ID: "cloud.where", Title: "Where this runs", Status: report.Info, Detail: d, Data: c})
}

// AddInstallDBChecks checks a database meant to hold the Databrain app data.
func AddInstallDBChecks(ctx context.Context, s *report.Section, c *db.Conn) {
	if c.Engine != db.Postgres && c.Engine != db.Cockroach {
		s.Add(report.Check{ID: "db.engine", Title: "App database", Status: report.Fail, Detail: c.Engine,
			Fix: "Databrain keeps its own data in Postgres (14 or newer) or CockroachDB."})
		return
	}
	err := c.ReadOnly(ctx, func(q db.Querier) error {
		dbVersion(ctx, s, q, c)
		pooler(s, c)
		if c.Engine == db.Postgres {
			one(ctx, s, q, "db.vector", "pgvector extension", QVector, func(v string) report.Check {
				if v == "0" {
					return report.Check{Status: report.Fail, Detail: "not available", Fix: "Install pgvector on the Postgres server."}
				}
				return report.Check{Status: report.Pass, Detail: "available"}
			})
			one(ctx, s, q, "db.create", "This login can create tables", QCanCreatePG, func(v string) report.Check {
				if v == "true" {
					return report.Check{Status: report.Pass, Detail: "yes: Databrain can create its tables on first start"}
				}
				return report.Check{Status: report.Fail, Detail: "no", Fix: "Give the Databrain login CREATE on its database, or use the owner login."}
			})
		} else {
			one(ctx, s, q, "db.read_committed", "Read committed isolation", QReadCommitted, func(v string) report.Check {
				if strings.EqualFold(v, "false") {
					return report.Check{Status: report.Pass, Detail: "false"}
				}
				return report.Check{Status: report.Fail, Detail: v, Fix: "Set sql.txn.read_committed_isolation.enabled = false before installing."}
			})
		}
		var n string
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'`).Scan(&n); err == nil {
			st, d := report.Pass, "empty: ready for a new install"
			if n != "0" {
				st, d = report.Warn, fmt.Sprintf("already has %s tables in public", n)
			}
			s.Add(report.Check{ID: "db.empty", Title: "Database is empty", Status: st, Detail: d,
				Fix: "For a new install use an empty database. To upgrade an existing install, run: databrain-check upgrade"})
		}
		return nil
	})
	readOnlyFailed(s, err)
}
