package scanner

import (
	"fmt"
	"reflect"
	"testing"
)

// usageCounts is a map, and the sort was by count alone, so changed files with
// the same importer count came out in map order: the diff impact footer and
// blast-radius JSON reordered between identical runs, and an output budget
// then kept a different subset each time.
func TestAnalyzeImpactOrderIsDeterministicAcrossTies(t *testing.T) {
	var changed []FileInfo
	graph := &FileGraph{Importers: map[string][]string{}}
	for i := 0; i < 12; i++ {
		name := fmt.Sprintf("src/c%02d.ts", i)
		changed = append(changed, FileInfo{Path: name})
		// every changed file is imported by exactly two others: all tied
		for j := 0; j < 2; j++ {
			graph.Importers[name] = append(graph.Importers[name], fmt.Sprintf("src/user%02d_%d.ts", i, j))
		}
	}
	// one file with more importers must lead
	graph.Importers["src/c07.ts"] = append(graph.Importers["src/c07.ts"], "src/extra.ts")

	first := AnalyzeImpactFromGraph(changed, nil, graph)
	if len(first) != 12 || first[0].File != "src/c07.ts" || first[0].UsedBy != 3 {
		t.Fatalf("impacts = %+v, want src/c07.ts (3) first", first)
	}
	for i := 2; i < len(first); i++ {
		if first[i-1].UsedBy == first[i].UsedBy && first[i-1].File > first[i].File {
			t.Fatalf("tie not broken by path: %s before %s", first[i-1].File, first[i].File)
		}
	}
	for run := 1; run < 8; run++ {
		if got := AnalyzeImpactFromGraph(changed, nil, graph); !reflect.DeepEqual(got, first) {
			t.Fatalf("run %d = %+v, want %+v", run, got, first)
		}
	}
}
