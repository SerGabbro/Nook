package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDefaults(t *testing.T) {
	c, err := Load(nil, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.DataDir != "/srv/nook" || c.PrivateAddr != "0.0.0.0:8080" || c.PublicAddr != "" {
		t.Errorf("unexpected defaults: %+v", c)
	}
	if len(c.AllowedNets) != 2 || c.AllowedNets[0].String() != "100.64.0.0/10" || c.AllowedNets[1].String() != "fd7a:115c:a1e0::/48" {
		t.Errorf("allowed nets = %v", c.AllowedNets)
	}
	if c.TrashDays != 30 || c.TransferMaxDays != 30 || c.MaxUploadBytes != 20<<30 || c.LogLevel != slog.LevelInfo {
		t.Errorf("unexpected defaults: %+v", c)
	}
}

func TestFlagOverridesEnv(t *testing.T) {
	c, err := Load([]string{"--trash-days", "7"}, env(map[string]string{
		"NOOK_TRASH_DAYS":  "3",
		"NOOK_PRIVATE_URL": "http://pi:8080/",
		"NOOK_PUBLIC_ADDR": "127.0.0.1:8081",
		"NOOK_LOG_LEVEL":   "debug",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.TrashDays != 7 || c.PrivateURL != "http://pi:8080" || c.PublicAddr != "127.0.0.1:8081" || c.LogLevel != slog.LevelDebug {
		t.Errorf("got %+v", c)
	}
}

func TestInvalid(t *testing.T) {
	cases := map[string]map[string]string{
		"NOOK_PUBLIC_ADDR":       {"NOOK_PUBLIC_ADDR": "0.0.0.0:8081"},
		"NOOK_PUBLIC_ADDR ":      {"NOOK_PUBLIC_ADDR": "100.100.1.1:8081"},
		"NOOK_PUBLIC_ADDR  ":     {"NOOK_PUBLIC_ADDR": ":8081"},
		"NOOK_ALLOWED_NETS":      {"NOOK_ALLOWED_NETS": "10.0.0.0/8,nope"},
		"NOOK_TRUSTED_PROXY":     {"NOOK_TRUSTED_PROXY": "127.0.0.1"},
		"NOOK_PRIVATE_URL":       {"NOOK_PRIVATE_URL": "pi:8080"},
		"NOOK_PUBLIC_URL":        {"NOOK_PUBLIC_URL": "https://x.ts.net/path"},
		"NOOK_TRASH_DAYS":        {"NOOK_TRASH_DAYS": "0"},
		"NOOK_TRANSFER_MAX_DAYS": {"NOOK_TRANSFER_MAX_DAYS": "x"},
		"NOOK_MAX_UPLOAD_BYTES":  {"NOOK_MAX_UPLOAD_BYTES": "20GB"},
		"NOOK_LOG_LEVEL":         {"NOOK_LOG_LEVEL": "loud"},
		"NOOK_PRIVATE_ADDR":      {"NOOK_PRIVATE_ADDR": "8080"},
	}
	for name, vars := range cases {
		_, err := Load(nil, env(vars))
		if err == nil || !strings.HasPrefix(err.Error(), strings.TrimSpace(name)+":") {
			t.Errorf("%v: got error %v, want one naming %s", vars, err, strings.TrimSpace(name))
		}
	}
	if _, err := Load([]string{"extra"}, env(nil)); err == nil {
		t.Error("positional argument accepted")
	}
}

func TestParseBytes(t *testing.T) {
	good := map[string]int64{"0": 0, "512": 512, "512B": 512, "1KiB": 1024, "16MiB": 16 << 20, "20GiB": 20 << 30, " 2 TiB ": 2 << 40}
	for in, want := range good {
		if got, err := ParseBytes(in); err != nil || got != want {
			t.Errorf("ParseBytes(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "GiB", "-1", "1.5GiB", "1GB", "9999999999TiB", "abc"} {
		if _, err := ParseBytes(in); err == nil {
			t.Errorf("ParseBytes(%q) accepted", in)
		}
	}
}

func TestCheckDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	c := &Config{DataDir: dir}
	if err := c.CheckDataDir(); err == nil {
		t.Error("missing dir accepted")
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.CheckDataDir(); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Errorf("mode 0755 accepted: %v", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := c.CheckDataDir(); err != nil {
		t.Errorf("valid dir rejected: %v", err)
	}
}
