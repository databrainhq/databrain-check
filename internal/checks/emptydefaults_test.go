package checks

import (
	"strings"
	"testing"

	"github.com/databrainhq/databrain-check/internal/report"
)

func TestJudgeEmptyDefaults(t *testing.T) {
	if c := JudgeEmptyValues(nil); c.Status != report.Pass {
		t.Fatalf("upgraded install: empty values %s, want PASS", c.Status)
	}
	if c := JudgeDefaults(nil); c.Status != report.Pass {
		t.Fatalf("upgraded install: defaults %s, want PASS", c.Status)
	}
	cols := []EmptyColumn{
		{Name: "datamartTables.isHide", HasDefault: true, NullRows: 13},
		{Name: "externalDashboards.metadata", HasDefault: true, NullRows: 2},
		{Name: "companyWorkspaces.creatorMode", HasDefault: false, NullRows: 0},
	}
	e := JudgeEmptyValues(cols)
	if e.Status != report.Info || !strings.Contains(e.Detail, "15 empty values in 2 columns") ||
		!strings.Contains(e.Detail, "datamartTables.isHide (13)") || !strings.Contains(e.Fix, "isActive to false") {
		t.Fatalf("empty values: got %s %q %q", e.Status, e.Detail, e.Fix)
	}
	if d := JudgeDefaults(cols); d.Status != report.Warn || !strings.Contains(d.Detail, "companyWorkspaces.creatorMode") {
		t.Fatalf("missing default: got %s %q", d.Status, d.Detail)
	}
}

func TestJudgeClientTypeFallThrough(t *testing.T) {
	if c := JudgeClientTypeFallThrough([]string{"0", "0", "0"}); c.Status != report.Pass {
		t.Fatalf("no fall-through: got %s, want PASS", c.Status)
	}
	c := JudgeClientTypeFallThrough([]string{"1", "0", "2"})
	if c.Status != report.Warn || c.Detail != "fall_through 1, workspace_fall_through 2" {
		t.Fatalf("fall-through: got %s %q", c.Status, c.Detail)
	}
}

func TestNotNullColumnsQuery(t *testing.T) {
	for _, c := range NotNullColumns {
		if !strings.Contains(QNotNullColumns, "('"+c[0]+"', '"+c[1]+"')") {
			t.Fatalf("query misses %s.%s", c[0], c[1])
		}
	}
	if len(NotNullColumns) != 23 {
		t.Fatalf("got %d columns, want 23 (18 from BETA-1330, 5 from BETA-1331)", len(NotNullColumns))
	}
}
