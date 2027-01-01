package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"codemap/cmd"
	"codemap/config"
	"codemap/handoff"
	"codemap/internal/buildinfo"
	"codemap/internal/projectpath"
	"codemap/limits"
	codemapmcp "codemap/mcp"
	"codemap/render"
	"codemap/scanner"
	"codemap/watch"
)

type watchProcess interface {
	Start() error
	Stop()
	FileCount() int
	GetEvents(limit int) []watch.Event
}

var (
	newWatchProcess = func(root string, verbose bool) (watchProcess, error) {
		return watch.NewDaemon(root, verbose)
	}
	watchIsRunning         = watch.IsRunning
	stopWatchDaemon        = watch.Stop
	claimWatchDaemonPID    = watch.ClaimDaemonPID
	executablePath         = os.Executable
	execCommand            = exec.Command
	notifySignals          = signal.Notify
	terminalChecker        = isTerminal
	acquireWatchTransition = watch.AcquireTransition
	releaseWatchTransition = func(transition *watch.Transition) error { return transition.Release() }
	writeWatchProcessPID   = watch.WriteProcessPID
)

// watchReadinessEnv names the inherited descriptor (a handle on Windows) the
// daemon writes its readiness JSON to.
const watchReadinessEnv = "CODEMAP_WATCH_READINESS_FD"

// watchReadinessTimeout bounds how long `watch start` waits for the initial
// build; a daemon still alive at the deadline is kept, not killed.
var watchReadinessTimeout = 10 * time.Second

var (
	errDaemonAlreadyRunning  = errors.New("another watch daemon is already running")
	errWatchReadinessTimeout = errors.New("daemon readiness timed out")
)

type watchReadiness struct {
	Error string `json:"error,omitempty"`
}

