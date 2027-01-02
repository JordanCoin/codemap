package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"codemap/internal/projectpath"
	"codemap/internal/runtimefile"
	"codemap/limits"
)

// ProjectConfig holds per-project defaults from .codemap/config.json.
// All fields are optional; zero values mean "no preference".
type ProjectConfig struct {
	Only     []string       `json:"only,omitempty"`
	Exclude  []string       `json:"exclude,omitempty"`
	Depth    int            `json:"depth,omitempty"`
	MaxFiles int            `json:"max_files,omitempty"` // scan bound; 0 = default, negative = unbounded
	Mode     string         `json:"mode,omitempty"`
	Budgets  HookBudgets    `json:"budgets,omitempty"`
	Routing  RoutingConfig  `json:"routing,omitempty"`
	Drift    DriftConfig    `json:"drift,omitempty"`
	Guidance GuidanceConfig `json:"guidance,omitempty"`
	Find     FindConfig     `json:"find,omitempty"`
	Hooks    HooksConfig    `json:"hooks,omitempty"`
}

// HooksConfig switches hooks off by name, such as "subagent-start", without
// editing the agent's own settings.
type HooksConfig struct {
	Off []string `json:"off,omitempty"`
}

// HookOff reports whether the config switches the named hook off.
func (c ProjectConfig) HookOff(name string) bool {
	return slices.Contains(c.Hooks.Off, name)
}

// FindConfig tunes the ranking of codemap find. Weights replaces single
// numbers of find.Weights by name; the rest keep their defaults.
type FindConfig struct {
	Weights map[string]float64 `json:"weights,omitempty"`
}

// GuidanceConfig controls optional suggestions without changing project config.
type GuidanceConfig struct {
	MissingExtensionHints *bool    `json:"missing_extension_hints,omitempty"`
	IgnoredExtensions     []string `json:"ignored_extensions,omitempty"`
}

// MissingExtensionHintsEnabled defaults missing-extension guidance to on.
func (c ProjectConfig) MissingExtensionHintsEnabled() bool {
	return c.Guidance.MissingExtensionHints == nil || *c.Guidance.MissingExtensionHints
}

// IgnoresGuidanceForExtension reports whether guidance is disabled for ext.
func (c ProjectConfig) IgnoresGuidanceForExtension(ext string) bool {
	ext = strings.TrimPrefix(strings.TrimSpace(ext), ".")
	for _, ignored := range c.Guidance.IgnoredExtensions {
		ignored = strings.TrimPrefix(strings.TrimSpace(ignored), ".")
		if strings.EqualFold(ext, ignored) {
			return true
		}
	}
	return false
}

// HookBudgets configures per-hook output constraints.
// Values are clamped by safe defaults to avoid context blowups.
type HookBudgets struct {
	SessionStartBytes int `json:"session_start_bytes,omitempty"`
	DiffBytes         int `json:"diff_bytes,omitempty"`
	MaxHubs           int `json:"max_hubs,omitempty"`
}

// RoutingConfig controls prompt-submit retrieval hints.
type RoutingConfig struct {
	Retrieval  RetrievalConfig `json:"retrieval,omitempty"`
	Subsystems []Subsystem     `json:"subsystems,omitempty"`
}

// RetrievalConfig sets prompt-submit retrieval behavior.
type RetrievalConfig struct {
	Strategy string `json:"strategy,omitempty"`
	TopK     int    `json:"top_k,omitempty"`
}

// Subsystem is a lightweight task-routing entry used by prompt-submit hooks.
type Subsystem struct {
	ID           string   `json:"id,omitempty"`
	Paths        []string `json:"paths,omitempty"`
	Keywords     []string `json:"keywords,omitempty"`
	Docs         []string `json:"docs,omitempty"`
	Agents       []string `json:"agents,omitempty"`
	Instructions string   `json:"instructions,omitempty"` // markdown instructions injected when this subsystem matches
}

// DriftConfig stores optional doc drift policy metadata.
// The current hooks only read this for display/forward compatibility.
type DriftConfig struct {
	Enabled        bool     `json:"enabled,omitempty"`
	RecentCommits  int      `json:"recent_commits,omitempty"`
	RequireDocsFor []string `json:"require_docs_for,omitempty"`
}

const (
	defaultMode            = "auto"
	defaultRoutingStrategy = "keyword"
	defaultRoutingTopK     = 3
	defaultMaxHubs         = 10
	maxMaxHubs             = 100
)

type SetupState string

