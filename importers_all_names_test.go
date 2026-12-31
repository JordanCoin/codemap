package main

import (
	"fmt"
	"strings"
	"testing"

	"codemap/scanner"
)

// --importers named 5 dependents and "... and N more", and the file a change
// had missed was among the N.
func TestImportersNamesEveryDependent(t *testing.T) {
	var importers []string
	for i := range 40 {
		importers = append(importers, fmt.Sprintf("pkg/f%02d.go", i))
	}
	for name, report := range map[string]scanner.ImportersReport{
		"hub file":   {File: "hub.go", Importers: importers},
		"go package": {File: "hub.go", Importers: importers, Package: "x/hub", PackageSiblings: 2},
	} {
		var all, cut strings.Builder
		renderImportersReportWithin(&all, report, 0)
		if got := strings.Count(all.String(), "   • "); got != 40 || strings.Contains(all.String(), "more") {
			t.Errorf("%s: %d of 40 names\n%s", name, got, all.String())
		}
		renderImportersReportWithin(&cut, report, 100)
		shown := strings.Count(cut.String(), "   • ")
		want := fmt.Sprintf("   ... and %d more (all: codemap --json --importers hub.go)\n", 40-shown)
		if shown == 0 || shown == 40 || !strings.Contains(cut.String(), want) {
			t.Errorf("%s: capped output shows %d names\n%s", name, shown, cut.String())
		}
	}
}
