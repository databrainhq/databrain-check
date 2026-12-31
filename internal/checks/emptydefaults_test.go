package checks

import (
	"strings"
	"testing"

	"github.com/databrainhq/databrain-check/internal/report"
)

func TestJudgeEmptyDefaults(t *testing.T) {
	e, d := JudgeEmptyDefaults(nil)
	if e.Status != report.Pass || d.Status != report.Pass {
		t.Fatalf("upgraded install: got %s and %s, want PASS and PASS", e.Status, d.Status)
	}

	e, d = JudgeEmptyDefaults([]EmptyColumn{
		{Name: "datamartTables.isHide", HasDefault: true, NullRows: 13},
		{Name: "externalDashboards.metadata", HasDefault: true, NullRows: 2},
		{Name: "companyWorkspaces.creatorMode", HasDefault: false, NullRows: 0},
	})
	if e.Status != report.Info || !strings.Contains(e.Detail, "15 empty values in 2 columns") ||
		!strings.Contains(e.Detail, "datamartTables.isHide (13)") {
		t.Fatalf("empty values: got %s %q", e.Status, e.Detail)
	}
	if d.Status != report.Warn || !strings.Contains(d.Detail, "companyWorkspaces.creatorMode") {
		t.Fatalf("missing default: got %s %q", d.Status, d.Detail)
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