const (
	SetupStateReady       SetupState = "ready"
	SetupStateMissing     SetupState = "missing"
	SetupStateMalformed   SetupState = "malformed"
	SetupStateEmpty       SetupState = "empty"
	SetupStateBoilerplate SetupState = "boilerplate"
)

// SetupAssessment describes whether a repo's config needs setup attention.
type SetupAssessment struct {
	State   SetupState `json:"state"`
	Reasons []string   `json:"reasons,omitempty"`
}

// NeedsAttention reports whether the config should be initialized or tuned.
func (a SetupAssessment) NeedsAttention() bool {
	return a.State != SetupStateReady
}

func clampBudget(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if max > 0 && v > max {
		return max
	}
	return v
}

func clampRange(v, def, min, max int) int {
	if v <= 0 {
		return def
	}
	if v < min {
		return min
	}
	if max > 0 && v > max {
		return max
	}
	return v
}

// IsZero reports whether the config has no active project policy.
func (c ProjectConfig) IsZero() bool {
	if len(c.Only) > 0 || len(c.Exclude) > 0 || c.Depth > 0 {
		return false
	}
	if strings.TrimSpace(c.Mode) != "" {
		return false
	}
	if c.Budgets.SessionStartBytes > 0 || c.Budgets.DiffBytes > 0 || c.Budgets.MaxHubs > 0 {
		return false
	}
	if strings.TrimSpace(c.Routing.Retrieval.Strategy) != "" || c.Routing.Retrieval.TopK > 0 || len(c.Routing.Subsystems) > 0 {
		return false
	}
	if c.Drift.Enabled || c.Drift.RecentCommits > 0 || len(c.Drift.RequireDocsFor) > 0 {
		return false
	}
	if len(c.Find.Weights) > 0 || len(c.Hooks.Off) > 0 {
		return false
	}
	if c.Guidance.MissingExtensionHints != nil || len(c.Guidance.IgnoredExtensions) > 0 {
		return false
	}
	return true
}

// LooksBoilerplate reports whether the config resembles a bare bootstrap.
// This intentionally treats extension-only configs as a first draft that
// should usually be tuned with project-specific excludes or policy.
func (c ProjectConfig) LooksBoilerplate() bool {
	if c.IsZero() {
		return false
	}
	if len(c.Exclude) > 0 {
		return false
	}
	if strings.TrimSpace(c.Mode) != "" {
		return false
	}
	if c.Budgets.SessionStartBytes > 0 || c.Budgets.DiffBytes > 0 || c.Budgets.MaxHubs > 0 {
		return false
	}
	if strings.TrimSpace(c.Routing.Retrieval.Strategy) != "" || c.Routing.Retrieval.TopK > 0 || len(c.Routing.Subsystems) > 0 {
		return false
	}
	if c.Drift.Enabled || c.Drift.RecentCommits > 0 || len(c.Drift.RequireDocsFor) > 0 {
		return false
	}
	if len(c.Find.Weights) > 0 || len(c.Hooks.Off) > 0 {
		return false
	}
	return len(c.Only) > 0
}

// ModeOrDefault returns a valid hook orchestration mode.
func (c ProjectConfig) ModeOrDefault() string {
	mode := strings.ToLower(strings.TrimSpace(c.Mode))
	switch mode {
	case "auto", "structured", "ad-hoc":
		return mode
	default:
		return defaultMode
	}
}

// SessionStartOutputBytes returns a bounded session-start structure budget.
func (c ProjectConfig) SessionStartOutputBytes() int {
	return clampBudget(c.Budgets.SessionStartBytes, limits.MaxStructureOutputBytes, limits.MaxContextOutputBytes)
}

// DiffOutputBytes returns a bounded diff output budget.
func (c ProjectConfig) DiffOutputBytes() int {
	return clampBudget(c.Budgets.DiffBytes, limits.MaxDiffOutputBytes, limits.MaxContextOutputBytes)
}

// HubDisplayLimit returns how many hubs session-start should print.
func (c ProjectConfig) HubDisplayLimit() int {
	return clampRange(c.Budgets.MaxHubs, defaultMaxHubs, 1, maxMaxHubs)
}

// RoutingStrategyOrDefault returns a supported routing strategy.
func (c ProjectConfig) RoutingStrategyOrDefault() string {
	strategy := strings.ToLower(strings.TrimSpace(c.Routing.Retrieval.Strategy))
	if strategy == defaultRoutingStrategy {
		return strategy
	}
	return defaultRoutingStrategy
}

