//go:build !linux && !windows

package agent

import "errors"

var errNoService = errors.New("starting automatically is not supported on this system; run: nook-sync run")

// InstallService is only implemented for Linux and Windows.
func InstallService() error { return errNoService }

// RemoveService is only implemented for Linux and Windows.
func RemoveService() error { return nil }

// ServiceState is only known on Linux and Windows.
func ServiceState() string { return "not installed" }

// OpenBrowser is only implemented for Linux and Windows.
func OpenBrowser(string) error { return errNoService }

// HideConsole is only needed on Windows.
func HideConsole() {}
