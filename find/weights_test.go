package find

import (
	"strings"
	"testing"

	"codemap/scanner"
)

func TestWeightsFromReplacesOnlyWhatIsNamed(t *testing.T) {
	w, err := WeightsFrom(map[string]float64{"pair": 0, "length": 1})
	want := DefaultWeights()
	want.Pair, want.Length = 0, 1
	if err != nil || w != want {
		t.Fatalf("got %+v, %v", w, err)
	}
	for _, bad := range []map[string]float64{{"nmae": 1}, {"body": -1}, {"length": 2}, {"saturation": 0}} {
		if _, err := WeightsFrom(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if _, err := WeightsFrom(map[string]float64{"nmae": 1}); !strings.Contains(err.Error(), "name") {
		t.Errorf("the error should list the known names: %v", err)
	}
}

func TestNeighbouringWordsRankFirst(t *testing.T) {
	docs := named(
		scanner.FileAnalysis{Path: "a/point_to_follow.cs", Types: []string{"PointToFollow"}},
		scanner.FileAnalysis{Path: "b/FollowPointLine.cs", Types: []string{"FollowPointLine"}},
	)
	if hits := RankDocs(docs, "follow point animation", DefaultWeights()); hits[0].Path != "b/FollowPointLine.cs" {
		t.Fatalf("got %+v", hits)
	}
}
