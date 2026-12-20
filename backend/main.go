package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"praxis/internal/bootstrap"
	"praxis/internal/platform"
)

const shutdownBudget = 30 * time.Second

type cliRequest struct {
	action       string
	dataDir      string
	forceConsole bool
	groupAlias   string
	verbose      bool
	quiet        bool
}

func main() {
	req, err := parseCLIArgs(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(os.Stdout)
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "[FAIL] %v\n", err)
		printUsage(os.Stderr)
		os.Exit(2)
	}

	switch req.action {
	case "init":
		runInit(req.dataDir)
	case "doctor":
		runDoctor(req.dataDir)
	case "status":
		runStatus(req.dataDir)
	case "chat":
		req.forceConsole = true
		runApp(req)
	case "serve":
		runApp(req)
	}
}

// parseCLIArgs 支持子命令前后任意位置的 --data-dir、--verbose、--quiet 等参数（例如 `praxis chat --verbose`）。
func parseCLIArgs(args []string) (cliRequest, error) {
	req := cliRequest{action: "serve"}
	if len(args) == 0 {
		return req, nil
	}

	// 若首参已是子命令，直接交由对应子命令独立 FlagSet 解析。
	if normalized, ok := normalizeAction(args[0]); ok {
		req.action = normalized
		return parseActionFlags(req, args[1:])
	}

	// 允许将全局参数写在子命令之前（例如 `praxis --data-dir /tmp/p chat --verbose`）。
	rootFS := newActionFlagSet("praxis", &req, true, false)
	if err := rootFS.Parse(args); err != nil {
		return cliRequest{}, err
	}
	if rootFS.NArg() == 0 {
		return req, nil
	}

	normalized, ok := normalizeAction(rootFS.Arg(0))
	if !ok {
		return cliRequest{}, fmt.Errorf(
			"unknown subcommand %q (supported: serve, chat, init, doctor, status)",
			rootFS.Arg(0),
		)
	}
	req.action = normalized
	return parseActionFlags(req, rootFS.Args()[1:])
}

func parseActionFlags(req cliRequest, rest []string) (cliRequest, error) {
	allowConsoleFlag := req.action == "serve"
	allowGroupFlag := req.action == "chat"
	fs := newActionFlagSet("praxis "+req.action, &req, allowConsoleFlag, allowGroupFlag)
	if err := fs.Parse(rest); err != nil {
		return cliRequest{}, err
	}
	if fs.NArg() > 0 {
		return cliRequest{}, fmt.Errorf("unexpected extra argument %q", fs.Arg(0))
	}
	return req, nil
}

func newActionFlagSet(
	name string,
	req *cliRequest,
	allowConsole bool,
	allowGroup bool,
) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&req.dataDir, "data-dir", req.dataDir, "Override Praxis data root directory")
	fs.BoolVar(&req.verbose, "verbose", req.verbose, "Always mirror structured logs to stderr")
	fs.BoolVar(&req.quiet, "quiet", req.quiet, "Suppress stderr log mirroring")
	if allowConsole {
		fs.BoolVar(&req.forceConsole, "console", req.forceConsole, "Run in interactive local console mode")
	}
	if allowGroup {
		fs.StringVar(&req.groupAlias, "group", req.groupAlias, "Attach console chat to a local group room alias")
	}
	return fs
}

