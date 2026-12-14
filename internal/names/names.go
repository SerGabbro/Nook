package names

import (
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Limits on names, in bytes of the NFC-normalized UTF-8 form.
const (
	MaxSegmentBytes = 255
	MaxPathBytes    = 4096
)

// NameError says why a file name or path was refused.
type NameError struct {
	Name   string
	Reason string
}

func (e *NameError) Error() string { return fmt.Sprintf("invalid name %q: %s", e.Name, e.Reason) }

// forbidden are the characters no segment may contain: path separators and
// the ones Windows cannot store. A name valid here is valid on Linux,
// Windows and macOS, which is what lets a folder sync between them.
const forbidden = `/\:*?"<>|`

// reserved are the Windows device names; they are refused with any
// extension ("NUL.txt") and in any letter case.
var reserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// ValidateName checks one path segment and returns its NFC-normalized form.
// The same function runs on the server and in the sync daemon.
func ValidateName(name string) (string, error) {
	bad := func(reason string) (string, error) { return "", &NameError{Name: name, Reason: reason} }
	if !utf8.ValidString(name) {
		return bad("not valid UTF-8")
	}
	// NFC first: macOS sends decomposed names, and "é" must be one name
	// whichever way it was typed.
	name = norm.NFC.String(name)
	switch name {
	case "":
		return bad("empty")
	case ".", "..":
		return bad("reserved name")
	}
	if len(name) > MaxSegmentBytes {
		return bad("too long")
	}
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			return bad("contains a control character")
		case strings.ContainsRune(forbidden, r):
			return bad(`contains one of / \ : * ? " < > |`)
		}
	}
	if last := name[len(name)-1]; last == ' ' || last == '.' {
		return bad("ends with a space or a dot")
	}
	base, _, _ := strings.Cut(name, ".")
	if reserved[strings.ToUpper(strings.TrimRight(base, " "))] {
		return bad("reserved name on Windows")
	}
	return name, nil
}

// SanitizeName turns any string into a valid segment, replacing what
// ValidateName would refuse with "_". It is for names chosen by strangers
// (uploads through a receive link), where refusing would only lose the file;
// names typed by the user are validated and refused instead, never changed.
func SanitizeName(name string) string {
	name = norm.NFC.String(strings.ToValidUTF8(name, "_"))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || strings.ContainsRune(forbidden, r) {
			return '_'
		}
		return r
	}, name)
	if len(name) > MaxSegmentBytes {
		// Keep the extension: it is what tells the owner what the file is.
		ext := ""
		if i := strings.LastIndexByte(name, '.'); i > 0 && len(name)-i <= 16 {
			ext = name[i:]
		}
		name = strings.ToValidUTF8(name[:MaxSegmentBytes-len(ext)], "") + ext
	}
	if trimmed := strings.TrimRight(name, " ."); trimmed != name {
		name = trimmed + "_"
	}
	if base, _, _ := strings.Cut(name, "."); reserved[strings.ToUpper(strings.TrimRight(base, " "))] {
		name = "_" + name
	}
	if clean, err := ValidateName(name); err == nil {
		return clean
	}
	return "file"
}

// CleanPath validates a volume-relative path ("Docs/a.txt"; "" is the root)
// and returns it with every segment NFC-normalized. There is no lenience:
// leading, trailing or doubled slashes are errors, not things to tidy up.
func CleanPath(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	parts := strings.Split(p, "/")
	for i, part := range parts {
		clean, err := ValidateName(part)
		if err != nil {
			return "", err
		}
		parts[i] = clean
	}
	out := strings.Join(parts, "/")
	if len(out) > MaxPathBytes {
		return "", &NameError{Name: p, Reason: "path too long"}
	}
	return out, nil
}

// Fold maps a clean path to the form used to detect names that differ only
// in letter case, which Windows and macOS would treat as the same file.
func Fold(p string) string {
	return norm.NFC.String(strings.ToLower(p))
}

// Split returns the directory and the last segment of a clean path.
func Split(p string) (dir, name string) {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i], p[i+1:]
	}
	return "", p
}

// Join appends a segment to a clean directory path.
func Join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// WithSuffix puts suffix at the end of the last segment of p, before its
// extension: "a/report.pdf" + " (1)" gives "a/report (1).pdf". A name that
// is all extension, such as ".profile", gets it at the end. The stem is
// shortened when needed so the segment stays within MaxSegmentBytes.
func WithSuffix(p, suffix string) string {
	dir, name := Split(p)
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	if room := MaxSegmentBytes - len(suffix) - len(ext); len(stem) > room {
		stem = strings.TrimRight(strings.ToValidUTF8(stem[:max(room, 0)], ""), " .")
	}
	return Join(dir, stem+suffix+ext)
}

// Within reports whether p is dir itself or lies underneath it.
func Within(p, dir string) bool {
	return dir == "" || p == dir || strings.HasPrefix(p, dir+"/")
}