func main() {
	args, projectRootExplicit, err := applyGlobalRootOptions(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(2)
	}
	os.Args = append([]string{os.Args[0]}, args...)

	if len(os.Args) >= 2 && (os.Args[1] == "version" || os.Args[1] == "--version" || os.Args[1] == "-version") {
		fmt.Printf("codemap %s\n", buildinfo.Current())
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "status" {
		if err := runStatusSubcommand(); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Handle "watch" subcommand before flag parsing
	if len(os.Args) >= 2 && os.Args[1] == "watch" {
		subCmd := "status"
		if len(os.Args) >= 3 {
			subCmd = os.Args[2]
		}
		if len(os.Args) >= 4 && os.Args[3] == "--all" {
			if err := runWatchAll(subCmd); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			return
		}
		root, _ := os.Getwd()
		if len(os.Args) >= 4 {
			root = os.Args[3]
		}
		if err := runWatchSubcommand(subCmd, root); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Handle "hook" subcommand before flag parsing
	if len(os.Args) >= 2 && os.Args[1] == "hook" {
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "Usage: codemap hook <hookname>")
			fmt.Fprintln(os.Stderr, "Available hooks: session-start, subagent-start, pre-edit, post-edit, prompt-submit, pre-compact, session-stop")
			fmt.Fprintln(os.Stderr, "session-start also starts 'codemap watch daemon <root>' when none is running and writes runtime state under the project's .codemap/ directory. 'codemap watch stop' ends it.")
			os.Exit(1)
		}
		hookName := os.Args[2]
		root, _ := os.Getwd()
		// Hook stdout is an agent prompt, never a terminal: no colour, ever.
		render.SetColorMode(render.ColorNever)
		hookAgent := "claude"
		hookIntegration := ""
		for _, arg := range os.Args[3:] {
			switch {
			case arg == "--agent=codex":
				hookAgent = "codex"
				_ = os.Setenv("CODEX", "1")
			case strings.HasPrefix(arg, "--agent="):
				fmt.Fprintf(os.Stderr, "Unsupported hook agent: %s\n", strings.TrimPrefix(arg, "--agent="))
				os.Exit(2)
			case strings.HasPrefix(arg, "--integration="):
				hookIntegration = strings.TrimPrefix(arg, "--integration=")
			default:
				root = arg
			}
		}
		// The flag names the agent; inherited CLAUDE_CODE/CODEX from a parent
		// session must not relabel it (#226).
		_ = os.Setenv("CODEMAP_HOOK_AGENT", hookAgent)
		if hookIntegration != "" {
			valid := (hookIntegration == "claude-setup" && hookAgent == "claude") ||
				(hookIntegration == "codex-setup" && hookAgent == "codex")
			if !valid {
				fmt.Fprintf(os.Stderr, "Unsupported hook integration: %s for agent %s\n", hookIntegration, hookAgent)
				os.Exit(2)
			}
		}
		if hookName == "session-start" && hookIntegration != "" {
			cmd.RepairSubagentHook(root, hookAgent)
		}
		if err := cmd.RunHookWithTimeout(hookName, root, cmd.HookTimeoutFromEnv(os.Getenv)); err != nil {
			var timeoutErr *cmd.HookTimeoutError
			if errors.As(err, &timeoutErr) {
				fmt.Fprintf(os.Stderr, "Hook warning: %v\n", timeoutErr)
				fmt.Fprintln(os.Stderr, "Continuing without hook output. Set CODEMAP_HOOK_TIMEOUT=0 to disable timeout.")
				return
			}
			fmt.Fprintf(os.Stderr, "Hook error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Handle "config" subcommand before default analysis flag parsing.
	if len(os.Args) >= 2 && os.Args[1] == "config" {
		subCmd := ""
		if len(os.Args) >= 3 {
			subCmd = os.Args[2]
		}
		root, _ := os.Getwd()
		if len(os.Args) >= 4 {
			root = os.Args[3]
		}
		cmd.RunConfig(subCmd, root)
		return
	}

	// Handle "setup" subcommand before default analysis flag parsing.
	if len(os.Args) >= 2 && os.Args[1] == "setup" {
		root, _ := os.Getwd()
		if code := cmd.RunSetup(os.Args[2:], root); code != 0 {
			os.Exit(code)
		}
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "doctor" {
		root, _ := os.Getwd()
		if code := cmd.RunDoctor(os.Args[2:], root); code != 0 {
			os.Exit(code)
		}
		return
	}

	// Handle "mcp" subcommand before default analysis flag parsing.
	if len(os.Args) >= 2 && os.Args[1] == "mcp" {
		if code := cmd.RunMCPScoped(os.Args[2:], projectRootExplicit); code != 0 {
			os.Exit(code)
		}
		return
	}

	// Handle "skill" subcommand before default analysis flag parsing.
	if len(os.Args) >= 2 && os.Args[1] == "skill" {
		root, _ := os.Getwd()
		cmd.RunSkill(os.Args[2:], root)
		return
	}

	// Handle "plugin" subcommand before global flag parsing
	if len(os.Args) >= 2 && os.Args[1] == "plugin" {
		cmd.RunPlugin(os.Args[2:])
		return
	}

	// Handle "context" subcommand before default analysis flag parsing.
	if len(os.Args) >= 2 && os.Args[1] == "context" {
		root, _ := os.Getwd()
		cmd.RunContext(os.Args[2:], root)
		return
	}

	// Handle "serve" subcommand before global flag parsing
	if len(os.Args) >= 2 && os.Args[1] == "serve" {
		root, _ := os.Getwd()
		cmd.RunServe(os.Args[2:], root)
		return
	}

	// Handle "handoff" subcommand before global flag parsing
	if len(os.Args) >= 2 && os.Args[1] == "handoff" {
		runHandoffSubcommand(os.Args[2:])
		return
	}

	// Handle "blast-radius" subcommand before global flag parsing
	if len(os.Args) >= 2 && os.Args[1] == "blast-radius" {
		runBlastRadiusSubcommand(os.Args[2:])
		return
	}

	// Handle "find" subcommand before global flag parsing
	if len(os.Args) >= 2 && os.Args[1] == "find" {
		root, _ := os.Getwd()
		if code := runFindSubcommand(os.Args[2:], root); code != 0 {
			os.Exit(code)
		}
		return
	}

	// Handle "ask" subcommand before global flag parsing (EXPERIMENTAL bartender prototype).
	if len(os.Args) >= 2 && os.Args[1] == "ask" {
		root, _ := os.Getwd()
		if code := runAskSubcommand(os.Args[2:], root); code != 0 {
			os.Exit(code)
		}
		return
	}

	// Handle "collide" subcommand before global flag parsing
	if len(os.Args) >= 2 && os.Args[1] == "collide" {
		root, _ := os.Getwd()
		if code := runCollideSubcommand(os.Args[2:], root); code != 0 {
			os.Exit(code)
		}
		return
	}

	// Handle "session" subcommand before global flag parsing
	if len(os.Args) >= 2 && os.Args[1] == "session" {
		root, _ := os.Getwd()
		if code := runSessionSubcommand(os.Args[2:], root, os.Stdout, os.Stderr); code != 0 {
			os.Exit(code)
		}
		return
	}

	// Handle "check", "layers" and "comments" subcommands before global flag parsing
	if len(os.Args) >= 2 && (os.Args[1] == "check" || os.Args[1] == "layers" || os.Args[1] == "comments") {
		root, _ := os.Getwd()
		run := runCheckSubcommand
		switch os.Args[1] {
		case "layers":
			run = runLayersSubcommand
		case "comments":
			run = runCommentsSubcommand
		}
		if code := run(os.Args[2:], root, os.Stdout, os.Stderr); code != 0 {
			os.Exit(code)
		}
		return
	}

	skylineMode := flag.Bool("skyline", false, "Enable skyline visualization mode")
	animateMode := flag.Bool("animate", false, "Enable animation (use with --skyline)")
	depsMode := flag.Bool("deps", false, "Enable dependency graph mode (function/import analysis)")
	diffMode := flag.Bool("diff", false, "Only show files changed vs main (or use --ref to specify branch)")
	diffRef := flag.String("ref", "main", "Branch/ref to compare against (use with --diff; default: main, else the repository's default branch)")
	includeUntracked := flag.Bool("include-untracked", false, "With --diff --ref: also list untracked files (left out by default when a ref is given)")
	depthLimit := flag.Int("depth", 0, "Limit tree depth (0 = unlimited)")
	maxFiles := flag.Int("max-files", 0, "Scan bound: files kept and the largest repo a dependency scan runs on (0 = config max_files or 50000, -1 = unbounded)")
	onlyExts := flag.String("only", "", "Only show files with these extensions (comma-separated, e.g., 'swift,go')")
	excludePatterns := flag.String("exclude", "", "Exclude files matching patterns (comma-separated, e.g., '.xcassets,Fonts')")
	jsonMode := flag.Bool("json", false, "Output JSON (for Python renderer compatibility)")
	debugMode := flag.Bool("debug", false, "Show debug info (gitignore loading, paths, etc.)")
	watchMode := flag.Bool("watch", false, "Live file watcher daemon (experimental)")
	stdinMode := flag.Bool("stdin", false, "Read file manifest from stdin (use with --deps)")
	importersMode := flag.String("importers", "", "Check file impact: who imports it, is it a hub?")
	hubsMode := flag.Bool("hubs", false, "List hub files (3+ importers)")
	hotspotsMode := flag.Bool("hotspots", false, "Rank files by lines x fan-out (top 10)")
	fileMode := flag.String("file", "", "Show imports, importers, and hub status for one file")
	topologyMode := flag.Bool("topology", false, "Show project/module dependency topology")
	moduleMode := flag.String("module", "", "Show context for one exact module ID or unique name")
	moduleFileMode := flag.String("module-file", "", "Show context for the module owning a repository-relative file")
	ecosystemMode := flag.String("ecosystem", "", "Filter topology to one provider/ecosystem")
	helpMode := flag.Bool("help", false, "Show help")
	flag.BoolVar(helpMode, "h", false, "Show help (shorthand)")
	// Short flag aliases
	flag.IntVar(depthLimit, "d", 0, "Limit tree depth (shorthand)")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Run 'codemap --help' for usage.")
	}
	// flag.CommandLine exits on a bad flag, so there is no error to handle.
	positionals, _ := cmd.ParseInterspersed(flag.CommandLine, os.Args[1:])
	refExplicit, depthExplicit := false, false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "ref":
			refExplicit = true
		case "depth", "d":
			depthExplicit = true
		case "importers", "file":
			// An unset shell variable must not fall through to the tree.
			if f.Value.String() == "" {
				fmt.Fprintf(os.Stderr, "Error: --%s needs a file path\n", f.Name)
				os.Exit(2)
			}
		}
	})
	if *depthLimit < 0 {
		fmt.Fprintln(os.Stderr, "Error: --depth must be 0 (unlimited) or more")
		os.Exit(2)
	}

	if *helpMode {
		fmt.Println("codemap - Generate a brain map of your codebase for LLM context")
		fmt.Println()
		fmt.Println("Usage: codemap [options] [path]")
		fmt.Println()
		fmt.Println("Options:")
		fmt.Println("  --help              Show this help message")
		fmt.Println("  --version           Show build version")
		fmt.Println("  -C, --project-root <repo> Operate on code in <repo>.")
		fmt.Println("  --setup-root <repo> Reuse state from <repo>/.codemap.")
		fmt.Println("  --color <mode>      Colour output: auto (default: only on a terminal, off when NO_COLOR is set), always, never")
		fmt.Println("  --skyline           City skyline visualization")
		fmt.Println("  --animate           Animated skyline (use with --skyline)")
		fmt.Println("  --deps              Dependency flow map (functions & imports)")
		fmt.Println("  --diff              Only show files changed vs main")
		fmt.Println("  --ref <branch>      Branch to compare against (default: main, else the default branch)")
		fmt.Println("  --include-untracked With --diff --ref: also list untracked files")
		fmt.Println("  --depth, -d <n>     Tree depth, 0 = everything (default: all, cut to 28KB when not on a terminal)")
		fmt.Println("  --only <exts>       Only show files with these extensions (e.g., 'swift,go')")
		fmt.Println("  --exclude <patterns> Exclude paths matching patterns (e.g., '.xcassets,Fonts')")
		fmt.Println("  --stdin             Read JSON file manifest from stdin (use with --deps)")
		fmt.Println("  --importers <file>  Check file impact (who imports it, hub status)")
		fmt.Println("  --hubs              List hub files (3+ importers)")
		fmt.Println("  --hotspots          Rank files by lines x fan-out (top 10)")
		fmt.Println("  --file <file>       Imports, importers, and hub status for one file")
		fmt.Println("  --json              Output machine-readable JSON")
		fmt.Println("  --debug             Show scanner and path diagnostics")
		fmt.Println("  --watch             Run the live file watcher daemon")
		fmt.Println("  --topology          Project/module dependency topology")
		fmt.Println("  --module <id|name>  Context for one module ID or unique name")
		fmt.Println("  --module-file <file> Context for the module owning a file")
		fmt.Println("  --ecosystem <provider> Filter topology by provider")
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println("  codemap .                       # Basic tree view")
		fmt.Println("  codemap --skyline .             # Skyline visualization")
		fmt.Println("  codemap --skyline --animate     # Animated skyline")
		fmt.Println("  codemap --deps /path/to/proj    # Dependency flow map")
		fmt.Println("  codemap --diff                  # Files changed vs main")
		fmt.Println("  codemap --diff --ref develop    # Files changed vs develop")
		fmt.Println("  codemap --depth 3 .             # Show only 3 levels deep")
		fmt.Println("  codemap --only swift .          # Just Swift files")
		fmt.Println("  codemap --exclude .xcassets,Fonts,.png  # Hide assets")
		fmt.Println("  codemap --importers scanner/types.go  # Check file impact")
		fmt.Println("  codemap --topology /path/to/repo      # Project/module topology")
		fmt.Println("  codemap --module app /path/to/repo    # Context for module app")
		fmt.Println("  echo '{...}' | codemap --deps --stdin  # Deps from file manifest")
		fmt.Println()
		fmt.Println("Remote repos (clones temporarily):")
		fmt.Println("  codemap github.com/user/repo    # GitHub repo")
		fmt.Println("  codemap https://github.com/user/repo")
		fmt.Println("  codemap gitlab.com/user/repo    # GitLab repo")
		fmt.Println()
		fmt.Println("Note: Flags can come before or after the path/URL.")
		fmt.Println()
		fmt.Println("Hooks (for Claude Code and Codex integration):")
		fmt.Println("  codemap hook session-start      # Show project context (starts the watch daemon)")
		fmt.Println("  codemap hook pre-edit           # Check before editing (stdin)")
		fmt.Println("  codemap hook post-edit          # Check after editing (stdin)")
		fmt.Println("  codemap hook prompt-submit      # Parse user prompt (stdin)")
		fmt.Println("  codemap hook pre-compact        # Save state before compact")
		fmt.Println("  codemap hook session-stop       # Session summary")
		fmt.Println("  session-start starts 'codemap watch daemon <root>' when none is running and writes")
		fmt.Println("  runtime state under the project's .codemap/ directory. 'codemap watch stop' ends it.")
		fmt.Println("  codemap handoff [path]          # Build handoff artifact for agent switching")
		fmt.Println("  codemap blast-radius [path]     # Review bundle that lists every affected file")
		fmt.Println("  codemap collide                 # Rank open PRs by shared-file merge-order hazard")
		fmt.Println("  codemap find <query>            # Where is X defined: rank by path, symbol names, then body text")
		fmt.Println("  codemap ask <question>          # EXPERIMENTAL: smallest-sufficient cards or NO_MATCH (bartender)")
		fmt.Println("  codemap layers                  # Layers the paths encode, and the imports between them")
		fmt.Println("  codemap session                 # Prototype: what this agent session edited, and what it may have missed")
		fmt.Println("  codemap check                   # Enforce .codemap/boundaries.json: exit 1 names each forbidden import or symbol")
		fmt.Println("  codemap comments --diff         # Comments this branch added, and which excuse a banned symbol")
		fmt.Println()
		fmt.Println("Project config:")
		fmt.Println("  codemap config init             # Create .codemap/config.json (auto-detects extensions)")
		fmt.Println("  codemap config show             # Show current project config")
		fmt.Println()
		fmt.Println("Plugin management:")
		fmt.Println("  codemap plugin install          # Install/update and activate the Codemap plugin")
		fmt.Println("  codemap doctor                  # Check Codex or Claude integration prerequisites")
		fmt.Println()
		fmt.Println("MCP server:")
		fmt.Println("  codemap mcp                     # Run Codemap MCP server on stdio")
		fmt.Println()
		fmt.Println("More subcommands:")
		fmt.Println("  codemap watch status|start|stop # Manage the background watch daemon")
		fmt.Println("  codemap watch status|stop --all # List or stop every watch daemon this user started")
		fmt.Println("  codemap skill list|show <name>  # List or show bundled agent skills")
		fmt.Println("  codemap context                 # Print machine-readable project context JSON")
		fmt.Println("  codemap serve                   # Serve project intelligence over HTTP")
		fmt.Println("  codemap version                 # Show build version")
		fmt.Println("  codemap status                  # Version, project root, config, watch daemon")
		fmt.Println()
		fmt.Println("Recommended onboarding:")
		fmt.Println("  codemap setup                   # Configure project and agent hooks")
		fmt.Println("  codemap setup --global          # Write hooks to ~/.claude/settings.json")
		os.Exit(0)
	}

	fileTarget := importersMode
	if *fileTarget == "" {
		fileTarget = fileMode
	}
	rootArg := ""
	if len(positionals) > 0 {
		rootArg = positionals[0]
	}
	root, importer, err := resolveImportersInvocation(rootArg, *fileTarget, projectRootExplicit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(2)
	}
	*fileTarget = importer
	if root == "" {
		root = "."
	}

	// Handle GitHub URLs - clone to temp dir (but prefer local paths if they exist)
	var tempDir string
	var remoteURL, repoName string
	_, localPathErr := os.Stat(root)
	if isGitHubURL(root) && localPathErr != nil {
		// Only clone if it looks like a URL AND doesn't exist locally
		// This preserves ~/go/src/github.com/user/repo style paths
		remoteURL = root
		repoName = extractRepoName(root)
		var err error
		tempDir, err = cloneRepo(root, repoName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error cloning repo: %v\n", err)
			os.Exit(1)
		}
		defer os.RemoveAll(tempDir)
		root = tempDir
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error getting absolute path: %v\n", err)
		os.Exit(1)
	}
	// A bare word that isn't a directory is almost always a typo'd subcommand
	// ("codemap drift"), so fail with directions instead of a path-resolution error.
	if _, statErr := os.Stat(root); os.IsNotExist(statErr) {
		fmt.Fprintf(os.Stderr, "Error: path %q does not exist.\n", root)
		// "codemap deps" and "codemap hubs" are flags; name the one meant.
		if flag.Lookup(root) != nil || root == "help" {
			fmt.Fprintf(os.Stderr, "Did you mean 'codemap --%s'?\n", root)
		} else {
			fmt.Fprintln(os.Stderr, "If you meant a subcommand, run 'codemap --help' for the full list.")
		}
		os.Exit(1)
	}
	if _, err := cmd.ValidateProjectPath(absRoot); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Initialize gitignore cache (supports nested .gitignore files)
	gitCache := scanner.NewGitIgnoreCache(root)

	// Parse --only and --exclude flags
	var only, exclude []string
	if *onlyExts != "" {
		for _, ext := range strings.Split(*onlyExts, ",") {
			if trimmed := strings.TrimSpace(ext); trimmed != "" {
				only = append(only, trimmed)
			}
		}
	}
	if *excludePatterns != "" {
		for _, pattern := range strings.Split(*excludePatterns, ",") {
			if trimmed := strings.TrimSpace(pattern); trimmed != "" {
				exclude = append(exclude, trimmed)
			}
		}
	}

	// Load project config. --only and --depth override the config; --exclude
	// adds to the config's exclude list (issue #150), since a config exclude
	// is a standing decision about the repo and one run narrowing further
	// must not silently re-admit it.
	autoFilter := tempDir == "" && len(only) == 0 && cmd.AutoConfigActive(absRoot)
	var gitListed []scanner.FileInfo
	if autoFilter {
		gitListed = cmd.RefreshAutoConfig(absRoot)
	}
	projCfg := config.Load(absRoot)
	if len(only) == 0 && len(projCfg.Only) > 0 {
		only = projCfg.Only
	}
	exclude = config.MergeExcludes(projCfg.Exclude, exclude)
	if !depthExplicit && projCfg.Depth > 0 {
		*depthLimit = projCfg.Depth
	}
	if *maxFiles == 0 {
		*maxFiles = projCfg.MaxFiles
	}
	filters := scanner.Filters{Only: only, Exclude: exclude, MaxFiles: *maxFiles}

	if *debugMode {
		fmt.Fprintf(os.Stderr, "[debug] Root path: %s\n", root)
		fmt.Fprintf(os.Stderr, "[debug] Absolute path: %s\n", absRoot)
		fmt.Fprintf(os.Stderr, "[debug] GitIgnore cache initialized (supports nested .gitignore files)\n")
	}

	// Watch mode - start daemon
	if *watchMode {
		resolvedRoot, _, err := cmd.ResolveNearestGitRoot(absRoot)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error getting watch root: %v\n", err)
			os.Exit(1)
		}
		runWatchMode(resolvedRoot, *debugMode)
		return
	}

	// Importers mode - check file impact
	if *importersMode != "" {
		runImportersMode(absRoot, *importersMode, *jsonMode, filters)
		return
	}
	if *hotspotsMode {
		runHotspotsMode(absRoot, *jsonMode, filters)
		return
	}
	if *jsonMode && *fileMode != "" {
		runImportersMode(absRoot, *fileMode, true, filters)
		return
	}
	if *jsonMode && *hubsMode {
		report, err := codemapmcp.BuildHubsReport(context.Background(), absRoot, filters)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error building file graph: %v\n", err)
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(report)
		return
	}
	if *hubsMode || *fileMode != "" {
		text, err := codemapmcp.HubsText(context.Background(), absRoot, filters)
		if *fileMode != "" {
			text, err = codemapmcp.FileContextText(context.Background(), absRoot, *fileMode, filters)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error building file graph: %v\n", err)
			os.Exit(1)
		}
		fmt.Print(text)
		return
	}

	if *moduleMode != "" && *moduleFileMode != "" {
		fmt.Fprintln(os.Stderr, "Error: specify either --module or --module-file, not both")
		os.Exit(2)
	}
	requestedTopology := *topologyMode || *moduleMode != "" || *moduleFileMode != ""
	if *ecosystemMode != "" && !requestedTopology {
		fmt.Fprintln(os.Stderr, "Error: --ecosystem requires --topology, --module, or --module-file")
		os.Exit(2)
	}
	if requestedTopology {
		topologyRoot, err := canonicalTopologyRoot(absRoot)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error selecting topology project: %v\n", err)
			os.Exit(1)
		}
		if err := runTopologyMode(context.Background(), topologyRoot, *moduleMode, *moduleFileMode, *ecosystemMode, *jsonMode, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "Error building topology: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// Get changed files if --diff is specified
	var diffInfo *scanner.DiffInfo
	if *diffMode {
		if !refExplicit {
			*diffRef = scanner.DefaultBaseRef(context.Background(), absRoot)
		}
		var err error
		diffInfo, err = scanner.GitDiffInfo(context.Background(), absRoot, *diffRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error getting git diff: %v\n", err)
			fmt.Fprintf(os.Stderr, "Make sure '%s' is a valid branch/ref\n", *diffRef)
			os.Exit(1)
		}
		// An explicit ref is a branch or PR comparison, where untracked files
		// are the reviewer's scratch, not the change (#154 part 6). Plain
		// --diff keeps them: agents run it before committing new files.
		if refExplicit && !*includeUntracked {
			diffInfo.DropUntracked()
		}
		// With --json the empty result falls through to the encoders below, so
		// a caller always gets an object.
		if len(diffInfo.Changed) == 0 && !*jsonMode {
			fmt.Printf("No files changed vs %s\n", *diffRef)
			os.Exit(0)
		}
	}

	// Handle --deps mode separately
	if *depsMode {
		var changedFiles map[string]bool
		if diffInfo != nil {
			changedFiles = diffInfo.Changed
		}
		runDepsMode(absRoot, root, *jsonMode, *diffRef, changedFiles, *stdinMode, filters)
		return
	}

	mode := "tree"
	if *skylineMode {
		mode = "skyline"
	}

	// Scan files, keeping at most the bound and counting the rest (#186).
	treeFilters := filters
	treeFilters.IncludeSymlinks = true
	files, totalFiles, err := scanner.ScanFilesBounded(context.Background(), root, gitCache, treeFilters)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error walking tree: %v\n", err)
		os.Exit(1)
	}
	autoNote := ""
	if autoFilter {
		autoNote = cmd.AutoFilterNote(projCfg, gitListed)
	}
	var scanBound *scanner.ScanBound
	if totalFiles > len(files) {
		scanBound = &scanner.ScanBound{Scanned: len(files), Total: totalFiles, Limit: limits.ScanFileBound(*maxFiles)}
	}

	// Filter to changed files if --diff specified (with diff info annotations)
	var impact scanner.DiffImpact
	var deleted, notScanned []string
	var activeDiffRef string
	if diffInfo != nil {
		scanned := files
		files = scanner.FilterToChangedWithInfo(files, diffInfo)
		deleted, notScanned = diffInfo.Unlisted(files)
		var ready *scanner.FileGraph
		if os.Getenv(cmd.DiffDaemonGraphEnv) != "" {
			ready, _ = watch.ValidateCachedGraph(watch.ReadState(absRoot), absRoot, config.Load(absRoot))
		}
		var reused bool
		if impact, reused = scanner.ImpactFromCachedGraph(files, scanned, ready); !reused {
			impact, err = scanner.AnalyzeImpact(context.Background(), absRoot, files)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error analyzing impact: %v\n", err)
			os.Exit(1)
		}
		activeDiffRef = *diffRef
	}

	project := scanner.Project{
		Root:      absRoot,
		Name:      repoName,
		RemoteURL: remoteURL,
		Mode:      mode,
		Animate:   *animateMode,
		Files:     files,
		DiffRef:   activeDiffRef,
		Impact:    impact.Impact,
		Depth:     *depthLimit,
		Only:      only,
		Exclude:   exclude,
		ScanBound: scanBound,

		Deleted:           deleted,
		ChangedNotScanned: notScanned,
		CoverageStatus:    impact.CoverageStatus,
		CoverageNotes:     impact.CoverageNotes,
	}

	// Render or output JSON
	if *jsonMode {
		json.NewEncoder(os.Stdout).Encode(project)
	} else if *skylineMode {
		render.Skyline(os.Stdout, project, *animateMode)
	} else {
		if diffInfo == nil {
			project.Hubs, project.HubNote = cmd.TreeHubs(context.Background(), absRoot, len(files), filters)
			project.UntrackedDirs = cmd.UntrackedDirs(root)
			project.LineCounts = cmd.CountLines(absRoot, files)
		}
		// The cap is for agents and other captured output. A person can scroll,
		// and naming a depth asks for that tree, whatever its size.
		if diffInfo == nil && !depthExplicit && !render.StdoutIsTerminal() {
			render.TreeWithin(os.Stdout, project, limits.MaxTreeOutputBytes)
		} else {
			render.Tree(os.Stdout, project)
		}
		if diffInfo == nil && *onlyExts == "" {
			if note := cmd.StartHereNote(absRoot, filters, gitCache); note != "" {
				fmt.Println(note)
			}
		}
		if autoNote != "" {
			fmt.Println(autoNote)
		}
	}
	if !*jsonMode && scanBound != nil {
		fmt.Printf("  Coverage: partial — %s\n", scanBound.Note())
	}
	if !*jsonMode && !*skylineMode {
		printHiddenSource(absRoot, filters)
	}
}

