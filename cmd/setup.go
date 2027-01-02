package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"codemap/config"
	"codemap/internal/buildinfo"
	"codemap/internal/gitexclude"
	"codemap/internal/projectpath"
	"codemap/skills"
	"github.com/pelletier/go-toml/v2"
)

// decodeJSONObject parses data as a JSON object while preserving number
// precision: integers beyond 2^53 survive the round-trip as json.Number
// instead of being mangled through float64.
func decodeJSONObject(data []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// writeFileAtomic writes data to path via a temp file + rename so a crash or
// concurrent reader can never observe a truncated file. These files (Claude's
// ~/.claude.json in particular) may be open in a running agent session.
//
// perm is for a new file. An existing one keeps its own permissions, because
// agents store tokens there and keep it private, and a symlink to a dotfiles
// folder stays a symlink.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	if info, err := os.Stat(path); err == nil {
		perm = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

type claudeHookSpec struct {
	Event   string
	Matcher string
	Command string
}

type claudeHookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

type claudeHookEntry struct {
	Matcher string              `json:"matcher,omitempty"`
	Hooks   []claudeHookCommand `json:"hooks"`
}

type ensureHooksResult struct {
	SettingsPath   string
	CreatedFile    bool
	WroteFile      bool
	AddedHooks     int
	RemovedHooks   int
	ExistingHooks  int
	TotalCodemap   int
	TargetIsGlobal bool
}

type setupAgent string

const (
	setupAgentBoth   setupAgent = "both"
	setupAgentClaude setupAgent = "claude"
	setupAgentCodex  setupAgent = "codex"
)

var recommendedClaudeHooks = generatedClaudeHooks(defaultIntegrationExecutable())

var recommendedCodexHooks = generatedCodexHooks(defaultIntegrationExecutable())

func defaultIntegrationExecutable() string {
	path, _ := resolveIntegrationExecutable()
	return path
}

func generatedClaudeHooks(executable string) []claudeHookSpec {
	command := managedHookCommand(executable)
	return []claudeHookSpec{
		{Event: "SessionStart", Command: command + " hook session-start --integration=claude-setup"},
		{Event: "PreToolUse", Matcher: "Edit|Write", Command: command + " hook pre-edit --integration=claude-setup"},
		{Event: "PostToolUse", Matcher: "Edit|Write", Command: command + " hook post-edit --integration=claude-setup"},
		{Event: "UserPromptSubmit", Command: command + " hook prompt-submit --integration=claude-setup"},
		{Event: "PreCompact", Command: command + " hook pre-compact --integration=claude-setup"},
		{Event: "SessionEnd", Command: command + " hook session-stop --integration=claude-setup"},
		{Event: "SubagentStart", Command: command + " hook subagent-start --integration=claude-setup"},
	}
}

func generatedCodexHooks(executable string) []claudeHookSpec {
	command := managedHookCommand(executable)
	return []claudeHookSpec{
		{Event: "SessionStart", Command: command + " hook session-start --agent=codex --integration=codex-setup"},
		{Event: "PreToolUse", Matcher: "apply_patch|Edit|Write", Command: command + " hook pre-edit --agent=codex --integration=codex-setup"},
		{Event: "PostToolUse", Matcher: "apply_patch|Edit|Write", Command: command + " hook post-edit --agent=codex --integration=codex-setup"},
		{Event: "UserPromptSubmit", Command: command + " hook prompt-submit --agent=codex --integration=codex-setup"},
		{Event: "PreCompact", Command: command + " hook pre-compact --agent=codex --integration=codex-setup"},
		// SessionEnd, not Stop: Codex fires Stop after every turn, and the
		// session-stop handler releases the lease and stops the daemon (#225).
		{Event: "SessionEnd", Command: command + " hook session-stop --agent=codex --integration=codex-setup"},
		{Event: "SubagentStart", Command: command + " hook subagent-start --agent=codex --integration=codex-setup"},
	}
}

// detectInstalledAgents reports which coding agents appear installed on this
// machine, so plain `codemap setup` only configures agents the user has
// instead of unconditionally writing config for both.
func detectInstalledAgents() (claude, codex bool) {
	if home, err := os.UserHomeDir(); err == nil {
		for _, probe := range []string{".claude", ".claude.json"} {
			if _, statErr := os.Stat(filepath.Join(home, probe)); statErr == nil {
				claude = true
				break
			}
		}
		if _, statErr := os.Stat(filepath.Join(home, ".codex")); statErr == nil {
			codex = true
		}
	}
	if !claude {
		if _, err := exec.LookPath("claude"); err == nil {
			claude = true
		}
	}
	if !codex {
		if _, err := exec.LookPath("codex"); err == nil {
			codex = true
		}
	}
	return claude, codex
}

func managedHookCommand(executable string) string {
	command := quoteHookExecutable(executable, runtime.GOOS)
	if setupRoot := projectpath.ConfiguredSetupRoot(); setupRoot != "" {
		command += " --setup-root " + quoteHookExecutable(setupRoot, runtime.GOOS)
	}
	return command
}

// RunSetup configures codemap for the recommended hooks-first workflow.
//
// By default it creates:
//   - <project>/.codemap/config.json (if missing)
//   - <project>/.claude/settings.local.json codemap hook entries
//   - <project>/.claude/skills/<name>/SKILL.md for each builtin skill
//
// Use --global to target ~/.claude/settings.json for hooks.
func RunSetup(args []string, defaultRoot string) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	useGlobalHooks := fs.Bool("global", false, "Install hooks into global agent settings instead of project-local settings")
	agent := fs.String("agent", "", "Install hooks for claude, codex, or both (default: detected agents)")
	skipConfig := fs.Bool("no-config", false, "Skip creating .codemap/config.json")
	skipHooks := fs.Bool("no-hooks", false, "Skip writing agent hook settings")
	skipMCP := fs.Bool("no-mcp", false, "Skip writing agent MCP settings")
	skipSkills := fs.Bool("no-skills", false, "Skip installing codemap skills for Claude")
	projectCodex := fs.Bool("project", false, "Write Codex hooks and MCP to this project's .codex/ instead of ~/.codex")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println("Usage: codemap setup [--global] [--project] [--agent claude|codex|both] [--no-config] [--no-hooks] [--no-mcp] [--no-skills] [path]")
			return 0
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		fmt.Fprintln(os.Stderr, "Usage: codemap setup [--global] [--project] [--agent claude|codex|both] [--no-config] [--no-hooks] [--no-mcp] [--no-skills] [path]")
		return 2
	}
	if *useGlobalHooks && *projectCodex {
		fmt.Fprintln(os.Stderr, "Error: --global and --project are mutually exclusive")
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(os.Stderr, "Usage: codemap setup [--global] [--project] [--agent claude|codex|both] [--no-config] [--no-hooks] [--no-mcp] [--no-skills] [path]")
		return 2
	}
	selectedAgent := setupAgentBoth
	agentNote := ""
	if value := strings.ToLower(strings.TrimSpace(*agent)); value != "" {
		selectedAgent = setupAgent(value)
		if selectedAgent != setupAgentClaude && selectedAgent != setupAgentCodex && selectedAgent != setupAgentBoth {
			fmt.Fprintln(os.Stderr, "Error: --agent must be claude, codex, or both")
			return 2
		}
	} else {
		claudeDetected, codexDetected := detectInstalledAgents()
		switch {
		case claudeDetected && codexDetected:
			agentNote = "Agents: claude + codex (both detected; use --agent to narrow)"
		case claudeDetected:
			selectedAgent = setupAgentClaude
			agentNote = "Agents: claude (detected; use --agent codex or --agent both to add Codex)"
		case codexDetected:
			selectedAgent = setupAgentCodex
			agentNote = "Agents: codex (detected; use --agent claude or --agent both to add Claude)"
		default:
			agentNote = "Agents: none detected; configuring both (use --agent to narrow)"
		}
	}

	root := defaultRoot
	if fs.NArg() == 1 {
		root = fs.Arg(0)
	}
	absRoot, foundRepoRoot, err := ResolveNearestGitRoot(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving path: %v\n", err)
		return 1
	}
	absRoot, err = ValidateProjectPath(absRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving path: %v\n", err)
		return 1
	}
	// Canonicalize so setup output, config paths, and hooks agree (e.g. macOS
	// /tmp -> /private/tmp, /var -> /private/var).
	if canonical, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = canonical
	}
	executable, err := resolveIntegrationExecutable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving codemap executable: %v\n", err)
		return 1
	}

	if !*skipConfig {
		if !foundRepoRoot {
			fmt.Fprintf(os.Stderr, "Warning: %s is not a git repository root; continuing setup anyway.\n", absRoot)
		}
	}

	fmt.Printf("Project: %s\n", absRoot)
	if agentNote != "" {
		fmt.Println(agentNote)
	}
	fmt.Println()

	if *skipConfig {
		fmt.Println("Config: skipped (--no-config)")
	} else {
		cfgResult, err := initProjectConfig(absRoot)
		switch {
		case errors.Is(err, errConfigExists):
			fmt.Printf("Config: already exists (%s)\n", config.ConfigPath(absRoot))
		case err != nil:
			fmt.Fprintf(os.Stderr, "Config: failed (%v)\n", err)
			return 1
		default:
			if len(cfgResult.TopExts) == 0 {
				fmt.Printf("Config: created %s (no code extensions detected)\n", cfgResult.Path)
			} else {
				fmt.Printf("Config: created %s (only=%s)\n", cfgResult.Path, strings.Join(cfgResult.TopExts, ","))
			}
		}
	}

	// Setup is what marks a project as set up (#184), with or without a config.
	if err := os.MkdirAll(projectpath.CodemapDir(absRoot), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not create %s: %v\n", projectpath.CodemapDir(absRoot), err)
	}
	reportEnsureIgnored(os.Stdout, absRoot)

	if *skipHooks {
		fmt.Println("Hooks: skipped (--no-hooks)")
	}
	if *skipMCP {
		fmt.Println("MCP: skipped (--no-mcp)")
	}
	if *skipSkills {
		fmt.Println("Skills: skipped (--no-skills)")
	}
	// Codex ignores project .codex/ until the project is trusted, so it
	// defaults to user scope; Claude reads project config right away.
	codexGlobal := !*projectCodex
	// A user-scope server serves every project, so it must not pin this one.
	mcpRootFor := func(global bool) string {
		if global {
			return ""
		}
		return absRoot
	}
	failed := false
	if selectedAgent == setupAgentBoth || selectedAgent == setupAgentClaude {
		if !*skipHooks && configureHooks("Claude", claudeSettingsPath, func(path string, global bool) (ensureHooksResult, error) {
			return ensureClaudeHooksWithExecutable(path, global, executable)
		}, absRoot, *useGlobalHooks) != nil {
			failed = true
		}
		if !*skipMCP {
			if configureMCP("Claude", claudeMCPPath, func(path string) (bool, error) {
				return ensureClaudeMCPWithExecutable(path, executable, mcpRootFor(*useGlobalHooks))
			}, absRoot, *useGlobalHooks) != nil {
				failed = true
			} else if !*useGlobalHooks {
				fmt.Println("  Note: .mcp.json references this machine's codemap path; if the file is committed, teammates should run `codemap setup` after pulling.")
			}
		}
		if !*skipSkills && configureClaudeSkills(absRoot, *useGlobalHooks) != nil {
			failed = true
		}
	}
	if selectedAgent == setupAgentBoth || selectedAgent == setupAgentCodex {
		if !*skipHooks && configureHooks("Codex", codexHooksPath, func(path string, global bool) (ensureHooksResult, error) {
			return ensureCodexHooksWithExecutable(path, global, executable)
		}, absRoot, codexGlobal) != nil {
			failed = true
		}
		if !*skipMCP && configureMCP("Codex", codexConfigPath, func(path string) (bool, error) {
			return ensureCodexMCPWithExecutable(path, executable, mcpRootFor(codexGlobal))
		}, absRoot, codexGlobal) != nil {
			failed = true
		}
		if codexDir, err := codexHomeDir(); err == nil && codexGlobal && !failed && (!*skipHooks || !*skipMCP) {
			if !*useGlobalHooks {
				fmt.Printf("  Codex: configured for your user in %s (Codex skips a project's .codex/ until the project is trusted); use --project for this project only.\n", codexDir)
			}
			if moved, err := removeProjectCodexEntries(absRoot, executable, !*skipHooks, !*skipMCP); err != nil {
				fmt.Fprintf(os.Stderr, "Codex: could not remove codemap entries from %s (%v)\n", filepath.Join(absRoot, ".codex"), err)
				failed = true
			} else if moved > 0 {
				fmt.Printf("  Codex: moved codemap's entries from %s to %s so hooks do not run twice.\n", filepath.Join(absRoot, ".codex"), codexDir)
			}
		}
	}
	if failed {
		fmt.Fprintln(os.Stderr, "Setup incomplete: one or more agent integrations failed.")
		return 1
	}

	fmt.Println()
	fmt.Println("Next:")
	codexHooksRelevant := !*skipHooks && (selectedAgent == setupAgentBoth || selectedAgent == setupAgentCodex)
	if codexHooksRelevant && validateCodexHookTrust(absRoot) != nil {
		printCodexHookReviewInstructions(absRoot)
		fmt.Println("  4. Verify hook output appears at session start.")
		fmt.Println("  5. Tune .codemap/config.json if you want narrower context.")
	} else if codexHooksRelevant {
		fmt.Println("  1. Start a new Codex task/session.")
		fmt.Println("  2. Verify hook output appears at session start.")
		fmt.Println("  3. Tune .codemap/config.json if you want narrower context.")
	} else {
		fmt.Println("  1. Restart the configured coding agent (or open a new session).")
		fmt.Println("  2. Verify hook output appears at session start.")
		fmt.Println("  3. Tune .codemap/config.json if you want narrower context.")
	}
	return 0
}