func normalizeAction(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "serve", "daemon":
		return "serve", true
	case "chat", "console":
		return "chat", true
	case "init":
		return "init", true
	case "doctor":
		return "doctor", true
	case "status":
		return "status", true
	default:
		return "", false
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: praxis [serve|chat|init|doctor|status] [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Subcommands:")
	fmt.Fprintln(w, "  serve    Run the always-on daemon (default; uses enabled Telegram/QQ channels, else console)")
	fmt.Fprintln(w, "  chat     Run interactive local console mode (--group <alias> to attach a local group room)")
	fmt.Fprintln(w, "  init     Initialize default config.yaml, secrets.env, AGENT.md, and memory/profile.md")
	fmt.Fprintln(w, "  doctor   Validate config, agents, skills, SQLite, and data directory without starting daemon")
	fmt.Fprintln(w, "  status   Inspect running lock state, rooms, schedules, and configuration summary")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Common flags:")
	fmt.Fprintln(w, "  --data-dir <path>   Override data root directory (default: ~/.praxis)")
	fmt.Fprintln(w, "  --verbose           Mirror structured logs to stderr (including chat mode)")
	fmt.Fprintln(w, "  --quiet             Suppress stderr log mirroring (logs still write to praxis.log)")
}

func runInit(dataDir string) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
	defer cancel()

	report, err := bootstrap.InitWorkspace(ctx, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[FAIL] praxis init failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("[PASS] Praxis workspace initialized: %s\n", report.DataRoot)
	fmt.Printf("  config:  %s\n", report.ConfigFile)
	fmt.Printf("  secrets: %s\n", report.SecretsFile)
	fmt.Printf("  agent:   %s\n", report.PrimaryAgentMD)
	fmt.Printf("  profile: %s\n", report.ProfileMarkdown)
}

func runDoctor(dataDir string) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
	defer cancel()

	report := bootstrap.RunDoctor(ctx, dataDir)
	fmt.Printf("Praxis Doctor (%s)\n", report.DataRoot)
	for _, item := range report.Items {
		fmt.Printf("[%s] %-14s %s\n", item.Status, item.Name, item.Detail)
	}
	if report.HasFailure() {
		os.Exit(1)
	}
}

func runStatus(dataDir string) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
	defer cancel()

	summary, err := bootstrap.ReadStatus(ctx, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[FAIL] praxis status failed: %v\n", err)
		os.Exit(1)
	}

	state := "stopped"
	if summary.Running {
		state = "running"
	}
	model := summary.DefaultModel
	if model == "" {
		model = "(unconfigured)"
	}

	fmt.Printf("Praxis Status\n")
	fmt.Printf("  data_root:     %s\n", summary.DataRoot)
	fmt.Printf("  daemon:        %s\n", state)
	if summary.ConfigValid {
		fmt.Printf(
			"  config:        valid (model=%s, agents=%d, telegram=%v, qq=%v, mcp=%d)\n",
			model,
			summary.AgentsCount,
			summary.TelegramEnabled,
			summary.QQEnabled,
			summary.MCPServersCount,
		)
	} else {
		fmt.Printf("  config:        invalid (%s)\n", summary.ConfigError)
	}
	fmt.Printf("  rooms:         %d total (%d group)\n", summary.RoomsCount, summary.GroupRoomsCount)
	fmt.Printf("  schedules:     %d enabled / %d total\n", summary.EnabledJobs, summary.TotalJobs)
	fmt.Printf("  owner_bound:   %v\n", summary.OwnerBound)
}

func runApp(req cliRequest) {
	logToStderr := !req.forceConsole
	if req.verbose {
		logToStderr = true
	}
	if req.quiet {
		logToStderr = false
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app, err := bootstrap.Assemble(ctx, bootstrap.Options{
		DataDir:           req.dataDir,
		ForceConsole:      req.forceConsole,
		ConsoleGroupAlias: req.groupAlias,
		LogToStderr:       logToStderr,
	})
	if err != nil {
		if errors.Is(err, platform.ErrInstanceAlreadyRunning) {
			fmt.Fprintln(os.Stderr, "[FAIL] another Praxis instance is already running for this data directory")
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "[FAIL] praxis startup failed: %v\n", err)
		os.Exit(1)
	}

	runErr := app.Run(ctx)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
	defer cancel()
	closeErr := app.Close(shutdownCtx)

	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		fmt.Fprintf(os.Stderr, "[FAIL] praxis exited with error: %v\n", runErr)
		os.Exit(1)
	}
	if closeErr != nil {
		fmt.Fprintf(os.Stderr, "[WARN] praxis shutdown incomplete: %v\n", closeErr)
		os.Exit(1)
	}
}
