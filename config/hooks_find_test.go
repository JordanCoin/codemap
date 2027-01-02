package config

import "testing"

func TestHookOffAndFindWeightsAreAPolicy(t *testing.T) {
	c := ProjectConfig{Only: []string{"go"}, Hooks: HooksConfig{Off: []string{"subagent-start"}}}
	if !c.HookOff("subagent-start") || c.HookOff("session-start") {
		t.Fatal("only the named hook is off")
	}
	if c.LooksBoilerplate() || (ProjectConfig{Find: FindConfig{Weights: map[string]float64{"pair": 1}}}).IsZero() {
		t.Fatal("a config that sets hooks or weights is tuned")
	}
}