func applyGlobalRootOptions(args []string) ([]string, bool, error) {
	opts, remaining, err := cmd.ParseGlobalRootOptions(args)
	if err != nil {
		return nil, false, err
	}
	colorMode, err := render.ParseColorMode(opts.Color)
	if err != nil {
		return nil, false, err
	}
	render.SetColorMode(colorMode)
	if !opts.Active() {
		launchDir, err := os.Getwd()
		if err != nil {
			return nil, false, fmt.Errorf("get working directory: %w", err)
		}
		if _, err := projectpath.Select(launchDir); err != nil {
			return nil, false, err
		}
		return remaining, false, nil
	}

	launchDir, err := os.Getwd()
	if err != nil {
		return nil, false, fmt.Errorf("get working directory: %w", err)
	}
	roots, err := cmd.ResolveGlobalRoots(opts, launchDir)
	if err != nil {
		return nil, false, err
	}
	// Canonicalize the stored setup root so projectpath and daemon args agree
	// with the resolved project root (e.g. macOS /var -> /private/var).
	if canonical, err := filepath.EvalSymlinks(roots.Setup); err == nil {
		roots.Setup = canonical
	}
	// Chdir into the literal requested directory (matching `git -C`), not the
	// Git-boundary walk-up used for storage/setup discovery: see
	// cmd.InvocationRoots.Operate.
	if err := os.Chdir(roots.Operate); err != nil {
		return nil, false, fmt.Errorf("change to project root %q: %w", roots.Operate, err)
	}
	if opts.SetupRoot != "" {
		projectpath.SetSetupRoot(roots.Setup)
	} else {
		projectpath.ResetSetupRoot()
	}

	return remaining, opts.Directory != "", nil
}

