package boundaries

import "fmt"

const (
	// maxSuggestedRules keeps a draft short enough to read before accepting.
	maxSuggestedRules = 10
	// minSuggestedImports is how often a direction must be used before its
	// absence the other way round reads as a direction at all.
	minSuggestedImports = 3
)

// Suggest drafts a config from the observed one-way directions: where A imports
// B and nothing in B imports A, it forbids B -> A. Every rule holds today for
// the edges the graph has; whether it should is for a person to decide.
func Suggest(observed Observed) Config {
	cfg := Config{Layers: []Layer{}, Forbid: []Rule{}, IgnoreTests: true}
	used := map[string]bool{}
	for _, c := range observed.Crossings {
		if c.Reverse > 0 || c.Imports < minSuggestedImports || len(cfg.Forbid) == maxSuggestedRules {
			continue
		}
		cfg.Forbid = append(cfg.Forbid, Rule{
			From: c.To, To: c.From,
			Reason: fmt.Sprintf("draft: %d imports go %s -> %s and none come back", c.Imports, c.From, c.To),
		})
		used[c.From], used[c.To] = true, true
	}
	for _, layer := range observed.Layers {
		if used[layer.Name] {
			cfg.Layers = append(cfg.Layers, Layer{Name: layer.Name, Paths: layer.Patterns})
		}
	}
	return cfg
}
