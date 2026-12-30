package boundaries

import (
	"fmt"
	"testing"
)

func TestSplitAccountsForEachViolationOnce(t *testing.T) {
	use := func(file, source string, line int) Violation {
		return Violation{Kind: KindSymbol, Rule: RuleRef{ID: "r"}, From: file, Symbol: "setTimeout", Source: source, Line: line}
	}
	before := Entries([]Violation{use("a.ts", "one", 1), use("a.ts", "two", 2), use("old.ts", "x", 1), use("fixed.ts", "x", 1)})
	added, old, gone := Split([]Violation{
		use("a.ts", "two", 7),         // moved
		use("a.ts", "one, edited", 8), // edited
		use("a.ts", "three", 9),       // one more than before
		use("new.ts", "x", 1),         // renamed file
		use("copy.ts", "x", 1),        // copied file
	}, before, map[string]string{"new.ts": "old.ts"})
	lines := func(violations []Violation) (out string) {
		for _, v := range violations {
			out += fmt.Sprintf("%s:%d ", v.From, v.Line)
		}
		return out
	}
	if got := lines(added); got != "a.ts:9 copy.ts:1 " {
		t.Errorf("added = %s", got)
	}
	if got := lines(old); got != "a.ts:7 a.ts:8 new.ts:1 " {
		t.Errorf("old = %s", got)
	}
	if len(gone) != 1 || gone[0].File != "fixed.ts" {
		t.Errorf("gone = %+v", gone)
	}
}