func resolveImportersInvocation(root, importer string, projectRootExplicit bool) (string, string, error) {
	// A relative file names a path from the working directory, so from a
	// subdirectory the project is still the enclosing repository.
	if root == "" && !projectRootExplicit && importer != "" && !filepath.IsAbs(importer) {
		if abs, err := filepath.Abs(importer); err == nil {
			if _, err := os.Stat(abs); err == nil {
				if inferredRoot, file, err := resolveImportersInvocation("", abs, false); err == nil {
					return inferredRoot, file, nil
				}
			}
		}
	}
	if root != "" || projectRootExplicit || importer == "" || !filepath.IsAbs(importer) {
		// Canonicalize the importer so the relative path matches the
		// canonicalized project root (e.g. macOS /tmp -> /private/tmp).
		if filepath.IsAbs(importer) {
			if canonical, err := filepath.EvalSymlinks(importer); err == nil {
				importer = canonical
			}
		}
		return root, importer, nil
	}

	canonicalImporter, err := filepath.EvalSymlinks(importer)
	if err != nil {
		return "", "", fmt.Errorf("resolve --importers file %q: %w", importer, err)
	}
	inferred, found, err := cmd.ResolveNearestGitRoot(filepath.Dir(canonicalImporter))
	if err != nil {
		return "", "", fmt.Errorf("infer project root from --importers %q: %w", importer, err)
	}
	if !found {
		return "", "", fmt.Errorf("infer project root from --importers %q: file is not inside a Git repository", importer)
	}
	return inferred, canonicalImporter, nil
}

