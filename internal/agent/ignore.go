package agent

import (
	"bufio"
	"io"
	"os"
	"path"
	"strings"
)

// builtinIgnores are never synced: the daemon's own directory, and files
// that programs and operating systems scatter around and nobody wants on
// another computer.
var builtinIgnores = []string{".nook/", ".DS_Store", "Thumbs.db", "desktop.ini", "~$*", ".~lock.*", "*.tmp", "*.swp"}

// ignoreFile is the optional per-folder list: one glob per line, "#" for
// comments. It is itself synced, so every device follows the same rules.
const ignoreFile = ".nookignore"

type pattern struct {
	segs    []string // the glob, split at "/"
	dirOnly bool     // written with a trailing "/": matches folders only
	anyDir  bool     // written without any "/": matches a name in any folder
}

// ignore decides which paths the daemon leaves alone, on both sides.
type ignore struct{ patterns []pattern }

func parsePattern(line string) (pattern, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return pattern{}, false
	}
	p := pattern{}
	if strings.HasSuffix(line, "/") {
		p.dirOnly = true
		line = strings.TrimRight(line, "/")
	}
	p.anyDir = !strings.Contains(line, "/")
	line = strings.TrimLeft(line, "/")
	if line == "" {
		return pattern{}, false
	}
	p.segs = strings.Split(line, "/")
	for _, s := range p.segs {
		if s == "**" {
			continue
		}
		if _, err := path.Match(s, ""); err != nil {
			return pattern{}, false // a malformed glob ignores nothing rather than everything
		}
	}
	return p, true
}

// loadIgnore reads the built-in rules and the folder's .nookignore, if any.
func loadIgnore(dir *os.Root) *ignore {
	ig := &ignore{}
	for _, line := range builtinIgnores {
		if p, ok := parsePattern(line); ok {
			ig.patterns = append(ig.patterns, p)
		}
	}
	f, err := dir.Open(ignoreFile)
	if err != nil {
		return ig
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return ig
	}
	sc := bufio.NewScanner(io.LimitReader(f, 64<<10))
	for sc.Scan() {
		if p, ok := parsePattern(sc.Text()); ok {
			ig.patterns = append(ig.patterns, p)
		}
	}
	return ig
}

// matchSegs matches a glob against a path, segment by segment; "**" stands
// for any number of segments, including none.
func matchSegs(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(segs); i++ {
			if matchSegs(pat[1:], segs[i:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	if ok, _ := path.Match(pat[0], segs[0]); !ok {
		return false
	}
	return matchSegs(pat[1:], segs[1:])
}

func (p pattern) matches(segs []string, isDir bool) bool {
	if p.dirOnly && !isDir {
		return false
	}
	if p.anyDir {
		ok, _ := path.Match(p.segs[0], segs[len(segs)-1])
		return ok
	}
	return matchSegs(p.segs, segs)
}

// match reports whether rel is ignored: itself, or because a folder above
// it is.
func (ig *ignore) match(rel string, isDir bool) bool {
	segs := strings.Split(rel, "/")
	for i := range segs {
		prefix, prefixIsDir := segs[:i+1], isDir || i < len(segs)-1
		for _, p := range ig.patterns {
			if p.matches(prefix, prefixIsDir) {
				return true
			}
		}
	}
	return false
}
