package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const unitName = "nook-sync.service"

func unitPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "systemd", "user", unitName), nil
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl --user %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return nil
}

// InstallService makes nook-sync start with the user's session and starts
// it now: a systemd user unit that runs "<this program> run".
func InstallService() error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("systemd is not available here; start it yourself with: nook-sync run")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	path, err := unitPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	unit := `[Unit]
Description=Nook folder sync
After=network-online.target

[Service]
ExecStart="` + strings.ReplaceAll(exe, `"`, `\"`) + `" run
Restart=on-failure
RestartSec=10
# Exit status 3 means "this device was disconnected": restarting cannot help.
RestartPreventExitStatus=3

[Install]
WantedBy=default.target
`
	if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	// restart, not start: after "down" and "up" the old process may still
	// be there with the old token.
	if err := systemctl("enable", unitName); err != nil {
		return err
	}
	return systemctl("restart", unitName)
}

// RemoveService stops the daemon and removes its unit.
func RemoveService() error {
	path, err := unitPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		systemctl("disable", "--now", unitName) // already stopped is fine
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		systemctl("daemon-reload")
		// A daemon that stopped because the device was disconnected leaves
		// the unit "failed"; without this it stays listed after its removal.
		systemctl("reset-failed", unitName)
	}
	return nil
}

// ServiceState is "running", "stopped" or "not installed".
func ServiceState() string {
	path, err := unitPath()
	if err != nil {
		return "unknown"
	}
	if _, err := os.Stat(path); err != nil {
		return "not installed"
	}
	if exec.Command("systemctl", "--user", "is-active", "--quiet", unitName).Run() == nil {
		return "running"
	}
	return "stopped"
}

// OpenBrowser shows url in the user's browser, if there is one.
func OpenBrowser(url string) error {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return errors.New("no graphical session")
	}
	return exec.Command("xdg-open", url).Start()
}

// HideConsole does nothing on Linux: a systemd unit has no window.
func HideConsole() {}
