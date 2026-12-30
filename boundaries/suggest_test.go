package boundaries

import (
	"testing"

	"codemap/scanner"
)

func TestSuggestForbidsOnlyUnusedDirections(t *testing.T) {
	draft := Suggest(Observe(graphOf(nil, map[string][]string{
		"ui/a.ts": {"db/a.ts", "log/a.ts"}, "ui/b.ts": {"db/a.ts", "log/a.ts"}, "ui/c.ts": {"db/a.ts", "log/a.ts"},
		"log/a.ts": {"ui/a.ts"}, // log and ui import each other: no direction
	}), scanner.IsTestFile))
	if len(draft.Forbid) != 1 || draft.Forbid[0].From != "db" || draft.Forbid[0].To != "ui" {
		t.Fatalf("forbid = %+v, want only db -> ui", draft.Forbid)
	}
	if !draft.IgnoreTests || len(draft.Layers) != 2 {
		t.Errorf("draft = %+v", draft)
	}
}