// removeProjectCodexEntries drops only codemap-owned hooks and the codemap MCP
// table from <root>/.codex, once the user scope carries them, and reports how
// many files it changed.
func removeProjectCodexEntries(root, executable string, hooks, mcp bool) (int, error) {
	changed := 0
	hooksPath := filepath.Join(root, ".codex", "hooks.json")
	if owned, err := hasOwnedCodexHooks(hooksPath, executable); hooks && err == nil && owned {
		data, err := os.ReadFile(hooksPath)
		if err != nil {
			return changed, err
		}
		payload, err := decodeJSONObject(data)
		if err != nil {
			return changed, err
		}
		hooksByEvent, _ := payload["hooks"].(map[string]any)
		specs := generatedCodexHooks(executable)
		aliases := codexHookCommandAliases(specs)
		for event := range hooksByEvent {
			entries, _ := rawHookEntries(hooksByEvent, event)
			kept := make([]any, 0, len(entries))
			for _, rawEntry := range entries {
				entry, ok := rawEntry.(map[string]any)
				rawHooks, _ := entry["hooks"].([]any)
				if !ok || rawHooks == nil {
					kept = append(kept, rawEntry)
					continue
				}
				keptHooks := make([]any, 0, len(rawHooks))
				for _, rawHook := range rawHooks {
					hook, _ := rawHook.(map[string]any)
					command, _ := hook["command"].(string)
					if codexOwnedHookSpecIndex(strings.TrimSpace(command), aliases, specs) < 0 {
						keptHooks = append(keptHooks, rawHook)
					}
				}
				if len(keptHooks) > 0 {
					entry["hooks"] = keptHooks
					kept = append(kept, entry)
				}
			}
			if len(kept) == 0 {
				delete(hooksByEvent, event)
			} else {
				hooksByEvent[event] = kept
			}
		}
		out, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return changed, err
		}
		if err := writeFileAtomic(hooksPath, append(out, '\n'), 0o644); err != nil {
			return changed, err
		}
		changed++
	}
	configPath := filepath.Join(root, ".codex", "config.toml")
	if owned, err := hasOwnedCodexMCP(configPath); mcp && err == nil && owned {
		data, err := os.ReadFile(configPath)
		if err != nil {
			return changed, err
		}
		updated, err := removeCodexMCPTable(data)
		if err != nil {
			return changed, err
		}
		if err := writeValidatedTOML(configPath, updated); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

// removeCodexMCPTable deletes the [mcp_servers.codemap] table and any of its
// subtables, leaving every other line as it was.
func removeCodexMCPTable(data []byte) ([]byte, error) {
	lines := strings.SplitAfter(string(data), "\n")
	kept := make([]string, 0, len(lines))
	inTable, found := false, false
	for _, line := range lines {
		header := strings.TrimSpace(tomlValueWithoutComment(strings.TrimSpace(line)))
		if strings.HasPrefix(header, "[") {
			name := strings.Trim(header, "[]")
			name = strings.NewReplacer(`"codemap"`, "codemap", `'codemap'`, "codemap").Replace(name)
			inTable = name == "mcp_servers.codemap" || strings.HasPrefix(name, "mcp_servers.codemap.")
			found = found || inTable
		}
		if !inTable {
			kept = append(kept, line)
		}
	}
	if !found {
		return nil, errors.New("recognized codemap table could not be located")
	}
	return []byte(strings.Join(kept, "")), nil
}

func printCodexHookReviewInstructions(root string) {
	fmt.Printf("  1. Open the project in Codex CLI (`codex -C %s`) or Desktop.\n", quoteHookExecutable(root, runtime.GOOS))
	fmt.Println("  2. Trust Codemap hooks from `/hooks` in CLI or Settings > Hooks in Desktop.")
	fmt.Println("  3. Start a new Codex task/session.")
}

func configureHooks(label string, pathFor func(string, bool) (string, error), ensure func(string, bool) (ensureHooksResult, error), root string, global bool) error {
	path, err := pathFor(root, global)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s hooks: failed to resolve settings path (%v)\n", label, err)
		return err
	}
	result, err := ensure(path, global)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s hooks: failed (%v)\n", label, err)
		return err
	}
	if result.AddedHooks == 0 && result.RemovedHooks == 0 {
		fmt.Printf("%s hooks: already configured (%s)\n", label, result.SettingsPath)
	} else if result.CreatedFile {
		fmt.Printf("%s hooks: created %s (+%d codemap hooks)\n", label, result.SettingsPath, result.AddedHooks)
	} else if result.RemovedHooks > 0 {
		fmt.Printf("%s hooks: reconciled %s (+%d, -%d stale codemap hooks)\n", label, result.SettingsPath, result.AddedHooks, result.RemovedHooks)
	} else {
		fmt.Printf("%s hooks: updated %s (+%d codemap hooks)\n", label, result.SettingsPath, result.AddedHooks)
	}
	return nil
}

