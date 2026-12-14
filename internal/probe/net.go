package probe

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/koushik-databrain/databrain-check/internal/redact"
	"github.com/koushik-databrain/databrain-check/internal/report"
)

// Target is an address a Databrain install may need to reach.
type Target struct {
	URL      string
	Why      string
	Required bool // a failure is FAIL instead of WARN
}

// UpgradeTargets are the outbound addresses a self-hosted install uses.
var UpgradeTargets = []Target{
	{URL: "https://public.ecr.aws/v2/", Why: "pull Databrain images (not needed if you copy them to a private registry)"},
	{URL: "https://licence.usedatabrain.com/", Why: "get licence updates (optional: you can upload licence files by hand)"},
	{URL: "https://cdn.usedatabrain.com/", Why: "get plugin updates that your install then serves (optional)"},
}

// CheckTargets makes one HTTPS request to each target. Any HTTP answer means the
// network path works; the status code does not matter.
func CheckTargets(ctx context.Context, s *report.Section, targets []Target) {
	cl := &http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, t := range targets {
		u, _ := url.Parse(t.URL)
		start := time.Now()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, t.URL, nil)
		req.Header.Set("User-Agent", "databrain-check")
		resp, err := cl.Do(req)
		ms := time.Since(start).Milliseconds()
		id := "net." + u.Hostname()
		if err != nil {
			st := report.Warn
			if t.Required {
				st = report.Fail
			}
			s.Add(report.Check{ID: id, Title: "Reach " + u.Hostname(), Status: st, Detail: "no answer: " + shortErr(err),
				Fix: fmt.Sprintf("Allow outbound HTTPS (port 443) to %s. It is needed to %s.", u.Hostname(), t.Why)})
			continue
		}
		resp.Body.Close()
		s.Add(report.Check{ID: id, Title: "Reach " + u.Hostname(), Status: report.Pass,
			Detail: fmt.Sprintf("answered in %d ms; needed to %s", ms, t.Why)})
	}
}

// CheckAppURL opens the address people use for Databrain and reports its TLS certificate.
func CheckAppURL(ctx context.Context, s *report.Section, raw string) {
	safe := redact.URL(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		s.Add(report.Check{ID: "net.app", Title: "Your Databrain address", Status: report.Warn, Detail: "not a full URL: " + safe,
			Fix: "Use the exact address people open, for example https://analytics.example.com."})
		return
	}
	cl := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	resp, err := cl.Do(req)
	if err != nil {
		s.Add(report.Check{ID: "net.app", Title: "Your Databrain address", Status: report.Warn, Detail: safe + ": no answer from here: " + shortErr(err),
			Fix: "Fine if this machine is outside your network. Run the check where users or the app can reach it."})
		return
	}
	defer resp.Body.Close()
	d := fmt.Sprintf("%s answered HTTP %d", safe, resp.StatusCode)
	st := report.Pass
	if u.Scheme != "https" {
		st, d = report.Warn, d+"; it is not HTTPS"
	}
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		left := time.Until(resp.TLS.PeerCertificates[0].NotAfter)
		d += fmt.Sprintf("; certificate valid for %d more days", int(left.Hours()/24))
		if left < 14*24*time.Hour {
			st = report.Warn
		}
	}
	s.Add(report.Check{ID: "net.app", Title: "Your Databrain address", Status: st, Detail: d})
}

// TCPReach tells if host:port accepts a connection from here.
func TCPReach(host, port string) (time.Duration, error) {
	start := time.Now()
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 5*time.Second)
	if err != nil {
		return 0, err
	}
	c.Close()
	return time.Since(start), nil
}

func shortErr(err error) string {
	var te *tls.CertificateVerificationError
	if errors.As(err, &te) {
		return "TLS certificate not trusted (a proxy may inspect traffic)"
	}
	s := err.Error()
	if len(s) > 140 {
		s = s[:137] + "..."
	}
	return s
}
