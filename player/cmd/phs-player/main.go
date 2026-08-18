// Command phs-player is the PHS signage player service.
//
// It supervises mpv, keeps the assigned program on the display, and serves
// the local Admin and Simple Mode interfaces. It is designed to be started by
// systemd at boot and never touched again: no login, no network dependency,
// and automatic recovery from process or media failure.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/phs/phs-signage/player/internal/app"
	"github.com/phs/phs-signage/player/internal/auth"
	"github.com/phs/phs-signage/player/internal/config"
	"github.com/phs/phs-signage/player/internal/httpapi"
	"github.com/phs/phs-signage/player/internal/version"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "phs-player:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	// Subcommands come before flag parsing so `phs-player hash-password` does
	// not need a config file to exist.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "hash-password":
			return hashPassword(args[1:])
		case "version":
			info := version.Info()
			fmt.Printf("phs-player %s (%s) %s %s\n", info.Version, info.Commit, info.Platform, info.GoVersion)
			return nil
		default:
			return fmt.Errorf("unknown command %q", args[0])
		}
	}

	fs := flag.NewFlagSet("phs-player", flag.ContinueOnError)
	var (
		configPath = fs.String("config", config.DefaultPath, "path to the configuration file")
		playerID   = fs.String("id", "", "override the player identity")
		dataDir    = fs.String("data-dir", "", "override the data directory")
		listen     = fs.String("listen", "", "override the listen address")
		engine     = fs.String("engine", "", `override the playback engine ("mpv", "null" or "auto")`)
		devMode    = fs.Bool("dev", false, "development mode: local data directory, auto engine, open admin")
		logLevel   = fs.String("log-level", "info", "log level: debug, info, warn or error")
		printCfg   = fs.Bool("print-config", false, "print the effective configuration and exit")
	)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "phs-player — PHS signage player\n\nUsage:\n  phs-player [flags]\n  phs-player hash-password [password]\n  phs-player version\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := newLogger(*logLevel)
	slog.SetDefault(log)

	// In development the config file is optional: everything can come from
	// flags and defaults so a fresh checkout runs with `go run`.
	cfg, err := config.Load(*configPath, *devMode)
	if err != nil {
		return err
	}
	if *devMode {
		cfg = applyDevDefaults(cfg)
	}
	if *playerID != "" {
		cfg.PlayerID = *playerID
	}
	if *dataDir != "" {
		cfg.DataDir = *dataDir
		cfg.RuntimeDir = filepath.Join(*dataDir, "run")
	}
	if *listen != "" {
		cfg.HTTP.Listen = *listen
	}
	if *engine != "" {
		cfg.Playback.Engine = *engine
	}
	cfg, err = cfg.Validate()
	if err != nil {
		return err
	}
	if *printCfg {
		return printConfig(cfg)
	}

	if cfg.HTTP.AdminPasswordHash == "" && cfg.HTTP.AllowUnauthenticatedAdmin {
		log.Warn("the Admin interface has no password and is open to anyone on the network; " +
			"set http.admin_password_hash before putting this player into service")
	}

	info := version.Info()
	log.Info("starting phs-player",
		"version", info.Version, "commit", info.Commit, "platform", info.Platform,
		"player_id", cfg.PlayerID, "data_dir", cfg.DataDir, "engine", cfg.Playback.Engine)

	application, err := app.New(app.Options{Config: cfg, Logger: log})
	if err != nil {
		return err
	}
	defer application.Close()

	server, err := httpapi.NewServer(application, log)
	if err != nil {
		return err
	}

	// SIGTERM is what systemd sends on stop and restart; SIGINT is Ctrl-C in
	// development. Both mean the same thing: shut down cleanly and let mpv
	// release the display.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := application.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			errCh <- fmt.Errorf("player service: %w", err)
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		// The HTTP server is deliberately independent of playback: if
		// playback is broken, the Admin UI is exactly what someone needs.
		if err := server.ListenAndServe(ctx, cfg.HTTP.Listen); err != nil {
			errCh <- fmt.Errorf("http server: %w", err)
			stop()
		}
	}()

	wg.Wait()
	close(errCh)
	log.Info("phs-player stopped")
	return <-errCh
}

// applyDevDefaults makes the player runnable from a checkout on a developer
// workstation: data under ./run, mpv only if it happens to be installed, and
// an open Admin UI on localhost.
func applyDevDefaults(cfg config.Config) config.Config {
	if cfg.PlayerID == "" {
		cfg.PlayerID = "dev-player"
	}
	if cfg.PlayerName == "" {
		cfg.PlayerName = "Development Player"
	}
	cfg.DataDir = "run/data"
	cfg.RuntimeDir = "run/runtime"
	cfg.Playback.Engine = config.EngineAuto
	cfg.HTTP.Listen = "127.0.0.1:8080"
	cfg.HTTP.AllowUnauthenticatedAdmin = true
	cfg.System.AllowReboot = false
	cfg.System.SystemctlPath = ""
	return cfg
}

func printConfig(cfg config.Config) error {
	// The password hash is a secret-equivalent; never print it.
	cfg.HTTP.AdminPasswordHash = redact(cfg.HTTP.AdminPasswordHash)
	cfg.Controller.Token = redact(cfg.Controller.Token)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(cfg)
}

func redact(s string) string {
	if s == "" {
		return ""
	}
	return "(set)"
}

// hashPassword produces the value for http.admin_password_hash. Keeping this
// in the binary means provisioning never has to write a plaintext password
// anywhere, and no secret ends up in source control (SPEC §9).
func hashPassword(args []string) error {
	var password string
	switch len(args) {
	case 0:
		fmt.Fprint(os.Stderr, "Password: ")
		reader := bufio.NewReader(os.Stdin)
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return err
		}
		password = strings.TrimRight(line, "\r\n")
		fmt.Fprintln(os.Stderr)
	case 1:
		password = args[0]
	default:
		return errors.New("usage: phs-player hash-password [password]")
	}
	hash, err := auth.Hash(password)
	if err != nil {
		return err
	}
	fmt.Println(hash)
	return nil
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(level)); err != nil {
		lvl = slog.LevelInfo
	}
	// systemd captures stderr into the journal, so plain text with no
	// timestamp reads best there; the journal adds its own.
	handler := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: lvl,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && os.Getenv("INVOCATION_ID") != "" {
				return slog.Attr{} // running under systemd
			}
			return a
		},
	})
	return slog.New(handler)
}
