// Command kith runs the kith Matrix team agent.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // scheduler time zones work in the distroless image

	"github.com/Edu963/kith/internal/bot"
	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/observability"
)

// Set by the release build (-ldflags "-X main.version=…").
var (
	version = "dev"
	commit  = "none"
)

const usage = `kith — a team agent for Matrix, powered by Claude

Usage:
  kith [run] [-config path]        run the bot (default)
  kith config check [-config path] validate configuration and exit
  kith config env                  list supported environment variables
  kith healthcheck [-addr url]     probe a running instance (for container healthchecks)
  kith version                     print version

The config path defaults to $KITH_CONFIG, then ./kith.yaml if it exists.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	cmd := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "run":
		return cmdRun(args, stderr)
	case "config":
		if len(args) == 0 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		switch args[0] {
		case "check":
			return cmdConfigCheck(args[1:], stdout, stderr)
		case "env":
			for _, n := range config.EnvNames() {
				fmt.Fprintln(stdout, n)
			}
			fmt.Fprintln(stdout, "# secrets (each also accepts NAME_FILE):")
			for _, n := range config.SecretEnvNames() {
				fmt.Fprintln(stdout, n)
			}
			return 0
		}
	case "healthcheck":
		return cmdHealthcheck(args, stderr)
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "kith %s (%s)\n", version, commit)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprint(stderr, usage)
	return 2
}

func configFlag(fs *flag.FlagSet) *string {
	def := os.Getenv("KITH_CONFIG")
	if def == "" {
		if _, err := os.Stat("kith.yaml"); err == nil {
			def = "kith.yaml"
		}
	}
	return fs.String("config", def, "path to kith.yaml")
}

func cmdConfigCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if _, err := config.Load(*path); err != nil {
		fmt.Fprintf(stderr, "config invalid:\n%v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "config ok")
	return 0
}

func cmdRun(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintf(stderr, "config invalid:\n%v\n", err)
		return 1
	}
	log := observability.NewLogger(stderr, cfg.Log.Level, cfg.Log.Format)
	log.Info("starting kith", "version", version, "commit", commit, "user_id", cfg.Matrix.UserID, "homeserver", cfg.Matrix.Homeserver)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := bot.Run(ctx, cfg, log, bot.Options{Version: version}); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("kith stopped with error", "err", err)
		return 1
	}
	log.Info("kith stopped")
	return 0
}

func cmdHealthcheck(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", envOr("KITH_HEALTHCHECK_URL", "http://127.0.0.1:9090/healthz"), "health URL")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(*addr) //nolint:noctx // short-lived CLI probe
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "unhealthy:", resp.Status)
		return 1
	}
	return 0
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
