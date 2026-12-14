package redact

import (
	"strings"
	"testing"
)

// A report is meant to be shared, so no database URL form may carry its
// password or token into it.
func TestURLNeverKeepsTheSecret(t *testing.T) {
	const secret = "S3cretValue"
	cases := []struct {
		name, raw, keep string
	}{
		{"user and password", "postgres://admin:" + secret + "@db.internal:5432/databrain?sslmode=require", "db.internal:5432"},
		{"password in query", "snowflake://acct/db?user=bob&password=" + secret + "&warehouse=wh", "warehouse=wh"},
		{"token as user", "databricks://token:" + secret + "@host.cloud.databricks.com:443/sql/1.0/warehouses/x", "host.cloud.databricks.com"},
		{"access key in query", "clickhouse://host:9000/db?access_key=" + secret, "host:9000"},
		{"keyword DSN", "host=db user=admin password=" + secret + " dbname=x", ""},
		{"password with # breaks parsing", "postgres://admin:ab#" + secret + "@db/x", ""},
		{"secret in fragment", "mysql://db.internal/x#" + secret, "db.internal"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := URL(c.raw)
			if strings.Contains(got, secret) {
				t.Fatalf("URL(%q) = %q: the secret is still there", c.raw, got)
			}
			if c.keep != "" && !strings.Contains(got, c.keep) {
				t.Fatalf("URL(%q) = %q: lost %q, which the report needs", c.raw, got, c.keep)
			}
		})
	}
}