// stdinManifest is the JSON format accepted by --stdin.
type stdinManifest struct {
	Root  string `json:"root"`
	Files []struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	} `json:"files"`
}

// safeStdinManifestPath validates a --stdin manifest file path and returns a
// cleaned, slash-normalized path that stays inside the manifest root. Absolute
// paths and any ".." traversal are rejected so a hostile manifest cannot write
// outside the private temp directory.
func safeStdinManifestPath(rel string) (string, bool) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", false
	}
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) || filepath.IsAbs(cleaned) {
		return "", false
	}
	return cleaned, true
}

func runDepsMode(absRoot, root string, jsonMode bool, diffRef string, changedFiles map[string]bool, stdinMode bool, filters scanner.Filters) {
	var outcome scanner.ScanOutcome
	var externalDeps map[string][]string
	var graph *scanner.FileGraph
	var err error

	if stdinMode {
		outcome, externalDeps, graph, err = runDepsFromStdin(filters)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading stdin manifest: %v\n", err)
			os.Exit(1)
		}
		if externalDeps == nil {
			externalDeps = make(map[string][]string)
		}
	} else {
		outcome, err = scanForDepsOutcomeWithHint(absRoot, filters)
		if err != nil {
			if errors.Is(err, scanner.ErrAstGrepNotFound) {
				printAstGrepInstallHint(os.Stderr, err)
			} else {
				fmt.Fprintf(os.Stderr, "Error scanning dependencies: %v\n", err)
			}
			os.Exit(1)
		}
		externalDeps, err = scanner.ReadExternalDeps(context.Background(), absRoot, 0)
		if err != nil {
			externalDeps = make(map[string][]string)
		}
		// Build the graph from the scan outcome. The graph is best-effort: a
		// fail-closed scan or a non-fatal graph build problem must not turn
		// --deps into a hard error. Coverage falls back to the scan outcome's
		// own sources when no graph is available.
		if built, graphErr := scanner.BuildFileGraphFromOutcome(context.Background(), absRoot, outcome, filters); graphErr == nil {
			graph = built
		}
	}

	// Filter to changed files if --diff specified
	if changedFiles != nil {
		outcome.Analyses = scanner.FilterAnalysisToChanged(outcome.Analyses, changedFiles)
	}

	// Derive coverage from the graph's provenance when one was built; otherwise
	// fall back to the scan outcome's sources (nil graph = empty stdin manifest
	// or best-effort graph failure).
	coverage := scanner.CoverageFromSources(outcome.Sources)
	if graph != nil {
		coverage = graph.Coverage.Contract()
	}
	depsProject := scanner.NewDepsProjectWithCoverageAndFilters(absRoot, outcome.Analyses, externalDeps, diffRef, coverage, filters)

	// Render or output JSON
	if jsonMode {
		json.NewEncoder(os.Stdout).Encode(depsProject)
	} else {
		render.Depgraph(context.Background(), os.Stdout, depsProject)
		if !stdinMode {
			printHiddenSource(absRoot, filters)
		}
	}
}

func printHiddenSource(root string, filters scanner.Filters) {
	if note := scanner.HiddenSourceNote(context.Background(), root, filters); note != "" {
		fmt.Println(note)
	}
}

// scanForDepsOutcomeWithHint wraps scanner.ScanForDeps (extracted for testability).
func scanForDepsOutcomeWithHint(root string, filters scanner.Filters) (scanner.ScanOutcome, error) {
	return scanner.ScanForDeps(context.Background(), root, filters)
}

// runDepsFromStdin reads a JSON manifest from stdin, writes files to a temp
// directory, runs ast-grep on it, and returns the results with paths matching
// the original manifest.
func runDepsFromStdin(filters scanner.Filters) (scanner.ScanOutcome, map[string][]string, *scanner.FileGraph, error) {
	var manifest stdinManifest
	if err := json.NewDecoder(os.Stdin).Decode(&manifest); err != nil {
		return scanner.ScanOutcome{}, nil, nil, fmt.Errorf("invalid JSON: %w", err)
	}

	if len(manifest.Files) == 0 {
		// Return a valid empty graph/outcome so callers never dereference a nil
		// graph when deriving coverage; an empty manifest is an empty answer.
		return scanner.ScanOutcome{}, nil, &scanner.FileGraph{}, nil
	}

	// Create temp directory and write manifest files
	tempDir, err := os.MkdirTemp("", "codemap-stdin-*")
	if err != nil {
		return scanner.ScanOutcome{}, nil, nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tempDir)

	for _, f := range manifest.Files {
		rel, ok := safeStdinManifestPath(f.Path)
		if !ok {
			return scanner.ScanOutcome{}, nil, nil, fmt.Errorf("invalid manifest path %q: must be a relative path inside the manifest root", f.Path)
		}
		dest := filepath.Join(tempDir, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return scanner.ScanOutcome{}, nil, nil, fmt.Errorf("mkdir %s: %w", filepath.Dir(dest), err)
		}
		if err := os.WriteFile(dest, []byte(f.Content), 0644); err != nil {
			return scanner.ScanOutcome{}, nil, nil, fmt.Errorf("write %s: %w", f.Path, err)
		}
	}

	// Run ast-grep on temp directory
	outcome, err := scanner.ScanForDeps(context.Background(), tempDir, filters)
	if err != nil {
		return scanner.ScanOutcome{}, nil, nil, err
	}

	// Read external deps from temp directory (manifest may include go.mod etc.)
	externalDeps, err := scanner.ReadExternalDeps(context.Background(), tempDir, 0)
	if err != nil {
		return scanner.ScanOutcome{}, nil, nil, err
	}

	// Build the graph in the temp directory so coverage provenance is honest.
	graph, err := scanner.BuildFileGraphFromOutcome(context.Background(), tempDir, outcome, filters)
	if err != nil {
		return scanner.ScanOutcome{}, nil, nil, err
	}

	return outcome, externalDeps, graph, nil
}