func configureMCP(label string, pathFor func(string, bool) (string, error), ensure func(string) (bool, error), root string, global bool) error {
	path, err := pathFor(root, global)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s MCP: failed to resolve configuration path (%v)\n", label, err)
		return err
	}
	added, err := ensure(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s MCP: failed (%v)\n", label, err)
		return err
	}
	if added {
		fmt.Printf("%s MCP: configured (%s)\n", label, path)
	} else {
		fmt.Printf("%s MCP: already configured (%s)\n", label, path)
	}
	return nil
}

func configureClaudeSkills(root string, global bool) error {
	base, rel := root, filepath.Join(".claude", "skills")
	if global {
		// ~/.claude is the user's own and may be a dotfiles symlink; only a
		// cloned repo's paths need the strict no-symlink walk.
		home, err := os.UserHomeDir()
		if err == nil {
			err = os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
		}
		if err == nil {
			base, err = filepath.EvalSymlinks(filepath.Join(home, ".claude"))
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Claude skills: failed to resolve ~/.claude (%v)\n", err)
			return err
		}
		rel = "skills"
	}
	dir := filepath.Join(base, rel)
	result, err := skills.InstallHostSkills(base, rel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Claude skills: failed (%v)\n", err)
		return err
	}
	if len(result.Written) == 0 {
		fmt.Printf("Claude skills: already current (%s, %d skills)\n", dir, len(result.Unchanged))
	} else {
		fmt.Printf("Claude skills: wrote %d to %s (%s)\n", len(result.Written), dir, strings.Join(result.Written, ", "))
	}
	if len(result.Skipped) > 0 {
		fmt.Printf("  Skipped %d edited, foreign, or symlinked skill(s), left as is: %s\n", len(result.Skipped), strings.Join(result.Skipped, ", "))
	}
	if !global {
		if err := excludeWrittenSkillDirs(root, result.Written); err != nil {
			fmt.Printf("  Warning: could not add skill dirs to .git/info/exclude (%v)\n", err)
		}
	}
	return nil
}

