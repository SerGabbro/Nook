// Command nookd is the Nook server.
//
//	nookd serve          run the server (default)
//	nookd healthcheck    exit 0 if the local server answers /healthz
//	nookd admin ...      manage accounts from the command line
//	nookd version        print the version
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"nook/internal/config"
	"nook/internal/db"
	"nook/internal/server"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(args)
	case "healthcheck":
		err = healthcheck(args)
	case "admin":
		err = admin(context.Background(), args, os.Stdin, os.Stdout, os.Stderr, os.Getenv)
	case "version":
		fmt.Println(version)
	default:
		err = fmt.Errorf("unknown command %q (commands: serve, healthcheck, admin, version)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "nookd:", err)
		os.Exit(1)
	}
}

func serve(args []string) error {
	cfg, err := config.Load(args, os.Getenv)
	if err != nil {
		return err
	}
	if err := cfg.CheckDataDir(); err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(ctx, filepath.Join(cfg.DataDir, "nook.db"), version)
	if err != nil {
		return err
	}
	defer database.Close()

	log.Info("starting", "app", config.AppName, "version", version, "data_dir", cfg.DataDir,
		"public_listener", cfg.PublicAddr != "")
	app, err := server.New(cfg, database, log, version)
	if err != nil {
		return err
	}
	defer app.Close()
	return app.Run(ctx)
}

// healthcheck is what the Docker HEALTHCHECK runs: the distroless image has
// no curl, so the binary probes itself over loopback.
func healthcheck(args []string) error {
	cfg, err := config.Load(args, os.Getenv)
	if err != nil {
		return err
	}
	_, port, err := net.SplitHostPort(cfg.PrivateAddr)
	if err != nil {
		return err
	}
	return probe("http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz")
}

func probe(url string) error {
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check failed: %s", resp.Status)
	}
	return nil
}