// FileAnalysis is a type alias for use in main package.
type FileAnalysis = scanner.FileAnalysis

func runWatchMode(root string, verbose bool) {
	fmt.Println("codemap watch - Live code graph daemon")
	fmt.Println()

	cmd.RefreshAutoConfig(root)
	daemon, err := newWatchProcess(root, verbose)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	if err := daemon.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "Error starting watch: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Watching: %s\n", root)
	fmt.Printf("Files tracked: %d (every file under the root, before config filters)\n", daemon.FileCount())
	fmt.Println("Event log: " + filepath.Join(projectpath.ProjectRuntimeDir(root), "events.log"))
	fmt.Println()
	fmt.Println("Press Ctrl+C to stop")
	fmt.Println()

	// Wait for interrupt
	sigChan := make(chan os.Signal, 1)
	notifySignals(sigChan, os.Interrupt, syscall.SIGTERM)
	<-sigChan

	fmt.Println()
	fmt.Println("Shutting down...")
	daemon.Stop()

	// Print session summary
	events := daemon.GetEvents(0)
	fmt.Println()
	fmt.Println("Session summary:")
	fmt.Printf("  Files tracked: %d (every file under the root, before config filters)\n", daemon.FileCount())
	fmt.Printf("  Events logged: %d\n", len(events))
}

func buildImportersReport(root, file string, filters scanner.Filters) (scanner.ImportersReport, error) {
	fg, err := scanner.BuildFileGraph(context.Background(), root, filters)
	if err != nil {
		return scanner.ImportersReport{}, err
	}
	return buildImportersReportFromGraph(root, file, fg)
}

// runStatusSubcommand is the CLI side of the MCP status tool.
func runStatusSubcommand() error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, found, err := cmd.ResolveNearestGitRoot(cwd)
	if err != nil {
		return err
	}
	fmt.Printf("codemap %s\n", buildinfo.Current())
	if !found {
		fmt.Printf("Project root: %s (no enclosing repository)\n", cwd)
		return nil
	}
	fmt.Printf("Project root: %s\n", root)
	configPath := config.ConfigPath(root)
	if _, err := os.Stat(configPath); err == nil {
		fmt.Printf("Config: %s\n", configPath)
	} else {
		fmt.Println("Config: none (run 'codemap config init')")
	}
	return runWatchSubcommand("status", root)
}

func runImportersMode(root, file string, jsonMode bool, filters scanner.Filters) {
	report, err := buildImportersReport(root, file, filters)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error building file graph: %v\n", err)
		os.Exit(1)
	}

	if jsonMode {
		_ = json.NewEncoder(os.Stdout).Encode(report)
		return
	}
	renderImportersReportCLI(os.Stdout, report)
}

func runWatchSubcommand(subCmd, root string) error {
	absRoot, _, err := cmd.ResolveNearestGitRoot(root)
	if err != nil {
		return err
	}
	absRoot, err = cmd.ValidateProjectPath(absRoot)
	if err != nil {
		return err
	}
	// Canonicalize so the daemon identity and path comparisons agree (e.g.
	// macOS /var -> /private/var).
	if canonical, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = canonical
	}

	switch subCmd {
	case "start":
		transition, err := acquireWatchTransition(absRoot)
		if errors.Is(err, watch.ErrTransitionLocked) {
			// Another start won the race; its daemon is ours too.
			for deadline := time.Now().Add(watchReadinessTimeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				if active, _ := watch.ResolveActiveRuntime(absRoot); active.PID > 0 && !active.Legacy {
					fmt.Println("Watch daemon already running")
					return nil
				}
			}
			return fmt.Errorf("another watch start held the lock and no daemon came up within %s", watchReadinessTimeout)
		}
		if err != nil {
			return fmt.Errorf("starting daemon: %w", err)
		}
		defer func() {
			if transition != nil {
				_ = releaseWatchTransition(transition)
			}
		}()
		active, err := watch.ResolveActiveRuntime(absRoot)
		if err != nil {
			return fmt.Errorf("starting daemon: %w", err)
		}
		if active.Legacy {
			if err := watch.StopActive(active); err != nil {
				return fmt.Errorf("replacing daemon from an older codemap (pid %d): %w", active.PID, err)
			}
			fmt.Printf("Stopped watch daemon from an older codemap (pid %d); starting a current one\n", active.PID)
		} else if active.PID > 0 {
			fmt.Println("Watch daemon already running")
			return nil
		}
		if err := watch.PreserveStalePIDEvidence(active); err != nil {
			return fmt.Errorf("preserving stale daemon PID: %w", err)
		}
		// Fork a background daemon
		exe, err := executablePath()
		if err != nil {
			return err
		}
		args := projectpath.PrependSetupRootArgs("watch", "daemon", absRoot)
		cmd := execCommand(exe, args...)
		cmd.Stdout = nil
		cmd.Stderr = nil
		cmd.Stdin = nil
		// Readiness travels over an inherited pipe, not a file: a path in a
		// shared temp dir could be swapped for a symlink the daemon writes
		// through. Once start stops reading, a late write just gets EPIPE.
		readyRead, readyWrite, err := os.Pipe()
		if err != nil {
			return fmt.Errorf("creating daemon readiness pipe: %w", err)
		}
		defer readyRead.Close()
		// Detach from parent process group (Unix only)
		setSysProcAttr(cmd)
		readyFD, err := inheritReadinessPipe(cmd, readyWrite)
		if err != nil {
			_ = readyWrite.Close()
			return fmt.Errorf("passing daemon readiness pipe: %w", err)
		}
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, watchReadinessEnv+"="+readyFD)
		startErr := cmd.Start()
		_ = readyWrite.Close()
		if startErr != nil {
			return fmt.Errorf("starting daemon: %w", startErr)
		}
		pid := cmd.Process.Pid
		if err := writeWatchProcessPID(absRoot, pid); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Process.Release()
			return fmt.Errorf("publishing daemon PID: %w", err)
		}
		if err := releaseWatchTransition(transition); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Process.Release()
			return fmt.Errorf("releasing daemon transition: %w", err)
		}
		transition = nil
		exited := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exited) }()
		err = waitWatchReadiness(readyRead, watchReadinessTimeout, exited)
		if errors.Is(err, errWatchReadinessTimeout) {
			fmt.Printf("Watch daemon started (pid %d), still building the initial graph\n", pid)
			fmt.Println("  Next: `codemap watch status` shows when it is ready.")
			return nil
		}
		if err != nil {
			_ = cmd.Process.Kill()
			_ = watch.RemoveProcessPID(absRoot, pid)
			return fmt.Errorf("starting daemon: %w", err)
		}
		fmt.Printf("Watch daemon started (pid %d)\n", pid)

	case "daemon":
		// Internal: run as the actual daemon process
		return runDaemon(absRoot)

	case "stop":
		active, resolveErr := watch.ResolveActiveRuntime(absRoot)
		if resolveErr != nil {
			return fmt.Errorf("stopping daemon: %w", resolveErr)
		}
		if active.PID <= 0 && !watchIsRunning(absRoot) {
			fmt.Println("Watch daemon not running")
			return nil
		}
		if err := stopWatchDaemon(absRoot); err != nil {
			if errors.Is(err, watch.ErrForeignDaemonPID) {
				fmt.Println("Watch daemon not running (cleared stale PID file)")
				return nil
			}
			return fmt.Errorf("stopping daemon: %w", err)
		}
		fmt.Println("Watch daemon stopped")

	case "status":
		active, err := watch.ResolveActiveRuntime(absRoot)
		if err != nil {
			return fmt.Errorf("watch daemon status unavailable: %w", err)
		}
		if active.Legacy {
			fmt.Printf("Watch daemon from an older codemap running (pid %d); it keeps state where this version does not read it\n", active.PID)
			fmt.Println("  Next: `codemap watch start` replaces it.")
		} else if active.PID > 0 {
			state := watch.ReadState(absRoot)
			// A daemon whose state writes fail is still "running"; without
			// this line its stale numbers would read as current (#140).
			writeFailure := watch.ReadStateWriteError(absRoot)
			reportWriteFailure := func() {
				if writeFailure == nil {
					return
				}
				fmt.Printf("  state write failing: %s (%d attempts since %s, last %s)\n",
					writeFailure.Error, writeFailure.Attempts,
					writeFailure.FirstFailedAt.Local().Format("15:04:05"), writeFailure.LastFailedAt.Local().Format("15:04:05"))
				fmt.Printf("  Next: make %s writable; the daemon retries on its own.\n", writeFailure.Path)
			}
			if state != nil {
				fmt.Printf("Watch daemon running\n")
				reportWriteFailure()
				if writeFailure != nil {
					fmt.Printf("  Files and Hubs below are from the last successful write (%s), not live\n", state.UpdatedAt.Local().Format("15:04:05"))
				}
				// The tree, --deps and --skyline each count a different scope;
				// say which one this is (#154).
				fmt.Printf("  Files: %d (every watched file, before config filters)\n", state.FileCount)
				fmt.Printf("  Hubs: %d\n", len(state.Hubs))
				fmt.Printf("  Updated: %s\n", state.UpdatedAt.Format("15:04:05"))
			} else {
				fmt.Println("Watch daemon running, building the initial graph (no state yet)")
				reportWriteFailure()
			}
		} else {
			fmt.Println("Watch daemon not running")
		}

	default:
		return fmt.Errorf("unknown watch command %q (usage: codemap watch [start|stop|status])", subCmd)
	}
	return nil
}

