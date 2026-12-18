package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"praxis/internal/daemon"
	"praxis/internal/platform"
)

func main() {
	var (
		dataDir      string
		forceConsole bool
		verbose      bool
		quiet        bool
	)
	flag.StringVar(&dataDir, "data-dir", "", "Override Praxis data root directory (default: ~/.praxis)")
	flag.BoolVar(&forceConsole, "console", false, "Run with interactive local console channel instead of QQ")
	flag.BoolVar(&verbose, "verbose", false, "Always mirror structured logs to stderr (including console chat mode)")
	flag.BoolVar(&quiet, "quiet", false, "Suppress live log mirroring to stderr (logs still write to praxis.log)")
	flag.Parse()

	if flag.NArg() > 0 {
		switch flag.Arg(0) {
		case "chat", "console":
			forceConsole = true
		case "serve", "daemon":
		default:
			fmt.Fprintf(os.Stderr, "unknown subcommand %q (supported: serve, chat)\n", flag.Arg(0))
			os.Exit(2)
		}
	}

	logToStderr := !forceConsole
	if verbose {
		logToStderr = true
	}
	if quiet {
		logToStderr = false
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc, err := daemon.Open(ctx, daemon.Options{
		DataDir:      dataDir,
		ForceConsole: forceConsole,
		LogToStderr:  logToStderr,
	})
	if err != nil {
		if errors.Is(err, platform.ErrInstanceAlreadyRunning) {
			fmt.Fprintln(os.Stderr, "[FAIL] another Praxis instance is already running for this data directory")
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "[FAIL] praxis startup failed: %v\n", err)
		os.Exit(1)
	}

	runErr := svc.Run(ctx)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	closeErr := svc.Close(shutdownCtx)

	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		fmt.Fprintf(os.Stderr, "[FAIL] praxis exited with error: %v\n", runErr)
		os.Exit(1)
	}
	if closeErr != nil {
		fmt.Fprintf(os.Stderr, "[WARN] praxis shutdown incomplete: %v\n", closeErr)
		os.Exit(1)
	}
}
