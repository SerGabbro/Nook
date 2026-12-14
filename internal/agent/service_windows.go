package agent

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const taskName = "nook-sync"

func schtasks(args ...string) (string, error) {
	out, err := exec.Command("schtasks", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("schtasks %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// InstallService makes nook-sync start when the user logs on and starts it
// now: a Task Scheduler task that runs "<this program> run".
func InstallService() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// /F replaces a task left by an earlier "up"; /RL LIMITED: no elevation.
	if _, err := schtasks("/Create", "/TN", taskName, "/TR", `"`+exe+`" run`, "/SC", "ONLOGON", "/RL", "LIMITED", "/F"); err != nil {
		return err
	}
	schtasks("/End", "/TN", taskName) // an old instance with the old token, if any
	_, err = schtasks("/Run", "/TN", taskName)
	return err
}

// RemoveService stops the daemon and removes its task.
func RemoveService() error {
	if _, err := schtasks("/Query", "/TN", taskName); err != nil {
		return nil // not installed
	}
	schtasks("/End", "/TN", taskName)
	_, err := schtasks("/Delete", "/TN", taskName, "/F")
	return err
}

// ServiceState is "running", "stopped" or "not installed".
func ServiceState() string {
	out, err := schtasks("/Query", "/TN", taskName, "/FO", "LIST")
	if err != nil {
		return "not installed"
	}
	if strings.Contains(out, "Running") {
		return "running"
	}
	return "stopped"
}

// OpenBrowser shows url in the user's default browser.
func OpenBrowser(url string) error {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

// HideConsole hides the console window that Windows opens for a console
// program started by the Task Scheduler. `nook-sync run` calls it; the
// other commands are meant to be seen.
func HideConsole() {
	console := syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleWindow")
	show := syscall.NewLazyDLL("user32.dll").NewProc("ShowWindow")
	if hwnd, _, _ := console.Call(); hwnd != 0 {
		show.Call(hwnd, 0) // SW_HIDE
	}
}
