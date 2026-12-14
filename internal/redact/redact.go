// Package redact keeps secrets and, on request, object names out of a report.
package redact

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"
)

// URL returns the URL with any user, password and secret-looking query values
// removed. Input that does not parse as a URL is masked whole.
func URL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		if raw == "" {
			return ""
		}
		return "[hidden]"
	}
	u.User = nil
	q := u.Query()
	for k := range q {
		if secretKey(k) {
			q.Set(k, "hidden")
		}
	}
	u.RawQuery = q.Encode()
	u.Fragment = ""
	return u.String()
}

var secretWords = regexp.MustCompile(`(?i)(pass|pwd|secret|token|key|auth|cred|cert|signature|sig$|session|cookie|private|jwt|bearer|dsn|connection|conn_str)`)

func secretKey(k string) bool { return secretWords.MatchString(k) }

// Namer hides schema, table and column names when Hide is set, so a prospect can
// share the shape of their data without its names.
type Namer struct{ Hide bool }

// Name returns n, or a short stable hash of it.
func (n Namer) Name(s string) string {
	if !n.Hide {
		return s
	}
	h := sha256.Sum256([]byte(s))
	return "name_" + hex.EncodeToString(h[:])[:8]
}
