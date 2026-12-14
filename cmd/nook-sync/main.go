// Command nook-sync keeps folders on this computer the same as folders on
// a Nook server. There is nothing to configure here: connect once with
// "nook-sync up <server>", then choose the folders on the server's Sync page.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"nook/internal/agent"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `nook-sync keeps folders on this computer in sync with a Nook server.

  nook-sync up <server address>   connect this computer (approve it in the browser)
        --root <folder>           where synced folders live (default: Nook in your home folder)
        --no-service              do not start automatically; run "nook-sync run" yourself
  nook-sync status                show what is being synced
  nook-sync down                  disconnect; the files stay on this computer
  nook-sync run                   sync until stopped (what the background service runs)
  nook-sync version
`

// exitDisconnected tells the service manager not to restart us.
const exitDisconnected = 3

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "up":
		err = up(ctx, os.Args[2:], os.Stdout)
	case "down":
		err = down(os.Stdout)
	case "status":
		err = status(os.Stdout)
	case "run":
		err = run(ctx)
	case "version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", os.Args[1], usage)
	}
	if errors.Is(err, agent.ErrNotConnected) {
		fmt.Fprintln(os.Stderr, "nook-sync:", err)
		os.Exit(exitDisconnected)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "nook-sync:", err)
		os.Exit(1)
	}
}

// upArgs reads "<server> [--root dir] [--no-service]" in any order.
func upArgs(args []string) (server, root string, service bool, err error) {
	service = true
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--no-service" || arg == "-no-service":
			service = false
		case arg == "--root" || arg == "-root":
			if i+1 >= len(args) {
				return "", "", false, errors.New("--root needs a folder")
			}
			i++
			root = args[i]
		case strings.HasPrefix(arg, "--root="):
			root = strings.TrimPrefix(arg, "--root=")
		case strings.HasPrefix(arg, "-"):
			return "", "", false, fmt.Errorf("unknown option %s", arg)
		case server == "":
			server = arg
		default:
			return "", "", false, fmt.Errorf("unexpected argument %q", arg)
		}
	}
	if server == "" {
		return "", "", false, errors.New("which server? For example: nook-sync up http://pi:8080")
	}
	return server, root, service, nil
}

func up(ctx context.Context, args []string, out io.Writer) error {
	server, root, service, err := upArgs(args)
	if err != nil {
		return err
	}
	if server, err = agent.CleanServerURL(server); err != nil {
		return err
	}
	dir, err := agent.DefaultConfigDir()
	if err != nil {
		return err
	}
	if old, err := agent.LoadSettings(dir); err == nil {
		return fmt.Errorf("this computer is already connected to %s as %q. Run \"nook-sync down\" first to connect it again", old.ServerURL, old.Name)
	}
	// The root is chosen here, on this computer, and never by the server:
	// it is the one place the daemon is allowed to touch.
	if root == "" {
		if root, err = agent.DefaultRoot(); err != nil {
			return err
		}
	}
	if root, err = filepath.Abs(root); err != nil {
		return err
	}

	settings, err := agent.Connect(ctx, server, root, version, nil, func(e agent.Enrollment) {
		fmt.Fprintf(out, "\nTo connect this device, open:\n\n    %s\n\nand check that the page shows this code:  %s\n\n", e.ApproveURL, e.Code)
		if agent.OpenBrowser(e.ApproveURL) == nil {
			fmt.Fprintln(out, "(Your browser should be opening it now.)")
		}
		fmt.Fprintln(out, "Waiting for you to confirm…")
	})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if err := agent.SaveSettings(dir, settings); err != nil {
		return err
	}
	fmt.Fprintf(out, "\nConnected as %q for %s.\nSynced folders will appear in %s\n", settings.Name, settings.User, root)
	if !service {
		fmt.Fprintln(out, "Not started in the background (--no-service). Start it with: nook-sync run")
	} else if err := agent.InstallService(); err != nil {
		fmt.Fprintf(out, "It could not be set up to start by itself (%v).\nStart it with: nook-sync run\n", err)
	} else {
		fmt.Fprintln(out, "It is running in the background and starts by itself when you log in.")
	}
	fmt.Fprintf(out, "Now choose what to sync: %s/sync\n", server)
	return nil
}

func down(out io.Writer) error {
	dir, err := agent.DefaultConfigDir()
	if err != nil {
		return err
	}
	settings, loadErr := agent.LoadSettings(dir)
	if err := agent.RemoveService(); err != nil {
		return fmt.Errorf("the background service could not be removed: %w", err)
	}
	if err := agent.Forget(dir); err != nil {
		return err
	}
	if loadErr != nil {
		fmt.Fprintln(out, "This computer was not connected.")
		return nil
	}
	fmt.Fprintf(out, "Disconnected from %s. Your files are still in %s\n", settings.ServerURL, settings.Root)
	fmt.Fprintf(out, "The server still lists this device until you remove it there: %s/sync\n", settings.ServerURL)
	return nil
}

func status(out io.Writer) error {
	dir, err := agent.DefaultConfigDir()
	if err != nil {
		return err
	}
	settings, err := agent.LoadSettings(dir)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Server:   %s\nDevice:   %s (%s)\nFolders:  %s\nService:  %s\n\n", settings.ServerURL, settings.Name, settings.User, settings.Root, agent.ServiceState())
	folders, err := agent.ReadStatus(dir)
	if err != nil {
		return err
	}
	if len(folders) == 0 {
		fmt.Fprintf(out, "Nothing is synced yet. Choose folders at %s/sync\n", settings.ServerURL)
		return nil
	}
	for _, f := range folders {
		line := "up to date"
		switch {
		case f.State == "paused":
			line = "paused"
		case f.State == "error":
			line = "problem: " + f.LastError
		case f.Pending > 0:
			line = fmt.Sprintf("syncing, %d left", f.Pending)
		case f.State == "":
			line = "waiting to start"
		}
		if f.State == "paused" && f.LastError != "" {
			line += ": " + f.LastError
		}
		if f.LastSyncAt > 0 {
			line += ", last synced " + time.Unix(f.LastSyncAt, 0).Format("2006-01-02 15:04")
		}
		fmt.Fprintf(out, "  %-24s %s\n", f.LocalDir, line)
	}
	return nil
}

func run(ctx context.Context) error {
	agent.HideConsole()
	dir, err := agent.DefaultConfigDir()
	if err != nil {
		return err
	}
	settings, err := agent.LoadSettings(dir)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	a, err := agent.Open(agent.Options{Settings: settings, ConfigDir: dir, Log: log})
	if err != nil {
		return err
	}
	defer a.Close()
	log.Info("nook-sync started", "version", version, "server", settings.ServerURL, "root", settings.Root)
	return a.Run(ctx)
}
