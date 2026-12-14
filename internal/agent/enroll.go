package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"
)

// CleanServerURL checks the address given to `nook-sync up` and returns it
// without a trailing slash.
func CleanServerURL(raw string) (string, error) {
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw // "pi:8080" is what people type
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return "", fmt.Errorf("%q is not a server address; it looks like http://pi:8080", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// Connect enrolls this device: it asks the server, calls show with the code
// and the page where the user approves it, and waits until they do. It
// returns the settings to save. Nothing is written by Connect itself.
func Connect(ctx context.Context, serverURL, root, version string, hc *http.Client, show func(Enrollment)) (Settings, error) {
	name, err := os.Hostname()
	if err != nil || name == "" {
		name = "computer"
	}
	c := NewClient(serverURL, "", hc)
	e, err := c.Enroll(ctx, name, runtime.GOOS, version)
	if err != nil {
		return Settings{}, fmt.Errorf("cannot reach %s: %w", serverURL, err)
	}
	show(e)
	interval := time.Duration(max(e.Interval, 1)) * time.Second
	deadline := time.Now().Add(time.Duration(e.ExpiresIn) * time.Second)
	for {
		select {
		case <-ctx.Done():
			return Settings{}, ctx.Err()
		case <-time.After(interval):
		}
		res, err := c.EnrollPoll(ctx, e)
		var api *APIError
		switch {
		case errors.As(err, &api) && api.Status == http.StatusNotFound:
			return Settings{}, errors.New("the request was cancelled or has expired; run nook-sync up again")
		case err != nil && time.Now().After(deadline):
			return Settings{}, fmt.Errorf("gave up waiting for the approval: %w", err)
		case err != nil:
			continue // a hiccup: keep asking until the code expires
		case res.Status == "approved":
			return Settings{ServerURL: serverURL, Token: res.Token, Root: root, DeviceID: res.DeviceID, Name: res.Name, User: res.User}, nil
		}
	}
}
