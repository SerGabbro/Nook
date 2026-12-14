package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unsafe"

	"nook/internal/audit"
	"nook/internal/auth"
	"nook/internal/config"
	"nook/internal/db"
)

const adminUsage = `usage:
  nookd admin create --username NAME [--admin]   create an account (asks for the password)
  nookd admin reset-password NAME                set a temporary password and sign the user out
  nookd admin list                               list accounts
  nookd admin backup FILE                        write a consistent copy of the database (safe while serving)

The data directory comes from NOOK_DATA_DIR (or --data-dir before the arguments above).`

// usageError prints the usage text; a type rather than errors.New because
// the text is a multi-line help message, not an error sentence.
type usageError struct{}

func (usageError) Error() string { return adminUsage }

var errUsage error = usageError{}

// admin implements `nookd admin …`: account management that works without
// the web UI. It is how the first administrator comes to exist, and the way
// back in when an admin forgets their password.
func admin(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) error {
	if len(args) == 0 {
		return errUsage
	}
	sub, args := args[0], args[1:]

	fs := flag.NewFlagSet("nookd admin "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataDir := fs.String("data-dir", "", "data directory (default: NOOK_DATA_DIR)")
	username := fs.String("username", "", "name of the new account")
	isAdmin := fs.Bool("admin", false, "make the new account an administrator")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%v\n%w", err, errUsage)
	}

	var cfgArgs []string
	if *dataDir != "" {
		cfgArgs = []string{"--data-dir", *dataDir}
	}
	cfg, err := config.Load(cfgArgs, getenv)
	if err != nil {
		return err
	}
	if err := cfg.CheckDataDir(); err != nil {
		return err
	}
	database, err := db.Open(ctx, filepath.Join(cfg.DataDir, "nook.db"), version)
	if err != nil {
		return err
	}
	defer database.Close()
	auditLog := audit.New(database, slog.New(slog.NewTextHandler(stderr, nil)))

	switch sub {
	case "create":
		if *username == "" || fs.NArg() != 0 {
			return errUsage
		}
		name, err := auth.NormalizeUsername(*username)
		if err != nil {
			return err
		}
		// Fail before asking for a password that could not be used anyway.
		if _, err := auth.UserByName(ctx, database, name); err == nil {
			return auth.ErrUserExists
		}
		password, err := readNewPassword(stdin, stderr)
		if err != nil {
			return err
		}
		// The operator chose this password themselves, so it is not temporary.
		if _, err := auth.CreateUser(ctx, database, name, password, *isAdmin, false); err != nil {
			return err
		}
		auditLog.Record(ctx, 0, "", "user_create", map[string]any{"username": name, "admin": *isAdmin, "via": "cli"})
		role := "user"
		if *isAdmin {
			role = "administrator"
		}
		fmt.Fprintf(stdout, "Created %s %q.\n", role, name)
		return nil

	case "reset-password":
		if fs.NArg() != 1 {
			return errUsage
		}
		u, err := auth.UserByName(ctx, database, fs.Arg(0))
		if err != nil {
			return fmt.Errorf("%w: %s", err, fs.Arg(0))
		}
		temp := auth.TemporaryPassword()
		if err := auth.SetPassword(ctx, database, u.ID, u.Username, temp, true, auth.ResetNotice); err != nil {
			return err
		}
		auditLog.Record(ctx, u.ID, "", "password_reset", map[string]any{"username": u.Username, "via": "cli"})
		fmt.Fprintf(stdout, "Temporary password for %q (shown only now):\n\n    %s\n\n", u.Username, temp)
		fmt.Fprintln(stdout, "All their browser sessions were signed out. They must choose a new password at the next login.")
		return nil

	case "backup":
		if fs.NArg() != 1 {
			return errUsage
		}
		if err := database.BackupTo(ctx, fs.Arg(0)); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Database copied to %s\n", fs.Arg(0))
		return nil

	case "list":
		if fs.NArg() != 0 {
			return errUsage
		}
		users, err := auth.ListUsers(ctx, database)
		if err != nil {
			return err
		}
		if len(users) == 0 {
			fmt.Fprintln(stdout, "No accounts yet. Create the first one with: nookd admin create --username NAME --admin")
			return nil
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "USERNAME\tROLE\tSTATUS\tCREATED")
		for _, u := range users {
			role, status := "user", "active"
			if u.IsAdmin {
				role = "admin"
			}
			switch {
			case u.Disabled:
				status = "disabled"
			case u.MustChangePassword:
				status = "temporary password"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", u.Username, role, status, time.Unix(u.CreatedAt, 0).UTC().Format("2006-01-02"))
		}
		return tw.Flush()
	}
	return fmt.Errorf("unknown admin command %q\n%w", sub, errUsage)
}

// readNewPassword asks for a password. On a terminal it is typed twice
// without echo; when stdin is a pipe (scripts, `docker exec` without -t) a
// single line is read instead.
func readNewPassword(stdin io.Reader, prompt io.Writer) (string, error) {
	f, isFile := stdin.(*os.File)
	if !isFile || !isTerminal(f.Fd()) {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && (err != io.EOF || line == "") {
			return "", errors.New("no password given on standard input")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	first, err := readHidden(f, prompt, fmt.Sprintf("Password (at least %d characters): ", auth.MinPasswordLen))
	if err != nil {
		return "", err
	}
	second, err := readHidden(f, prompt, "Repeat password: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", errors.New("the two passwords do not match")
	}
	return first, nil
}

// The terminal handling below is a few lines of termios instead of a
// dependency on golang.org/x/term (not on the allowlist). nookd only runs
// on Linux.

func getTermios(fd uintptr) (syscall.Termios, bool) {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCGETS, uintptr(unsafe.Pointer(&t)))
	return t, errno == 0
}

func setTermios(fd uintptr, t syscall.Termios) {
	syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCSETS, uintptr(unsafe.Pointer(&t)))
}

func isTerminal(fd uintptr) bool {
	_, ok := getTermios(fd)
	return ok
}

// readHidden reads one line from the terminal with echo switched off.
func readHidden(f *os.File, prompt io.Writer, label string) (string, error) {
	fmt.Fprint(prompt, label)
	old, _ := getTermios(f.Fd())
	quiet := old
	quiet.Lflag &^= syscall.ECHO
	setTermios(f.Fd(), quiet)

	// Ctrl-C must not leave the user's shell with echo disabled.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-sig:
			setTermios(f.Fd(), old)
			fmt.Fprintln(prompt)
			os.Exit(130)
		case <-done:
		}
	}()
	defer func() {
		close(done)
		signal.Stop(sig)
		setTermios(f.Fd(), old)
		fmt.Fprintln(prompt)
	}()

	// Byte by byte: a buffered reader would swallow the second prompt's input.
	var line []byte
	buf := make([]byte, 1)
	for {
		n, err := f.Read(buf)
		if n == 1 {
			if buf[0] == '\n' {
				break
			}
			line = append(line, buf[0])
		}
		if err != nil {
			if err == io.EOF && len(line) > 0 {
				break
			}
			return "", errors.New("could not read the password")
		}
	}
	return strings.TrimRight(string(line), "\r"), nil
}