// runWatchAll lists or stops every registered daemon this user started
// (#155 defect 2, #151 item 3).
func runWatchAll(subCmd string) error {
	daemons := watch.ListDaemons()
	switch subCmd {
	case "status", "stop":
	default:
		return fmt.Errorf("--all applies to watch status|stop, not %q", subCmd)
	}
	if len(daemons) == 0 {
		fmt.Println("No watch daemons running")
		return nil
	}
	failed := 0
	for _, d := range daemons {
		if subCmd == "status" {
			fmt.Printf("pid %d  up %s  %s\n", d.PID, time.Since(d.Started).Round(time.Second), d.Root)
			continue
		}
		if err := watch.StopDaemon(d); err != nil {
			failed++
			fmt.Printf("pid %d  %s: %v\n", d.PID, d.Root, err)
			continue
		}
		fmt.Printf("pid %d  stopped  %s\n", d.PID, d.Root)
	}
	if failed > 0 {
		return fmt.Errorf("%d watch daemon(s) not stopped", failed)
	}
	return nil
}

func runHandoffSubcommand(args []string) {
	fs := flag.NewFlagSet("handoff", flag.ExitOnError)
	since := fs.String("since", "6h", "Look back window for recent events (Go duration, e.g. 2h, 30m)")
	baseRef := fs.String("ref", "", "Git base ref for diff (default: main, else the repository's default branch)")
	jsonMode := fs.Bool("json", false, "Output raw handoff JSON")
	latest := fs.Bool("latest", false, "Read the latest saved handoff instead of generating a new one")
	prefixOnly := fs.Bool("prefix", false, "Render only the stable prefix layer")
	deltaOnly := fs.Bool("delta", false, "Render only the recent delta layer")
	detailPath := fs.String("detail", "", "Load full detail for a changed file path from handoff delta")
	noSave := fs.Bool("no-save", false, "Do not persist generated handoff artifact")
	positionals, err := cmd.ParseInterspersed(fs, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if *prefixOnly && *deltaOnly {
		fmt.Fprintln(os.Stderr, "Error: --prefix and --delta are mutually exclusive")
		os.Exit(1)
	}

	root := "."
	if len(positionals) > 0 {
		root = positionals[0]
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if _, err := cmd.ValidateProjectPath(absRoot); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	var artifact *handoff.Artifact
	if *latest {
		artifact, err = handoff.ReadLatest(absRoot)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading handoff: %v\n", err)
			os.Exit(1)
		}
		if artifact == nil {
			fmt.Printf("No handoff artifact found at %s\n", handoff.LatestPath(absRoot))
			return
		}
	} else {
		sinceDuration, err := time.ParseDuration(*since)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Invalid --since duration: %v\n", err)
			os.Exit(1)
		}
		if sinceDuration <= 0 {
			fmt.Fprintf(os.Stderr, "Invalid --since duration: must be > 0\n")
			os.Exit(1)
		}
		artifact, err = handoff.Build(absRoot, handoff.BuildOptions{
			BaseRef: *baseRef,
			Since:   sinceDuration,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error building handoff: %v\n", err)
			os.Exit(1)
		}
		if !*noSave {
			if err := handoff.WriteLatest(absRoot, artifact); err != nil {
				fmt.Fprintf(os.Stderr, "Error saving handoff: %v\n", err)
				os.Exit(1)
			}
		}
	}

	if *detailPath != "" {
		detail, err := handoff.BuildFileDetail(absRoot, artifact, *detailPath, nil)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading handoff detail: %v\n", err)
			os.Exit(1)
		}
		if *jsonMode {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(detail); err != nil {
				fmt.Fprintf(os.Stderr, "Error encoding JSON: %v\n", err)
				os.Exit(1)
			}
			return
		}
		out := handoff.RenderFileDetailMarkdown(detail)
		out = limits.TruncateAtLineBoundary(out, limits.MaxHandoffDetailBytes, "\n\n... (handoff detail truncated)\n")
		fmt.Print(out)
		return
	}

	if *jsonMode {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		switch {
		case *prefixOnly:
			if err := enc.Encode(artifact.Prefix); err != nil {
				fmt.Fprintf(os.Stderr, "Error encoding JSON: %v\n", err)
				os.Exit(1)
			}
		case *deltaOnly:
			if err := enc.Encode(artifact.Delta); err != nil {
				fmt.Fprintf(os.Stderr, "Error encoding JSON: %v\n", err)
				os.Exit(1)
			}
		default:
			if err := enc.Encode(artifact); err != nil {
				fmt.Fprintf(os.Stderr, "Error encoding JSON: %v\n", err)
				os.Exit(1)
			}
		}
		return
	}

	var out string
	switch {
	case *prefixOnly:
		out = handoff.RenderPrefixMarkdown(artifact.Prefix)
	case *deltaOnly:
		out = handoff.RenderDeltaMarkdown(artifact.Delta)
	default:
		out = handoff.RenderMarkdown(artifact)
	}
	out = limits.TruncateAtLineBoundary(out, limits.MaxHandoffMarkdownBytes, "\n\n... (handoff output truncated)\n")
	fmt.Print(out)
	if !*latest && !*noSave {
		fmt.Println()
		fmt.Printf("Saved: %s\n", handoff.LatestPath(absRoot))
		fmt.Printf("Prefix: %s\n", handoff.PrefixPath(absRoot))
		fmt.Printf("Delta: %s\n", handoff.DeltaPath(absRoot))
		fmt.Printf("Metrics: %s\n", handoff.MetricsPath(absRoot))
	}
}

