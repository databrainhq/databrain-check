// Package report holds the result of one databrain-check run and writes it
// as JSON, HTML and a short terminal summary.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Status is the outcome of one check.
type Status string

const (
	Pass Status = "PASS" // works as needed
	Warn Status = "WARN" // works, but look at it before the upgrade or PoC
	Fail Status = "FAIL" // blocks the upgrade or install until fixed
	Info Status = "INFO" // a fact, no judgement
	Skip Status = "SKIP" // could not check (no access, not used, not given)
)

// Check is one line of the report.
type Check struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status Status `json:"status"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
	Data   any    `json:"data,omitempty"`
}

// Section groups checks, for example "Host" or "Database".
type Section struct {
	Name   string  `json:"name"`
	Checks []Check `json:"checks"`
	mu     sync.Mutex
}

// Add appends a check. Safe for concurrent use.
func (s *Section) Add(c Check) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Checks = append(s.Checks, c)
}

// Report is the whole result of one run.
type Report struct {
	Tool        string            `json:"tool"`
	ToolVersion string            `json:"toolVersion"`
	Mode        string            `json:"mode"`
	StartedAt   time.Time         `json:"startedAt"`
	DurationMS  int64             `json:"durationMs"`
	Options     map[string]string `json:"options,omitempty"`
	Summary     map[Status]int    `json:"summary"`
	Sections    []*Section        `json:"sections"`
	mu          sync.Mutex
}

// New starts a report for one mode.
func New(mode, version string) *Report {
	return &Report{Tool: "databrain-check", ToolVersion: version, Mode: mode, StartedAt: time.Now().UTC(), Options: map[string]string{}}
}

// Section returns the named section, creating it in call order.
func (r *Report) Section(name string) *Section {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.Sections {
		if s.Name == name {
			return s
		}
	}
	s := &Section{Name: name}
	r.Sections = append(r.Sections, s)
	return s
}

// Finish stamps the duration and counts each status.
func (r *Report) Finish() {
	r.DurationMS = time.Since(r.StartedAt).Milliseconds()
	r.Summary = map[Status]int{}
	for _, s := range r.Sections {
		for _, c := range s.Checks {
			r.Summary[c.Status]++
		}
	}
}

// ExitCode is 2 when any check failed, 1 when any warned, else 0.
func (r *Report) ExitCode() int {
	switch {
	case r.Summary[Fail] > 0:
		return 2
	case r.Summary[Warn] > 0:
		return 1
	}
	return 0
}

// WriteFiles writes report.json and report.html into dir and returns their paths.
func (r *Report) WriteFiles(dir string) (string, string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	jp := filepath.Join(dir, "report.json")
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(jp, b, 0o600); err != nil {
		return "", "", err
	}
	hp := filepath.Join(dir, "report.html")
	f, err := os.OpenFile(hp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	if err := writeHTML(f, r); err != nil {
		return "", "", err
	}
	return jp, hp, nil
}

var symbols = map[Status]string{Pass: "✔", Warn: "!", Fail: "✖", Info: "·", Skip: "-"}
var colors = map[Status]string{Pass: "\033[32m", Warn: "\033[33m", Fail: "\033[31m", Info: "\033[36m", Skip: "\033[90m"}

// PrintSummary writes a short, readable summary for the terminal.
func (r *Report) PrintSummary(w io.Writer, color bool) {
	paint := func(s Status, txt string) string {
		if !color {
			return txt
		}
		return colors[s] + txt + "\033[0m"
	}
	fmt.Fprintf(w, "\ndatabrain-check %s · mode %s · %.1fs\n", r.ToolVersion, r.Mode, float64(r.DurationMS)/1000)
	for _, s := range r.Sections {
		fmt.Fprintf(w, "\n%s\n", s.Name)
		for _, c := range s.Checks {
			line := fmt.Sprintf("  %s %-5s %s", symbols[c.Status], c.Status, c.Title)
			if c.Detail != "" {
				line += ": " + oneLine(c.Detail)
			}
			fmt.Fprintln(w, paint(c.Status, line))
			if c.Fix != "" && (c.Status == Fail || c.Status == Warn) {
				fmt.Fprintf(w, "          fix: %s\n", oneLine(c.Fix))
			}
		}
	}
	fmt.Fprintf(w, "\n%d pass · %d warn · %d fail · %d info · %d skipped\n",
		r.Summary[Pass], r.Summary[Warn], r.Summary[Fail], r.Summary[Info], r.Summary[Skip])
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}
