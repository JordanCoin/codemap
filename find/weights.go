package find

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

// Weights are the numbers the ranking runs on. The defaults were set on commits
// of nine public repositories and checked on commits of others (bench/find); a
// repository can set its own in .codemap/config.json under "find".
type Weights struct {
	// What one word of the question counts for by where it is found. A word in
	// a file's name says the most about what the file is for, then one in a
	// symbol or a directory, then the body.
	Name, Dir, Symbol, Body float64
	// Pair is for two neighbouring words of the question that are neighbours in
	// the file's path or in a symbol too.
	Pair float64
	// Saturation is how slowly more of the same word stops counting, and Length
	// how much a long file is held back, 0 to 1.
	Saturation, Length float64
	// Defines is added for a file that declares the very name asked for.
	Defines float64
	// Support scales tests, examples and generated code, which repeat the words
	// of the code they exercise.
	Support float64
}

// DefaultWeights is the ranking without any settings.
func DefaultWeights() Weights {
	return Weights{Name: 4, Dir: 1.5, Symbol: 2, Body: 1, Pair: 2, Saturation: 1.2, Length: 0.5, Defines: 12, Support: 0.5}
}

func (w *Weights) fields() map[string]*float64 {
	return map[string]*float64{
		"name": &w.Name, "dir": &w.Dir, "symbol": &w.Symbol, "body": &w.Body, "pair": &w.Pair,
		"saturation": &w.Saturation, "length": &w.Length, "defines": &w.Defines, "support": &w.Support,
	}
}

// WeightsFrom is the defaults with the named ones replaced.
func WeightsFrom(set map[string]float64) (Weights, error) {
	w := DefaultWeights()
	fields := w.fields()
	for _, name := range slices.Sorted(maps.Keys(set)) {
		value := set[name]
		field, ok := fields[name]
		if !ok {
			return w, fmt.Errorf("unknown find weight %q; known: %s", name, strings.Join(slices.Sorted(maps.Keys(fields)), ", "))
		}
		if value < 0 || math.IsInf(value, 0) || math.IsNaN(value) || name == "length" && value > 1 || name == "saturation" && value == 0 {
			return w, fmt.Errorf("find weight %q cannot be %v", name, value)
		}
		*field = value
	}
	return w, nil
}
