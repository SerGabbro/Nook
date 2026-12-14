package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// AppName is the product name shown to users. "Nook" is a working name:
// rename it here (and in web/src/lib/brand.ts) and nowhere else.
const AppName = "Nook"

// Config is the full server configuration. It is immutable after Load.
type Config struct {
	DataDir         string
	PrivateAddr     string
	AllowedNets     []netip.Prefix
	PrivateURL      string // no trailing slash; may be empty
	PublicAddr      string // empty = public listener disabled
	PublicURL       string // no trailing slash; may be empty
	TrustedProxies  []netip.Prefix
	TrashDays       int
	TransferMaxDays int
	MaxUploadBytes  int64
	LogLevel        slog.Level
}

// Load reads the configuration from getenv (NOOK_* variables) and args
// (flags, which override the environment) and validates everything that can
// be checked without touching the disk. Call CheckDataDir before serving.
func Load(args []string, getenv func(string) string) (*Config, error) {
	fs := flag.NewFlagSet("nookd", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	// str registers one setting: the env var provides the default, the flag overrides it.
	str := func(flagName, env, def, usage string) *string {
		if v := getenv(env); v != "" {
			def = v
		}
		return fs.String(flagName, def, usage+" (env "+env+")")
	}
	dataDir := str("data-dir", "NOOK_DATA_DIR", "/srv/nook", "data directory")
	privateAddr := str("private-addr", "NOOK_PRIVATE_ADDR", "0.0.0.0:8080", "private listener address")
	allowedNets := str("allowed-nets", "NOOK_ALLOWED_NETS", "100.64.0.0/10,fd7a:115c:a1e0::/48", "CIDRs allowed on the private listener")
	privateURL := str("private-url", "NOOK_PRIVATE_URL", "", "base URL of the private listener, e.g. http://pi:8080")
	publicAddr := str("public-addr", "NOOK_PUBLIC_ADDR", "", "public listener address (loopback only); empty = disabled")
	publicURL := str("public-url", "NOOK_PUBLIC_URL", "", "base URL of the public listener")
	trustedProxy := str("trusted-proxy", "NOOK_TRUSTED_PROXY", "", "CIDRs of trusted reverse proxies")
	trashDays := str("trash-days", "NOOK_TRASH_DAYS", "30", "days before trash is purged")
	transferMaxDays := str("transfer-max-days", "NOOK_TRANSFER_MAX_DAYS", "30", "maximum transfer lifetime in days")
	maxUpload := str("max-upload-bytes", "NOOK_MAX_UPLOAD_BYTES", "20GiB", "maximum size of one uploaded file")
	logLevel := str("log-level", "NOOK_LOG_LEVEL", "info", "debug, info, warn or error")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stderr)
			fs.PrintDefaults()
		}
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	c := &Config{DataDir: *dataDir, PrivateAddr: *privateAddr, PublicAddr: *publicAddr}
	var err error
	fail := func(name string, e error) (*Config, error) {
		return nil, fmt.Errorf("%s: %w", name, e)
	}

	if c.DataDir == "" {
		return fail("NOOK_DATA_DIR", errors.New("must not be empty"))
	}
	if _, _, err = net.SplitHostPort(c.PrivateAddr); err != nil {
		return fail("NOOK_PRIVATE_ADDR", err)
	}
	if c.AllowedNets, err = parsePrefixes(*allowedNets); err != nil {
		return fail("NOOK_ALLOWED_NETS", err)
	}
	if c.TrustedProxies, err = parsePrefixes(*trustedProxy); err != nil {
		return fail("NOOK_TRUSTED_PROXY", err)
	}
	if c.PrivateURL, err = parseBaseURL(*privateURL); err != nil {
		return fail("NOOK_PRIVATE_URL", err)
	}
	if c.PublicURL, err = parseBaseURL(*publicURL); err != nil {
		return fail("NOOK_PUBLIC_URL", err)
	}
	if c.PublicAddr != "" {
		// The public listener is only ever reached through a local proxy
		// (tailscale funnel/serve). Binding it to a routable address would
		// expose it without TLS, so refuse to start.
		host, _, err := net.SplitHostPort(c.PublicAddr)
		if err != nil {
			return fail("NOOK_PUBLIC_ADDR", err)
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.IsLoopback() {
			return fail("NOOK_PUBLIC_ADDR", fmt.Errorf("%q is not a loopback IP address (use e.g. 127.0.0.1:8081)", host))
		}
	}
	if c.TrashDays, err = parsePositiveInt(*trashDays); err != nil {
		return fail("NOOK_TRASH_DAYS", err)
	}
	if c.TransferMaxDays, err = parsePositiveInt(*transferMaxDays); err != nil {
		return fail("NOOK_TRANSFER_MAX_DAYS", err)
	}
	if c.MaxUploadBytes, err = ParseBytes(*maxUpload); err != nil {
		return fail("NOOK_MAX_UPLOAD_BYTES", err)
	}
	if c.MaxUploadBytes <= 0 {
		return fail("NOOK_MAX_UPLOAD_BYTES", errors.New("must be positive"))
	}
	if err = c.LogLevel.UnmarshalText([]byte(*logLevel)); err != nil {
		return fail("NOOK_LOG_LEVEL", err)
	}
	return c, nil
}

// CheckDataDir verifies that the data directory exists, belongs to the
// process user and is not accessible to anyone else (mode 0700).
func (c *Config) CheckDataDir() error {
	fi, err := os.Stat(c.DataDir)
	if err != nil {
		return fmt.Errorf("NOOK_DATA_DIR: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("NOOK_DATA_DIR: %s is not a directory", c.DataDir)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("NOOK_DATA_DIR: %s has mode %04o, want 0700 (chmod 700 %s)", c.DataDir, perm, c.DataDir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("NOOK_DATA_DIR: %s is owned by uid %d but nookd runs as uid %d", c.DataDir, st.Uid, os.Getuid())
	}
	return nil
}

func parsePrefixes(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q", part)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func parseBaseURL(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q must look like http://host:port", s)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", fmt.Errorf("%q must not contain a path, query or credentials", s)
	}
	return u.Scheme + "://" + u.Host, nil
}

func parsePositiveInt(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%q is not a positive integer", s)
	}
	return n, nil
}

// ParseBytes parses sizes such as "512", "16MiB" or "20GiB" (binary units).
func ParseBytes(s string) (int64, error) {
	units := []struct {
		suffix string
		shift  uint
	}{{"KiB", 10}, {"MiB", 20}, {"GiB", 30}, {"TiB", 40}, {"B", 0}, {"", 0}}
	s = strings.TrimSpace(s)
	for _, u := range units {
		num, ok := strings.CutSuffix(s, u.suffix)
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(num), 10, 64)
		if err != nil || n < 0 || n > (1<<62)>>u.shift {
			break
		}
		return n << u.shift, nil
	}
	return 0, fmt.Errorf("invalid size %q (examples: 1048576, 16MiB, 20GiB)", s)
}