// excludeWrittenSkillDirs keeps the skill dirs setup just wrote out of
// `git status` via the clone-local exclude, one rule per dir, never .claude/.
func excludeWrittenSkillDirs(root string, names []string) error {
	if len(names) == 0 || !gitexclude.IsWorkTree(root) {
		return nil
	}
	target, err := gitexclude.InfoExcludePath(root)
	if err != nil {
		return err
	}
	for _, name := range names {
		entry := "/.claude/skills/" + name + "/"
		if data, _ := os.ReadFile(target); gitexclude.HasLine(data, entry) {
			continue
		}
		if err := gitexclude.AppendEntry(target, entry); err != nil {
			return err
		}
	}
	return nil
}

func claudeSettingsPath(projectRoot string, global bool) (string, error) {
	if !global {
		return filepath.Join(projectRoot, ".claude", "settings.local.json"), nil
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(homeDir, ".claude", "settings.json"), nil
}

func claudeMCPPath(projectRoot string, global bool) (string, error) {
	if !global {
		return filepath.Join(projectRoot, ".mcp.json"), nil
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(homeDir, ".claude.json"), nil
}

// codexHomeDir is Codex's user config dir: $CODEX_HOME, else ~/.codex.
func codexHomeDir() (string, error) {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return dir, nil
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(homeDir, ".codex"), nil
}

func codexHooksPath(projectRoot string, global bool) (string, error) {
	if !global {
		return filepath.Join(projectRoot, ".codex", "hooks.json"), nil
	}
	dir, err := codexHomeDir()
	return filepath.Join(dir, "hooks.json"), err
}

func codexConfigPath(projectRoot string, global bool) (string, error) {
	if !global {
		return filepath.Join(projectRoot, ".codex", "config.toml"), nil
	}
	dir, err := codexHomeDir()
	return filepath.Join(dir, "config.toml"), err
}

func ensureClaudeMCPWithExecutable(path, executable, projectRoot string) (bool, error) {
	payload := map[string]any{}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(strings.TrimSpace(string(data))) > 0 {
			payload, err = decodeJSONObject(data)
			if err != nil {
				return false, fmt.Errorf("parse %s: %w", path, err)
			}
			if payload == nil {
				return false, fmt.Errorf("parse %s: root must be an object", path)
			}
		}
	case os.IsNotExist(err):
	default:
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	var servers map[string]any
	if raw, exists := payload["mcpServers"]; exists {
		var ok bool
		servers, ok = raw.(map[string]any)
		if !ok {
			return false, fmt.Errorf("%s field 'mcpServers' must be an object", path)
		}
	} else {
		servers = map[string]any{}
		payload["mcpServers"] = servers
	}
	if server, exists := servers["codemap"]; exists {
		if !isOwnedCodemapMCPServer(server, "claude-setup") {
			return false, fmt.Errorf("%s already defines a conflicting codemap MCP server", path)
		}
		serverMap := server.(map[string]any)
		args := managedMCPArgs(projectRoot, buildinfo.Current(), "claude-setup")
		if serverMap["command"] == executable && stringSlicesEqual(mcpServerArgs(serverMap), args) {
			return false, nil
		}
		serverMap["command"] = executable
		serverMap["args"] = args
	} else {
		servers["codemap"] = map[string]any{"command": executable, "args": managedMCPArgs(projectRoot, buildinfo.Current(), "claude-setup")}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	out, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return false, err
	}
	return true, writeFileAtomic(path, append(out, '\n'), 0o644)
}

func ensureCodexMCPWithExecutable(path, executable, projectRoot string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	payload := map[string]any{}
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := toml.Unmarshal(data, &payload); err != nil {
			return false, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	if rawServers, exists := payload["mcp_servers"]; exists {
		servers, ok := rawServers.(map[string]any)
		if !ok {
			return false, fmt.Errorf("%s field 'mcp_servers' must be a table", path)
		}
		if server, exists := servers["codemap"]; exists {
			if !isOwnedCodemapMCPServer(server, "codex-setup") {
				return false, fmt.Errorf("%s already defines a conflicting codemap MCP server", path)
			}
			serverMap := server.(map[string]any)
			args := managedMCPArgs(projectRoot, buildinfo.Current(), "codex-setup")
			if serverMap["command"] == executable && stringSlicesEqual(mcpServerArgs(serverMap), args) {
				return false, nil
			}
			updated, err := replaceCodexMCPCommand(data, executable, args)
			if err != nil {
				return false, fmt.Errorf("update %s: %w", path, err)
			}
			return true, writeValidatedTOML(path, updated)
		}
	}
	const section = "[mcp_servers.codemap]"
	body := section + "\ncommand = " + tomlString(executable) + "\nargs = " + tomlStringArray(managedMCPArgs(projectRoot, buildinfo.Current(), "codex-setup")) + "\n"
	addition := "\n" + body
	if len(data) == 0 {
		addition = body
	} else if data[len(data)-1] == '\n' {
		addition = body
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, writeValidatedTOML(path, append(data, []byte(addition)...))
}

func writeValidatedTOML(path string, data []byte) error {
	var parsed map[string]any
	if err := toml.Unmarshal(data, &parsed); err != nil {
		return fmt.Errorf("refuse to write invalid TOML: %w", err)
	}
	return writeFileAtomic(path, data, 0o644)
}

func isOwnedCodemapMCPServer(raw any, integration string) bool {
	server, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	command, ok := server["command"].(string)
	if !ok {
		return false
	}
	args := mcpServerArgs(server)
	if command == "codemap" && stringSlicesEqual(args, []string{"mcp"}) {
		return true
	}
	if !isAbsoluteIntegrationPath(command) {
		return false
	}
	_, remaining, err := ParseGlobalRootOptions(args)
	return err == nil && len(remaining) == 5 && remaining[0] == "mcp" && remaining[1] == "--configured-version" && remaining[2] != "" && remaining[3] == "--integration" && remaining[4] == integration
}

func ensureClaudeHooks(settingsPath string, global bool) (ensureHooksResult, error) {
	executable, err := resolveIntegrationExecutable()
	if err != nil {
		return ensureHooksResult{}, err
	}
	return ensureClaudeHooksWithExecutable(settingsPath, global, executable)
}

// SessionStartNotice is printed at the top of the session-start hook output.
var SessionStartNotice string

// RepairSubagentHook adds the SubagentStart entry to the agent's hook files
// that codemap setup already manages, so an upgrade needs no re-run. Files
// without codemap's own session-start entry are never touched.
func RepairSubagentHook(root, agent string) {
	pathFor, marker, note := claudeSettingsPath, "hook session-start --integration=claude-setup", "active next session"
	if agent == "codex" {
		pathFor, marker, note = codexHooksPath, "hook session-start --agent=codex --integration=codex-setup", "trust it from /hooks in Codex, then start a new session"
	}
	executable, err := resolveIntegrationExecutable()
	if err != nil {
		return
	}
	for _, global := range []bool{false, true} {
		// A project .codex/hooks.json can come from a cloned repo, and Codex
		// asks the user to trust new hooks: never tell them to trust a file
		// codemap did not write. Only the user's own CODEX_HOME is repaired.
		if agent == "codex" && !global {
			continue
		}
		path, err := pathFor(root, global)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(data, []byte(marker)) || bytes.Contains(data, []byte("hook subagent-start")) {
			continue
		}
		var res ensureHooksResult
		if agent == "codex" {
			res, err = ensureCodexHooksWithExecutable(path, global, executable)
		} else {
			res, err = ensureClaudeHooksWithExecutable(path, global, executable)
		}
		if err == nil && res.WroteFile {
			SessionStartNotice += fmt.Sprintf("codemap: added SubagentStart hook to %s, %s\n", path, note)
		}
	}
}

func ensureClaudeHooksWithExecutable(settingsPath string, global bool, executable string) (ensureHooksResult, error) {
	return ensureHooks(settingsPath, global, generatedClaudeHooks(executable), nil)
}

func ensureCodexHooksWithExecutable(settingsPath string, global bool, executable string) (ensureHooksResult, error) {
	specs := generatedCodexHooks(executable)
	return ensureHooksWithReconciler(settingsPath, global, specs, codexHookCommandAliases(specs), reconcileCodexHooks)
}

func codexHookCommandAliases(specs []claudeHookSpec) map[string]string {
	aliases := map[string]string{
		"codemap hook session-start":                        specs[0].Command,
		"codemap hook pre-edit":                             specs[1].Command,
		"codemap hook post-edit":                            specs[2].Command,
		"codemap hook prompt-submit":                        specs[3].Command,
		"codemap hook pre-compact":                          specs[4].Command,
		"codemap hook session-stop":                         specs[5].Command,
		"CODEX=1 codemap hook session-start":                specs[0].Command,
		"CODEX=1 codemap hook pre-edit":                     specs[1].Command,
		"CODEX=1 codemap hook post-edit":                    specs[2].Command,
		"CODEX=1 codemap hook prompt-submit":                specs[3].Command,
		"CODEX=1 codemap hook pre-compact":                  specs[4].Command,
		"CODEX=1 codemap hook session-stop >/dev/null":      specs[5].Command,
		"CODEX=1 codemap hook session-stop > /dev/null":     specs[5].Command,
		"CODEX=1 codemap hook session-stop 2>/dev/null":     specs[5].Command,
		"CODEX=1 codemap hook session-stop 2> /dev/null":    specs[5].Command,
		"CODEX=1 codemap hook session-stop >/dev/null 2>&1": specs[5].Command,
	}
	return aliases
}

// reconcileCodexHooks removes Codex-owned legacy, misplaced, and duplicate
// commands while retaining one exact canonical hook for each event/matcher.
// Non-command and non-Codex hooks, including hooks sharing an entry, remain
// untouched.
func reconcileCodexHooks(hooksByEvent map[string]any, specs []claudeHookSpec) (bool, int, error) {
	aliases := codexHookCommandAliases(specs)
	canonicalSeen := make([]bool, len(specs))
	changed := false
	removed := 0

	for event := range hooksByEvent {
		entries, err := rawHookEntries(hooksByEvent, event)
		if err != nil {
			return false, 0, err
		}
		keptEntries := make([]any, 0, len(entries))
		for entryIndex, rawEntry := range entries {
			entry, ok := rawEntry.(map[string]any)
			if !ok {
				return false, 0, fmt.Errorf("event %q entry %d must be an object", event, entryIndex)
			}
			rawHooks, exists := entry["hooks"]
			if !exists || rawHooks == nil {
				keptEntries = append(keptEntries, rawEntry)
				continue
			}
			hooks, ok := rawHooks.([]any)
			if !ok {
				return false, 0, fmt.Errorf("event %q entry %d hooks must be an array", event, entryIndex)
			}
			keptHooks := make([]any, 0, len(hooks))
			removedFromEntry := false
			for hookIndex, rawHook := range hooks {
				hook, ok := rawHook.(map[string]any)
				if !ok {
					return false, 0, fmt.Errorf("event %q entry %d hook %d must be an object", event, entryIndex, hookIndex)
				}
				typeName, _ := hook["type"].(string)
				if !strings.EqualFold(strings.TrimSpace(typeName), "command") {
					keptHooks = append(keptHooks, rawHook)
					continue
				}
				command, _ := hook["command"].(string)
				specIndex := codexOwnedHookSpecIndex(strings.TrimSpace(command), aliases, specs)
				if specIndex < 0 {
					keptHooks = append(keptHooks, rawHook)
					continue
				}
				spec := specs[specIndex]
				matcher, _ := entry["matcher"].(string)
				canonical := event == spec.Event && strings.EqualFold(strings.TrimSpace(matcher), strings.TrimSpace(spec.Matcher)) && strings.TrimSpace(command) == strings.TrimSpace(spec.Command)
				if canonical && !canonicalSeen[specIndex] {
					canonicalSeen[specIndex] = true
					keptHooks = append(keptHooks, rawHook)
				} else {
					changed = true
					removed++
					removedFromEntry = true
				}
			}
			if len(keptHooks) == 0 && removedFromEntry {
				changed = true
				continue
			}
			entry["hooks"] = keptHooks
			keptEntries = append(keptEntries, rawEntry)
		}
		if len(keptEntries) != len(entries) {
			hooksByEvent[event] = keptEntries
		}
	}
	return changed, removed, nil
}

func codexOwnedHookSpecIndex(command string, aliases map[string]string, specs []claudeHookSpec) int {
	if target, ok := aliases[command]; ok {
		for index, spec := range specs {
			if target == spec.Command {
				return index
			}
		}
	}
	for index, spec := range specs {
		if _, ok := migrateOwnedHookCommand(command, spec.Command); ok {
			return index
		}
	}
	return -1
}

func ensureHooks(settingsPath string, global bool, specs []claudeHookSpec, commandAliases map[string]string) (ensureHooksResult, error) {
	return ensureHooksWithReconciler(settingsPath, global, specs, commandAliases, nil)
}

type hookReconciler func(map[string]any, []claudeHookSpec) (changed bool, removed int, err error)

func ensureHooksWithReconciler(settingsPath string, global bool, specs []claudeHookSpec, commandAliases map[string]string, reconcile hookReconciler) (ensureHooksResult, error) {
	result := ensureHooksResult{
		SettingsPath:   settingsPath,
		TotalCodemap:   len(specs),
		TargetIsGlobal: global,
	}

	settingsExisted := false
	root := make(map[string]interface{})
	data, err := os.ReadFile(settingsPath)
	switch {
	case err == nil:
		settingsExisted = true
		if len(strings.TrimSpace(string(data))) > 0 {
			root, err = decodeJSONObject(data)
			if err != nil {
				return result, fmt.Errorf("parse %s: %w", settingsPath, err)
			}
			if root == nil {
				return result, fmt.Errorf("parse %s: root must be an object", settingsPath)
			}
		}
	case os.IsNotExist(err):
		result.CreatedFile = true
	default:
		return result, fmt.Errorf("read %s: %w", settingsPath, err)
	}

	hooksByEvent := make(map[string]any)
	if raw, ok := root["hooks"]; ok && raw != nil {
		var ok bool
		hooksByEvent, ok = raw.(map[string]any)
		if !ok {
			return result, fmt.Errorf("parse hooks in %s: hooks must be an object", settingsPath)
		}
	}
	migrated := false
	if reconcile != nil {
		var removed int
		migrated, removed, err = reconcile(hooksByEvent, specs)
		result.RemovedHooks = removed
	} else {
		migrated, err = migrateRawHookCommands(hooksByEvent, commandAliases, specs)
	}
	if err != nil {
		return result, fmt.Errorf("parse hooks in %s: %w", settingsPath, err)
	}

	for _, spec := range specs {
		entries, err := rawHookEntries(hooksByEvent, spec.Event)
		if err != nil {
			return result, fmt.Errorf("parse hooks in %s: %w", settingsPath, err)
		}
		if hasRawHookSpec(entries, spec) {
			result.ExistingHooks++
			continue
		}
		entry := map[string]any{
			"hooks": []any{map[string]any{"type": "command", "command": spec.Command}},
		}
		if spec.Matcher != "" {
			entry["matcher"] = spec.Matcher
		}
		hooksByEvent[spec.Event] = append(entries, entry)
		result.AddedHooks++
	}

	// Preserve no-op behavior when settings already contain all recommended hooks.
	if settingsExisted && result.AddedHooks == 0 && !migrated {
		return result, nil
	}

	root["hooks"] = hooksByEvent

	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		return result, fmt.Errorf("create .claude directory: %w", err)
	}

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return result, fmt.Errorf("encode settings: %w", err)
	}
	out = append(out, '\n')

	if err := writeFileAtomic(settingsPath, out, 0o644); err != nil {
		return result, fmt.Errorf("write %s: %w", settingsPath, err)
	}
	result.WroteFile = true

	return result, nil
}

func migrateRawHookCommands(hooksByEvent map[string]any, aliases map[string]string, specs []claudeHookSpec) (bool, error) {
	migrated := false
	for event := range hooksByEvent {
		entries, err := rawHookEntries(hooksByEvent, event)
		if err != nil {
			return false, err
		}
		for entryIndex, rawEntry := range entries {
			entry, ok := rawEntry.(map[string]any)
			if !ok {
				return false, fmt.Errorf("event %q entry %d must be an object", event, entryIndex)
			}
			rawHooks, exists := entry["hooks"]
			if !exists || rawHooks == nil {
				continue
			}
			hooks, ok := rawHooks.([]any)
			if !ok {
				return false, fmt.Errorf("event %q entry %d hooks must be an array", event, entryIndex)
			}
			for hookIndex, rawHook := range hooks {
				hook, ok := rawHook.(map[string]any)
				if !ok {
					return false, fmt.Errorf("event %q entry %d hook %d must be an object", event, entryIndex, hookIndex)
				}
				typeName, _ := hook["type"].(string)
				if !strings.EqualFold(strings.TrimSpace(typeName), "command") {
					continue
				}
				command, _ := hook["command"].(string)
				if replacement, ok := aliases[strings.TrimSpace(command)]; ok {
					hook["command"] = replacement
					migrated = true
					continue
				}
				for _, spec := range specs {
					if replacement, ok := migrateOwnedHookCommand(command, spec.Command); ok {
						if command != replacement {
							hook["command"] = replacement
							migrated = true
						}
						break
					}
				}
			}
		}
	}
	return migrated, nil
}

func rawHookEntries(hooksByEvent map[string]any, event string) ([]any, error) {
	raw, exists := hooksByEvent[event]
	if !exists || raw == nil {
		return nil, nil
	}
	entries, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("event %q must be an array", event)
	}
	return entries, nil
}

func hasRawHookSpec(entries []any, spec claudeHookSpec) bool {
	targetCommand := strings.TrimSpace(spec.Command)
	requiredMatcher := strings.TrimSpace(spec.Matcher)
	for _, rawEntry := range entries {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		matcher, _ := entry["matcher"].(string)
		if requiredMatcher != "" && !strings.EqualFold(strings.TrimSpace(matcher), requiredMatcher) {
			continue
		}
		hooks, _ := entry["hooks"].([]any)
		for _, rawHook := range hooks {
			hook, ok := rawHook.(map[string]any)
			if !ok {
				continue
			}
			typeName, _ := hook["type"].(string)
			command, _ := hook["command"].(string)
			if strings.EqualFold(strings.TrimSpace(typeName), "command") && strings.TrimSpace(command) == targetCommand {
				return true
			}
		}
	}
	return false
}

func hasHookSpec(entries []claudeHookEntry, spec claudeHookSpec) bool {
	targetCommand := strings.TrimSpace(spec.Command)
	requiredMatcher := strings.TrimSpace(spec.Matcher)
	for _, entry := range entries {
		if requiredMatcher != "" && !strings.EqualFold(strings.TrimSpace(entry.Matcher), requiredMatcher) {
			continue
		}
		for _, hook := range entry.Hooks {
			if strings.EqualFold(strings.TrimSpace(hook.Type), "command") && strings.TrimSpace(hook.Command) == targetCommand {
				return true
			}
		}
	}
	return false
}

func mcpServerArgs(server map[string]any) []string {
	switch args := server["args"].(type) {
	case []string:
		return args
	case []any:
		out := make([]string, len(args))
		for i, value := range args {
			text, ok := value.(string)
			if !ok {
				return nil
			}
			out[i] = text
		}
		return out
	default:
		return nil
	}
}

func stringSlicesEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func isAbsoluteIntegrationPath(path string) bool {
	if filepath.IsAbs(path) {
		return true
	}
	return len(path) >= 3 && ((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) && path[1] == ':' && (path[2] == '\\' || path[2] == '/')
}

func tomlString(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func tomlStringArray(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = tomlString(value)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func replaceCodexMCPCommand(data []byte, executable string, args []string) ([]byte, error) {
	lines := strings.SplitAfter(string(data), "\n")
	start, end := -1, len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\n"))
		if start < 0 {
			header := strings.TrimSpace(tomlValueWithoutComment(trimmed))
			if header == "[mcp_servers.codemap]" || header == `[mcp_servers."codemap"]` || header == "[mcp_servers.'codemap']" {
				start = i
			}
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			end = i
			break
		}
	}
	if start < 0 {
		return nil, errors.New("recognized codemap table could not be located")
	}
	commandCount, argsCount := 0, 0
	for i := start + 1; i < end; i++ {
		line := lines[i]
		newline := ""
		if strings.HasSuffix(line, "\n") {
			line = strings.TrimSuffix(line, "\n")
			newline = "\n"
		}
		equals := strings.IndexByte(line, '=')
		if equals < 0 {
			continue
		}
		key := strings.TrimSpace(line[:equals])
		var replacement string
		switch key {
		case "command":
			commandCount++
			replacement = tomlString(executable)
		case "args":
			argsCount++
			replacement = tomlStringArray(args)
		default:
			continue
		}
		if !isSingleLineTOMLValue(line[equals+1:]) {
			return nil, fmt.Errorf("recognized codemap %s assignment spans multiple lines", key)
		}
		comment := tomlInlineComment(line[equals+1:])
		lines[i] = line[:equals+1] + " " + replacement + comment + newline
	}
	if commandCount != 1 || argsCount != 1 {
		return nil, errors.New("recognized codemap table must contain one command and one args assignment")
	}
	updated := []byte(strings.Join(lines, ""))
	var reparsed map[string]any
	if err := toml.Unmarshal(updated, &reparsed); err != nil {
		return nil, fmt.Errorf("generated invalid TOML: %w", err)
	}
	return updated, nil
}

func tomlInlineComment(value string) string {
	if index := tomlCommentIndex(value); index >= 0 {
		return " " + strings.TrimSpace(value[index:])
	}
	return ""
}

func tomlValueWithoutComment(value string) string {
	if index := tomlCommentIndex(value); index >= 0 {
		return value[:index]
	}
	return value
}

func tomlCommentIndex(value string) int {
	var quote byte
	escaped := false
	for i := 0; i < len(value); i++ {
		char := value[i]
		if escaped {
			escaped = false
			continue
		}
		if quote == '"' && char == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if char == quote {
				quote = 0
			}
			continue
		}
		if char == '"' || char == '\'' {
			quote = char
			continue
		}
		if char == '#' {
			return i
		}
	}
	return -1
}

func isSingleLineTOMLValue(value string) bool {
	value = strings.TrimSpace(tomlValueWithoutComment(value))
	if value == "" {
		return false
	}
	var parsed map[string]any
	return toml.Unmarshal([]byte("value = "+value+"\n"), &parsed) == nil
}

func migrateOwnedHookCommand(existing, target string) (string, bool) {
	existing = strings.TrimSpace(existing)
	target = strings.TrimSpace(target)
	targetHook := strings.Index(target, " hook ")
	if targetHook < 0 {
		return "", false
	}
	suffix := target[targetHook:]
	marker := " --integration="
	markerIndex := strings.LastIndex(suffix, marker)
	if markerIndex < 0 {
		return "", false
	}
	legacySuffix := suffix[:markerIndex]
	if existing == "codemap"+legacySuffix {
		return target, true
	}
	if existing == target || existing == "codemap"+suffix || existing == "codemap.exe"+suffix {
		return target, true
	}
	if strings.HasSuffix(existing, legacySuffix) {
		prefix := strings.TrimSpace(strings.TrimSuffix(existing, legacySuffix))
		path, ok := unquoteHookExecutable(prefix)
		if ok && isAbsoluteIntegrationPath(path) && isLegacyCodemapHookExecutable(path) {
			return target, true
		}
	}
	if !strings.HasSuffix(existing, suffix) {
		return "", false
	}
	prefix := strings.TrimSpace(strings.TrimSuffix(existing, suffix))
	path, ok := unquoteHookExecutable(prefix)
	if !ok || !isAbsoluteIntegrationPath(path) {
		return "", false
	}
	return target, true
}

func isLegacyCodemapHookExecutable(path string) bool {
	normalized := strings.ReplaceAll(path, `\`, "/")
	name := normalized[strings.LastIndex(normalized, "/")+1:]
	return name == "codemap" || name == "codemap.exe"
}

func unquoteHookExecutable(value string) (string, bool) {
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		return strings.ReplaceAll(value[1:len(value)-1], `'"'"'`, `'`), true
	}
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		return strings.ReplaceAll(value[1:len(value)-1], `\"`, `"`), true
	}
	if !strings.ContainsAny(value, " \t\r\n") {
		return value, true
	}
	return "", false
}
