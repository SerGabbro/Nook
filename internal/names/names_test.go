package names

import (
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

func TestValidateName(t *testing.T) {
	good := []string{"a", "report.pdf", "My Photos", ".hidden", "..hidden", "a.b.c", "日本語.txt", "émile", "file (1).txt",
		"COM", "COM10", "CONSOLE", "LPT0", "nul-ish", " leading space", "tab-less", strings.Repeat("a", 255),
		strings.Repeat("é", 127), "name with 'quotes' & ampersand", "100%", "under_score", "semi;colon", "[brackets]", "~tilde", "#hash"}
	for _, name := range good {
		if got, err := ValidateName(name); err != nil || got != name {
			t.Errorf("ValidateName(%q) = %q, %v; want accepted unchanged", name, got, err)
		}
	}
	bad := []string{"", ".", "..", "a/b", `a\b`, "a:b", "a*b", "a?b", `a"b`, "a<b", "a>b", "a|b",
		"nul\x00byte", "new\nline", "tab\there", "bell\a", "del\x7f", "c1\u0085control",
		"trailing space ", "trailing dot.", "dots...", " ",
		"CON", "con", "Con", "PRN", "AUX", "NUL", "nul", "COM1", "com9", "LPT1", "lpt9",
		"CON.txt", "nul.tar.gz", "Aux.", "COM1 .txt", "LPT5.x",
		strings.Repeat("a", 256), strings.Repeat("é", 128), "bad\xffutf8", "\xc3\x28"}
	for _, name := range bad {
		if got, err := ValidateName(name); err == nil {
			t.Errorf("ValidateName(%q) accepted as %q", name, got)
		}
	}
}

func TestValidateNameNormalizesToNFC(t *testing.T) {
	decomposed := "e\u0301cole.txt" // "e" + combining acute, as macOS sends it
	got, err := ValidateName(decomposed)
	if err != nil || got != "école.txt" || got == decomposed {
		t.Errorf("got %q, %v; want the composed form", got, err)
	}
	// 255 bytes are counted after normalization.
	if _, err := ValidateName(strings.Repeat("e\u0301", 127)); err != nil {
		t.Errorf("127 decomposed é (254 bytes composed) rejected: %v", err)
	}
}

func TestCleanPath(t *testing.T) {
	good := map[string]string{"": "", "a": "a", "a/b/c.txt": "a/b/c.txt", "Docs/e\u0301.txt": "Docs/é.txt", ".config/x": ".config/x"}
	for in, want := range good {
		if got, err := CleanPath(in); err != nil || got != want {
			t.Errorf("CleanPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{"/", "/a", "a/", "a//b", "..", "../x", "a/../b", "a/./b", "./a", "a/..", `a\..\b`, "a/b\x00", "a/CON/b",
		"C:/x", "a/ /b", "a/b.", strings.Repeat("abcdefgh/", 600) + "x"}
	for _, in := range bad {
		if got, err := CleanPath(in); err == nil {
			t.Errorf("CleanPath(%q) accepted as %q", in, got)
		}
	}
	long := strings.TrimSuffix(strings.Repeat("abcdefg/", 512), "/") // 4095 bytes
	if _, err := CleanPath(long); err != nil {
		t.Errorf("4095-byte path rejected: %v", err)
	}
}

func TestPathHelpers(t *testing.T) {
	if Fold("Docs/ÉCOLE.TXT") != Fold("docs/école.txt") {
		t.Error("Fold is not case-insensitive for non-ASCII letters")
	}
	if Fold("a/b") == Fold("a/c") {
		t.Error("Fold collapses different names")
	}
	if d, n := Split("a/b/c"); d != "a/b" || n != "c" {
		t.Errorf("Split = %q, %q", d, n)
	}
	if d, n := Split("c"); d != "" || n != "c" {
		t.Errorf("Split = %q, %q", d, n)
	}
	if Join("", "x") != "x" || Join("a", "x") != "a/x" {
		t.Error("Join")
	}
	for _, c := range []struct {
		p, dir string
		want   bool
	}{{"a/b", "a", true}, {"a", "a", true}, {"ab", "a", false}, {"a", "a/b", false}, {"x", "", true}} {
		if Within(c.p, c.dir) != c.want {
			t.Errorf("Within(%q, %q) != %v", c.p, c.dir, c.want)
		}
	}
}

// Whatever the input, an accepted name upholds every rule and validating it
// again changes nothing.
func FuzzValidateName(f *testing.F) {
	for _, s := range []string{"a", "..", "CON.txt", "e\u0301", "a/b", "x ", "\x00", "nul", "COM1", strings.Repeat("a", 300), "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out, err := ValidateName(in)
		if err != nil {
			return
		}
		if out == "" || out == "." || out == ".." || len(out) > MaxSegmentBytes {
			t.Fatalf("accepted %q as %q", in, out)
		}
		if !utf8.ValidString(out) || !norm.NFC.IsNormalString(out) {
			t.Fatalf("%q → %q is not NFC UTF-8", in, out)
		}
		if strings.ContainsAny(out, forbidden) || strings.HasSuffix(out, " ") || strings.HasSuffix(out, ".") {
			t.Fatalf("%q → %q contains a forbidden character or ending", in, out)
		}
		for _, r := range out {
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
				t.Fatalf("%q → %q contains control character %U", in, out, r)
			}
		}
		if again, err := ValidateName(out); err != nil || again != out {
			t.Fatalf("not idempotent: %q → %q → %q (%v)", in, out, again, err)
		}
	})
}

// An accepted path never contains a way out of the volume.
func FuzzCleanPath(f *testing.F) {
	for _, s := range []string{"a/b", "../x", "a/../../b", "/etc/passwd", "a//b", `a\..\b`, "a/./b", "C:/x", "a/b/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out, err := CleanPath(in)
		if err != nil {
			return
		}
		if len(out) > MaxPathBytes || strings.HasPrefix(out, "/") || strings.HasSuffix(out, "/") || strings.Contains(out, `\`) {
			t.Fatalf("accepted %q as %q", in, out)
		}
		if out == "" {
			if in != "" {
				t.Fatalf("%q collapsed to the root", in)
			}
			return
		}
		for _, seg := range strings.Split(out, "/") {
			if seg == "" || seg == "." || seg == ".." {
				t.Fatalf("%q → %q has segment %q", in, out, seg)
			}
		}
		if again, err := CleanPath(out); err != nil || again != out {
			t.Fatalf("not idempotent: %q → %q → %q (%v)", in, out, again, err)
		}
	})
}

// Whatever a stranger calls their file, SanitizeName returns a name that
// ValidateName accepts, and leaves good names alone.
func TestSanitizeName(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf":       "report.pdf",
		"a<b>c:d.txt":      "a_b_c_d.txt",
		"what?.jpg":        "what_.jpg",
		"tab\there":        "tab_here",
		"trailing dot.":    "trailing dot_",
		"trailing space  ": "trailing space_",
		"...":              "_",
		"":                 "file",
		"..":               "_",
		".":                "_",
		"NUL":              "_NUL",
		"con.txt":          "_con.txt",
		"bad\xffutf8":      "bad_utf8",
		"é.txt":           "é.txt",
		"a/b\\c":           "a_b_c",
	} {
		got := SanitizeName(in)
		if got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", in, got, want)
		}
		if _, err := ValidateName(got); err != nil {
			t.Errorf("SanitizeName(%q) = %q, which is not valid: %v", in, got, err)
		}
	}
	long := SanitizeName(strings.Repeat("é", 200) + ".tar.gz")
	if len(long) > MaxSegmentBytes || !strings.HasSuffix(long, ".gz") {
		t.Errorf("long name: %d bytes, %q", len(long), long[len(long)-10:])
	}
}

func FuzzSanitizeName(f *testing.F) {
	for _, s := range []string{"", ".", "..", "a/b", "CON", "x.", strings.Repeat("a", 300), "\x00\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := SanitizeName(s)
		if clean, err := ValidateName(out); err != nil || clean != out {
			t.Fatalf("SanitizeName(%q) = %q: %v", s, out, err)
		}
	})
}

func TestWithSuffix(t *testing.T) {
	long := strings.Repeat("x", 250) + ".pdf"
	cases := []struct{ in, suffix, want string }{
		{"report.pdf", " (1)", "report (1).pdf"},
		{"a/b/report.tar.gz", " (2)", "a/b/report.tar (2).gz"},
		{".profile", " (1)", ".profile (1)"},
		{"notes", " (restored)", "notes (restored)"},
		{long, " (1)", strings.Repeat("x", 247) + " (1).pdf"},
	}
	for _, c := range cases {
		got := WithSuffix(c.in, c.suffix)
		if got != c.want {
			t.Errorf("WithSuffix(%q, %q) = %q, want %q", c.in, c.suffix, got, c.want)
		}
		if _, name := Split(got); len(name) > MaxSegmentBytes {
			t.Errorf("WithSuffix(%q) is %d bytes long", c.in, len(name))
		}
	}
}