// RoutingTopKOrDefault returns a bounded top-k value for prompt-submit routing.
func (c ProjectConfig) RoutingTopKOrDefault() int {
	return clampRange(c.Routing.Retrieval.TopK, defaultRoutingTopK, 1, 20)
}

// MergeExcludes unions the project config's exclude patterns with the
// patterns passed on the command line: `--exclude` adds to the config's list
// rather than replacing it (issue #150), so a config exclude keeps applying
// when a caller narrows a single run further. Config patterns come first,
// then CLI patterns; blank entries and duplicates are dropped and nil is
// returned when nothing remains.
func MergeExcludes(configured, cli []string) []string {
	seen := make(map[string]struct{}, len(configured)+len(cli))
	var merged []string
	for _, list := range [][]string{configured, cli} {
		for _, pattern := range list {
			pattern = strings.TrimSpace(pattern)
			if pattern == "" {
				continue
			}
			if _, dup := seen[pattern]; dup {
				continue
			}
			seen[pattern] = struct{}{}
			merged = append(merged, pattern)
		}
	}
	return merged
}

// ConfigPath returns the path to .codemap/config.json for the given root.
func ConfigPath(root string) string {
	return filepath.Join(projectpath.CodemapDir(root), "config.json")
}

// AutoConfigFile is the auto-detected config kept in the state dir for a
// repo without .codemap/config.json.
const AutoConfigFile = "auto-config.json"

// AutoConfigPath returns the state-dir path of root's auto-detected config,
// or "" when there is no usable state dir.
func AutoConfigPath(root string) string {
	dir := projectpath.ProjectRuntimeDir(root)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, AutoConfigFile)
}

// Load reads .codemap/config.json from root, else the auto-detected config.
// Returns zero-value ProjectConfig if both are missing.
// Logs a warning to stderr and returns zero-value if JSON is malformed.
func Load(root string) ProjectConfig {
	return LoadFirst(ConfigPath(root), func() string { return AutoConfigPath(root) })
}

// LoadFirst loads path, or the fallback path when path does not exist: the
// in-repo config always wins over the auto-detected one.
func LoadFirst(path string, fallback func() string) ProjectConfig {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if auto := fallback(); auto != "" {
			return LoadAuto(auto)
		}
	}
	return LoadFile(path)
}

// LoadAuto reads an auto-detected config from the state dir. It refuses a
// symlink, and a missing or unreadable copy is zero (defaults).
func LoadAuto(path string) ProjectConfig {
	var cfg ProjectConfig
	if data, err := runtimefile.Read(path); err != nil || json.Unmarshal(data, &cfg) != nil {
		return ProjectConfig{}
	}
	return cfg
}

// LoadFile reads a previously resolved config path.
func LoadFile(path string) ProjectConfig {
	data, err := os.ReadFile(path)
	if err != nil {
		return ProjectConfig{}
	}

	var cfg ProjectConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: malformed .codemap/config.json: %v\n", err)
		return ProjectConfig{}
	}
	return cfg
}

// AssessSetup inspects .codemap/config.json and reports whether it should be
// initialized or tuned before deeper Codemap analysis.
func AssessSetup(root string) SetupAssessment {
	data, err := os.ReadFile(ConfigPath(root))
	if err != nil {
		if os.IsNotExist(err) {
			return SetupAssessment{
				State:   SetupStateMissing,
				Reasons: []string{"No .codemap/config.json is present yet."},
			}
		}
		return SetupAssessment{
			State:   SetupStateMalformed,
			Reasons: []string{fmt.Sprintf("Codemap could not read the config file: %v", err)},
		}
	}

	if strings.TrimSpace(string(data)) == "" {
		return SetupAssessment{
			State:   SetupStateEmpty,
			Reasons: []string{"The config file is blank and does not shape Codemap output yet."},
		}
	}

	var cfg ProjectConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return SetupAssessment{
			State:   SetupStateMalformed,
			Reasons: []string{"The existing .codemap/config.json is malformed JSON."},
		}
	}

	if cfg.IsZero() {
		return SetupAssessment{
			State:   SetupStateEmpty,
			Reasons: []string{"The config exists but does not shape Codemap output yet."},
		}
	}

	if cfg.LooksBoilerplate() {
		return SetupAssessment{
			State:   SetupStateBoilerplate,
			Reasons: []string{"The config only contains generic bootstrap filters and should be tuned for this repo."},
		}
	}

	return SetupAssessment{State: SetupStateReady}
}
