package agent

import (
	"os"
	"testing"
	"time"
)

func TestIgnore(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/.nookignore", []byte("# build output\nbuild/\n*.log\n/top-only.txt\ndocs/**/draft-*\nnode_modules\n[broken\n\n  spaced.txt  \n"), 0o644)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ig := loadIgnore(root)
	for _, tc := range []struct {
		path  string
		isDir bool
		want  bool
	}{
		// Built in.
		{".nook", true, true}, {".nook/tmp/abc", false, true}, {"sub/.nook", true, true},
		{".DS_Store", false, true}, {"a/b/Thumbs.db", false, true}, {"desktop.ini", false, true},
		{"~$report.docx", false, true}, {".~lock.sheet.ods#", false, true}, {"x.tmp", false, true}, {"deep/er/.file.swp", false, true},
		{".nookignore", false, false}, {"report.docx", false, false}, {"tmp", true, false}, {"nook", true, false},
		// From the file.
		{"build", true, true}, {"build/out.bin", false, true}, {"src/build", true, true}, {"build", false, false},
		{"app.log", false, true}, {"logs/app.log", false, true}, {"app.log.txt", false, false},
		{"top-only.txt", false, true}, {"sub/top-only.txt", false, false},
		{"docs/draft-1.md", false, true}, {"docs/a/b/draft-2.md", false, true}, {"other/draft-3.md", false, false}, {"docs/final.md", false, false},
		{"node_modules", true, true}, {"web/node_modules/x/y.js", false, true},
		{"spaced.txt", false, true},
		{"[broken", false, false}, // a malformed glob ignores nothing
	} {
		if got := ig.match(tc.path, tc.isDir); got != tc.want {
			t.Errorf("ignored(%q, dir=%v) = %v, want %v", tc.path, tc.isDir, got, tc.want)
		}
	}
}

// The folder name comes from the server; only a single plain name is used.
func TestValidLocalDir(t *testing.T) {
	for _, name := range []string{"Docs", "My Photos", "work-2026", "été"} {
		if err := validLocalDir(name); err != nil {
			t.Errorf("validLocalDir(%q) = %v, want accepted", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", "../x", "a/b", `a\b`, "/etc", `C:\Windows`, "C:", ".nook", ".NOOK", "CON", "x.", "a\x00b", "e\u0301"} {
		if err := validLocalDir(name); err == nil {
			t.Errorf("validLocalDir(%q) accepted", name)
		}
	}
}

func TestCleanServerURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://pi:8080": "http://pi:8080", "http://pi:8080/": "http://pi:8080", "pi:8080": "http://pi:8080",
		"https://pi.tail1234.ts.net": "https://pi.tail1234.ts.net", "100.64.0.5:8080": "http://100.64.0.5:8080",
	} {
		if got, err := CleanServerURL(in); err != nil || got != want {
			t.Errorf("CleanServerURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "ftp://pi", "http://", "http://pi:8080/some/path", "http://pi:8080/?x=1"} {
		if got, err := CleanServerURL(in); err == nil {
			t.Errorf("CleanServerURL(%q) = %q, want an error", in, got)
		}
	}
}

func TestConflictName(t *testing.T) {
	dir := t.TempDir()
	root, _ := os.OpenRoot(dir)
	defer root.Close()
	a := &Agent{settings: Settings{Name: "ann's laptop: 15\""}, now: func() time.Time { return time.Date(2026, 11, 11, 9, 5, 0, 0, time.UTC) }}
	f := &folderSync{a: a, dir: root, remote: map[string]item{}}
	for in, want := range map[string]string{
		"report.txt":        "report (conflict ann's laptop_ 15_ 2026-11-11 0905).txt",
		"Docs/a.b/notes":    "Docs/a.b/notes (conflict ann's laptop_ 15_ 2026-11-11 0905)",
		".profile":          ".profile (conflict ann's laptop_ 15_ 2026-11-11 0905)",
		"archive.tar.gz":    "archive.tar (conflict ann's laptop_ 15_ 2026-11-11 0905).gz",
		"Docs/über file.md": "Docs/über file (conflict ann's laptop_ 15_ 2026-11-11 0905).md",
	} {
		if got := f.conflictName(in); got != want {
			t.Errorf("conflictName(%q) = %q, want %q", in, got, want)
		}
	}
	// Taken on disk, and taken on the server: the next free one.
	os.WriteFile(dir+"/report (conflict ann's laptop_ 15_ 2026-11-11 0905).txt", nil, 0o644)
	f.remote["report (conflict ann's laptop_ 15_ 2026-11-11 0905 2).txt"] = item{}
	if got := f.conflictName("report.txt"); got != "report (conflict ann's laptop_ 15_ 2026-11-11 0905 3).txt" {
		t.Errorf("third conflict name = %q", got)
	}
	// A name already at the length limit still gives a valid one.
	long := f.conflictName(string(make([]byte, 0)) + stringsRepeat("x", 250) + ".txt")
	if len(long) > 255 || validLocalDir(long) != nil {
		t.Errorf("long conflict name: %d bytes, %q", len(long), long)
	}
}

func stringsRepeat(s string, n int) string {
	out := make([]byte, 0, len(s)*n)
	for range n {
		out = append(out, s...)
	}
	return string(out)
}