func runDaemon(root string) (runErr error) {
	ready := openWatchReadiness()
	publish := func(err error) {
		if ready != nil {
			// A `watch start` that stopped waiting makes this EPIPE; nobody
			// is listening then, so the daemon keeps running (#270).
			_ = publishWatchReadiness(ready, err)
			ready = nil
		}
	}
	defer func() { publish(runErr) }()
	claimed, err := claimWatchDaemonPID(root, os.Getpid())
	if err != nil {
		return fmt.Errorf("claiming daemon: %w", err)
	}
	if !claimed {
		// Another daemon owns this root (#155 defect 1): exit 0 without output.
		// A spawning `watch start` still learns why through the readiness pipe.
		publish(errDaemonAlreadyRunning)
		return nil
	}
	// The tree and the hooks read this config; a daemon that built its graph
	// without it would have the graph rejected by both for its whole life.
	cmd.RefreshAutoConfig(root)
	daemon, err := newWatchProcess(root, false)
	if err != nil {
		_ = watch.RemoveProcessPID(root, os.Getpid())
		return err
	}
	if err := daemon.Start(); err != nil {
		_ = watch.RemoveProcessPID(root, os.Getpid())
		return fmt.Errorf("starting watch: %w", err)
	}
	publish(nil)
	// Wait for a stop signal, or for the daemon to become an orphan (#227,
	// #155): a removed worktree or a session that never sent SessionEnd
	// leaves nobody to stop it, so it must notice on its own.
	sigChan := make(chan os.Signal, 1)
	notifySignals(sigChan, syscall.SIGTERM, syscall.SIGINT)
	waitForDaemonExit(sigChan, daemonRootPollInterval, func() bool { return cmd.DaemonShouldExit(root, time.Now()) })

	daemon.Stop()
	_ = watch.RemoveProcessPID(root, os.Getpid())
	return nil
}

const daemonRootPollInterval = 30 * time.Second

// waitForDaemonExit returns when a signal arrives or shouldExit reports true
// on a poll tick.
func waitForDaemonExit(sig <-chan os.Signal, poll time.Duration, shouldExit func() bool) {
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-sig:
			return
		case <-ticker.C:
			if shouldExit() {
				return
			}
		}
	}
}

// openWatchReadiness adopts the readiness pipe `watch start` passed down, or
// returns nil when the daemon was started some other way.
var openWatchReadiness = func() *os.File {
	fd, err := strconv.ParseUint(os.Getenv(watchReadinessEnv), 10, 64)
	if err != nil {
		return nil
	}
	_ = os.Unsetenv(watchReadinessEnv)
	return adoptReadinessPipe(uintptr(fd))
}

// publishWatchReadiness writes one readiness JSON value and closes the pipe.
func publishWatchReadiness(ready *os.File, readinessErr error) error {
	status := watchReadiness{}
	if readinessErr != nil {
		status.Error = readinessErr.Error()
	}
	err := json.NewEncoder(ready).Encode(status)
	if closeErr := ready.Close(); err == nil {
		err = closeErr
	}
	return err
}

var errDaemonExitedUnready = errors.New("daemon exited before reporting readiness")

// waitWatchReadiness returns the readiness the daemon writes to r. exited
// closes when the daemon process ends (nil: liveness unknown). A timeout wraps
// errWatchReadinessTimeout, so a caller can keep a daemon that is still
// building instead of treating it as failed (#270).
func waitWatchReadiness(r io.Reader, timeout time.Duration, exited <-chan struct{}) error {
	result := make(chan error, 1)
	go func() {
		var status watchReadiness
		switch err := json.NewDecoder(r).Decode(&status); {
		case errors.Is(err, io.EOF):
			result <- errDaemonExitedUnready
		case err != nil:
			result <- fmt.Errorf("reading daemon readiness: %w", err)
		case status.Error != "":
			result <- errors.New(status.Error)
		default:
			result <- nil
		}
	}()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	select {
	case err := <-result:
		return err
	case <-exited:
		// Anything written before exit is already in the pipe; the grace only
		// covers a descendant still holding the write end open.
		select {
		case err := <-result:
			return err
		case <-time.After(time.Second):
			return errDaemonExitedUnready
		}
	case <-deadline.C:
		return fmt.Errorf("%w after %s", errWatchReadinessTimeout, timeout)
	}
}

// isGitHubURL checks if the input looks like a GitHub repo URL
func isGitHubURL(s string) bool {
	s = strings.ToLower(s)
	return strings.HasPrefix(s, "github.com/") ||
		strings.HasPrefix(s, "https://github.com/") ||
		strings.HasPrefix(s, "http://github.com/") ||
		strings.HasPrefix(s, "gitlab.com/") ||
		strings.HasPrefix(s, "https://gitlab.com/")
}

// cloneRepo clones a git repo to a temp directory (shallow clone)
func cloneRepo(url string, repoName string) (string, error) {
	// Normalize URL
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		url = "https://" + url
	}

	// Create temp dir
	tempDir, err := os.MkdirTemp("", "codemap-")
	if err != nil {
		return "", fmt.Errorf("failed to create temp dir: %w", err)
	}

	// Only animate if stderr is a real terminal
	isTTY := terminalChecker(os.Stderr)

	var done chan bool
	if isTTY {
		anim := render.NewCloneAnimation(os.Stderr, repoName)
		done = make(chan bool)
		go func() {
			progress := 0
			for {
				select {
				case <-done:
					// Clear the line completely when done
					fmt.Fprint(os.Stderr, "\r\033[K")
					return
				default:
					anim.Render(progress)
					if progress < 95 {
						progress++
					}
					time.Sleep(50 * time.Millisecond)
				}
			}
		}()
	}

	// Shallow clone (quiet)
	cmd := execCommand("git", "clone", "--depth", "1", "--single-branch", "-q", url, tempDir)
	cloneErr := cmd.Run()

	if isTTY {
		done <- true
		time.Sleep(50 * time.Millisecond) // Let animation finish
	}

	if cloneErr != nil {
		os.RemoveAll(tempDir)
		return "", fmt.Errorf("git clone failed: %w", cloneErr)
	}

	return tempDir, nil
}

// isTerminal checks if a file is a terminal
func isTerminal(f *os.File) bool {
	stat, err := f.Stat()
	if err != nil {
		return false
	}
	return (stat.Mode() & os.ModeCharDevice) != 0
}

// extractRepoName extracts "owner/repo" from a GitHub URL
func extractRepoName(url string) string {
	// Remove protocol
	url = strings.TrimPrefix(url, "https://")
	url = strings.TrimPrefix(url, "http://")
	// Remove host
	url = strings.TrimPrefix(url, "github.com/")
	url = strings.TrimPrefix(url, "gitlab.com/")
	// Remove trailing .git
	url = strings.TrimSuffix(url, ".git")
	// Remove trailing slashes
	url = strings.TrimSuffix(url, "/")
	return url
}
