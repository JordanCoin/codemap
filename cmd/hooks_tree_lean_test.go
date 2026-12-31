package cmd

import (
	"strings"
	"testing"
)

func TestPickTreeLeanShedsExtrasBeforeDepth(t *testing.T) {
	sizes := map[string]int{"": 120, "1": 90, "2": 60}
	render := func(lean string) string { return strings.Repeat("x", sizes[lean]) }
	for budget, want := range map[int]string{200: "", 100: "1", 70: "2", 10: "2"} {
		if got, fits := pickTreeLean(render, budget); got != want || fits != (budget >= 60) {
			t.Errorf("budget %d: lean %q fits %v, want %q", budget, got, fits, want)
		}
	}
}
