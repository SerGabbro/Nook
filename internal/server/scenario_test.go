package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nook/internal/agent"
	"nook/internal/config"
	"nook/internal/db"
)

// The sync scenario suite: a real server and real
// daemons in one process, talking HTTP over loopback, stepped by hand with
// SyncOnce so every interleaving is chosen, not hoped for. These are the
// tests that stand between a bug and somebody's files.

var scenarioNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

// peer is one computer running nook-sync.
type peer struct {
	t    *testing.T
	a    *agent.Agent
	dev  *device // the same device, for adding folders from the "browser"
	root string
	tick int64 // makes every write get its own, later, modification time
}

func serve(t *testing.T, a *App) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(a.PrivateHandler())
	t.Cleanup(srv.Close)
	return srv
}

func newPeerWith(t *testing.T, a *App, srv *httptest.Server, owner *client, name string, hc *http.Client) *peer {
	t.Helper()
	d := connect(t, a, owner, name)
	p := &peer{t: t, dev: d, root: filepath.Join(t.TempDir(), "Nook")}
	ag, err := agent.Open(agent.Options{
		Settings:  agent.Settings{ServerURL: srv.URL, Token: d.token, Root: p.root, Name: name},
		ConfigDir: t.TempDir(), HTTP: hc, Now: func() time.Time { return scenarioNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.Close() })
	p.a = ag
	return p
}

func newPeer(t *testing.T, a *App, srv *httptest.Server, owner *client, name string) *peer {
	return newPeerWith(t, a, srv, owner, name, nil)
}

func (p *peer) sync() {
	p.t.Helper()
	if err := p.a.SyncOnce(context.Background()); err != nil {
		p.t.Fatalf("sync: %v", err)
	}
}

// settle syncs the peers in turn until nothing can still be moving.
func settle(peers ...*peer) {
	for range 3 {
		for _, p := range peers {
			p.t.Helper()
			p.sync()
		}
	}
}

func (p *peer) path(rel string) string { return filepath.Join(p.root, filepath.FromSlash(rel)) }

func (p *peer) write(rel, content string) {
	p.t.Helper()
	full := p.path(rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		p.t.Fatal(err)
	}
	p.tick++
	when := scenarioNow.Add(time.Duration(p.tick) * time.Second)
	os.Chtimes(full, when, when)
}

func (p *peer) mkdir(rel string) {
	p.t.Helper()
	if err := os.MkdirAll(p.path(rel), 0o755); err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) remove(rel string) {
	p.t.Helper()
	if err := os.RemoveAll(p.path(rel)); err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) read(rel string) string {
	b, err := os.ReadFile(p.path(rel))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

// tree lists a synced folder: "a.txt=content dir/ dir/b.txt=content".
func (p *peer) tree(local string) string {
	p.t.Helper()
	base := p.path(local)
	var out []string
	filepath.WalkDir(base, func(full string, d fs.DirEntry, err error) error {
		if err != nil || full == base {
			return nil
		}
		rel := filepath.ToSlash(strings.TrimPrefix(full, base+string(filepath.Separator)))
		if d.IsDir() {
			out = append(out, rel+"/")
		} else {
			b, _ := os.ReadFile(full)
			out = append(out, rel+"="+string(b))
		}
		return nil
	})
	sort.Strings(out)
	return strings.Join(out, " ")
}

// status is the folder's status after the last sync.
func (p *peer) status(folder int64) agent.FolderStatus {
	for _, st := range p.a.Statuses() {
		if st.ID == folder {
			return st
		}
	}
	return agent.FolderStatus{}
}

// serverTree lists a folder of a volume the same way, through the web API.
func (c *client) serverTree(vol, dir string) string {
	c.t.Helper()
	var out []string
	var walk func(d string)
	walk = func(d string) {
		l, code := c.list(vol, d)
		if code != 200 {
			c.t.Fatalf("list %q = %d", d, code)
		}
		for _, e := range l.Entries {
			rel := strings.TrimPrefix(e.Path, dir+"/")
			if e.IsDir {
				out = append(out, rel+"/")
				walk(e.Path)
			} else {
				out = append(out, rel+"="+c.download(vol, e.Path).Body.String())
			}
		}
	}
	walk(dir)
	sort.Strings(out)
	return strings.Join(out, " ")
}

// world is the usual setup: ann, a folder "Docs" on the server, two of her
// computers syncing it as "Docs".
type world struct {
	app          *App
	srv          *httptest.Server
	ann          *client
	laptop, desk *peer
	fl, fd       int64 // the folder's ID on each device
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{app: newTestApp(t)}
	mustCreateUser(t, w.app, "ann", false, false)
	w.ann = loggedIn(t, w.app, "ann")
	w.srv = serve(t, w.app)
	w.ann.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "Docs"})
	w.laptop, w.desk = newPeer(t, w.app, w.srv, w.ann, "laptop"), newPeer(t, w.app, w.srv, w.ann, "desk")
	w.fl, w.fd = w.ann.mapFolder(w.laptop.dev, "me", "Docs", "Docs"), w.ann.mapFolder(w.desk.dev, "me", "Docs", "Docs")
	return w
}

// same checks that both computers and the server hold exactly want.
func (w *world) same(t *testing.T, when, want string) {
	t.Helper()
	for name, got := range map[string]string{"laptop": w.laptop.tree("Docs"), "desk": w.desk.tree("Docs"), "server": w.ann.serverTree("me", "Docs")} {
		if got != want {
			t.Errorf("%s: %s has\n   %s\nwant\n   %s", when, name, got, want)
		}
	}
}

func TestScenarioPropagation(t *testing.T) {
	w := newWorld(t)
	ann, laptop, desk := w.ann, w.laptop, w.desk

	// Create: on a device, in the browser, on the other device.
	laptop.write("Docs/notes.txt", "from the laptop")
	laptop.write("Docs/Work/2026/plan.md", "the plan")
	laptop.write("Docs/empty.bin", "")
	laptop.mkdir("Docs/Empty folder")
	ann.mustUpload("me", "Docs/from-web.txt", "from the web")
	desk.write("Docs/Photos/a.jpg", "JPEG")
	settle(laptop, desk)
	w.same(t, "after creating", "Empty folder/ Photos/ Photos/a.jpg=JPEG Work/ Work/2026/ Work/2026/plan.md=the plan empty.bin= from-web.txt=from the web notes.txt=from the laptop")
	if st := laptop.status(w.fl); st.State != "idle" || st.Pending != 0 || st.LastError != "" {
		t.Errorf("laptop status = %+v", st)
	}
	// The file's own time travels with it.
	if a, b := mtimeOf(t, laptop.path("Docs/notes.txt")), mtimeOf(t, desk.path("Docs/notes.txt")); !a.Equal(b) {
		t.Errorf("mtime on the laptop %v, on the desk %v", a, b)
	}

	// Modify: each place changes a different file.
	laptop.write("Docs/notes.txt", "edited on the laptop")
	desk.write("Docs/Work/2026/plan.md", "edited on the desk")
	ann.upload("me", "Docs/from-web.txt", "edited on the web", true)
	settle(laptop, desk)
	w.same(t, "after editing", "Empty folder/ Photos/ Photos/a.jpg=JPEG Work/ Work/2026/ Work/2026/plan.md=edited on the desk empty.bin= from-web.txt=edited on the web notes.txt=edited on the laptop")

	// Rename (a delete and an add, as far as sync knows) and a folder move.
	os.Rename(laptop.path("Docs/notes.txt"), laptop.path("Docs/renamed.txt"))
	os.Rename(desk.path("Docs/Photos"), desk.path("Docs/Pictures"))
	settle(laptop, desk)
	w.same(t, "after renaming", "Empty folder/ Pictures/ Pictures/a.jpg=JPEG Work/ Work/2026/ Work/2026/plan.md=edited on the desk empty.bin= from-web.txt=edited on the web renamed.txt=edited on the laptop")

	// Delete: a file on a device, a folder with content on the other, a file on the web.
	laptop.remove("Docs/renamed.txt")
	desk.remove("Docs/Work")
	desk.remove("Docs/Empty folder")
	ann.del("me", "Docs/from-web.txt")
	settle(laptop, desk)
	w.same(t, "after deleting", "Pictures/ Pictures/a.jpg=JPEG empty.bin=")

	// What devices deleted is in the server's trash, under their names.
	by := map[string]string{}
	for _, it := range ann.trash("me").Items {
		by[it.OriginalPath] = fmt.Sprintf("%s device=%v", it.DeletedBy, it.ByDevice)
	}
	for path, want := range map[string]string{
		"Docs/renamed.txt": "laptop device=true", "Docs/notes.txt": "laptop device=true", "Docs/Work/2026/plan.md": "desk device=true",
		"Docs/from-web.txt": "ann device=false",
	} {
		if by[path] != want {
			t.Errorf("trash: %s deleted by %q, want %q (all: %v)", path, by[path], want, by)
		}
	}
	// And comes back everywhere when restored.
	if r := ann.restore("me", ann.trashID("me", "Docs/renamed.txt")); r.Code != 200 {
		t.Fatalf("restore = %d", r.Code)
	}
	settle(laptop, desk)
	w.same(t, "after restoring from the trash", "Pictures/ Pictures/a.jpg=JPEG empty.bin= renamed.txt=edited on the laptop")

	// A cycle with nothing to do moves nothing.
	before := count(t, w.app, "SELECT COALESCE(max(seq), 0) FROM volumes")
	settle(laptop, desk)
	if after := count(t, w.app, "SELECT COALESCE(max(seq), 0) FROM volumes"); after != before {
		t.Errorf("idle cycles changed the server (seq %d → %d)", before, after)
	}
	if n := count(t, w.app, "SELECT count(*) FROM uploads"); n != 0 {
		t.Errorf("%d upload sessions left behind", n)
	}
	leftovers, _ := os.ReadDir(laptop.path(".nook/tmp"))
	if len(leftovers) != 0 {
		t.Errorf("%d temp files left on the laptop", len(leftovers))
	}
}

func mtimeOf(t *testing.T, path string) time.Time {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

func TestScenarioConflicts(t *testing.T) {
	w := newWorld(t)
	ann, laptop, desk := w.ann, w.laptop, w.desk
	const copyOf = " (conflict desk 2026-11-11 1200)"
	for _, name := range []string{"one", "two", "three", "gone", "back"} {
		laptop.write("Docs/"+name+".txt", "original "+name)
	}
	settle(laptop, desk)

	// Edit-edit, three times over. The laptop syncs first, so its version
	// becomes the server's; the desk's becomes the conflict copy.
	for _, name := range []string{"one", "two", "three"} {
		laptop.write("Docs/"+name+".txt", "laptop's "+name)
		desk.write("Docs/"+name+".txt", "desk's "+name)
	}
	// Edit-delete and delete-edit: the edit wins both times.
	laptop.write("Docs/gone.txt", "edited while the desk deleted it")
	desk.remove("Docs/gone.txt")
	laptop.remove("Docs/back.txt")
	desk.write("Docs/back.txt", "edited while the laptop deleted it")
	laptop.sync()
	settle(desk, laptop)
	w.same(t, "after the conflicts", strings.Join([]string{
		"back.txt=edited while the laptop deleted it", "gone.txt=edited while the desk deleted it",
		"one" + copyOf + ".txt=desk's one", "one.txt=laptop's one",
		"three" + copyOf + ".txt=desk's three", "three.txt=laptop's three",
		"two" + copyOf + ".txt=desk's two", "two.txt=laptop's two",
	}, " "))

	// The Sync page lists the three, with the device that lost.
	var open struct {
		Conflicts []struct {
			ID                         int64
			Path, ConflictPath, Device string
		}
	}
	ann.do("GET", "/api/sync/conflicts", nil).decode(t, &open)
	ids := map[string]int64{}
	for _, c := range open.Conflicts {
		ids[c.Path] = c.ID
		if c.Device != "desk" || !strings.Contains(c.ConflictPath, copyOf) {
			t.Errorf("conflict = %+v", c)
		}
	}
	if len(ids) != 3 {
		t.Fatalf("open conflicts = %+v, want one, two and three", open.Conflicts)
	}
	// Each resolution, done in the browser, reaches both computers.
	for path, keep := range map[string]string{"Docs/one.txt": "server", "Docs/two.txt": "device", "Docs/three.txt": "both"} {
		if r := ann.do("POST", fmt.Sprintf("/api/sync/conflicts/%d/resolve", ids[path]), map[string]string{"keep": keep}); r.Code != 204 {
			t.Fatalf("resolve %s with %s = %d %s", path, keep, r.Code, r.Body)
		}
	}
	settle(laptop, desk)
	w.same(t, "after resolving", strings.Join([]string{
		"back.txt=edited while the laptop deleted it", "gone.txt=edited while the desk deleted it",
		"one.txt=laptop's one",
		"three" + copyOf + ".txt=desk's three", "three.txt=laptop's three",
		"two.txt=desk's two",
	}, " "))
	// Nothing was erased along the way: the versions not kept are in the trash.
	trashed := map[string]bool{}
	for _, it := range ann.trash("me").Items {
		trashed[it.OriginalPath] = true
	}
	for _, path := range []string{"Docs/one" + copyOf + ".txt", "Docs/two.txt"} {
		if !trashed[path] {
			t.Errorf("%s is not in the trash", path)
		}
	}

	// The same edit made on both sides is not a conflict.
	laptop.write("Docs/one.txt", "the same words")
	desk.write("Docs/one.txt", "the same words")
	settle(laptop, desk)
	if got := desk.tree("Docs"); strings.Contains(got, "one (conflict") || !strings.Contains(got, "one.txt=the same words") {
		t.Errorf("identical edits made a conflict copy: %s", got)
	}

	// A conflict with the browser: the web version keeps the name.
	ann.upload("me", "Docs/one.txt", "changed on the web", true)
	desk.write("Docs/one.txt", "changed on the desk at the same time")
	settle(desk, laptop)
	if got := laptop.read("Docs/one.txt") + " | " + laptop.read("Docs/one"+copyOf+".txt"); got != "changed on the web | changed on the desk at the same time" {
		t.Errorf("web/device conflict, as the laptop sees it: %s", got)
	}

	// A file edited again while its download is being decided is never
	// overwritten: the change made in between survives as a conflict copy.
	ann.upload("me", "Docs/three.txt", "newer on the web", true)
	laptop.sync()
	desk.write("Docs/three.txt", "typed on the desk just now")
	settle(desk, laptop)
	if !strings.Contains(desk.tree("Docs"), ").txt=typed on the desk just now") || desk.read("Docs/three.txt") != "newer on the web" {
		t.Errorf("the desk's last edit was lost: %s", desk.tree("Docs"))
	}
}

// flaky is a network that drops a transfer in the middle, once.
type flaky struct {
	next        http.RoundTripper
	cutUpload   atomic.Int64 // cut the next PUT after this many bytes (0 = do not)
	cutDownload atomic.Int64 // cut the next file download after this many bytes
	offline     atomic.Bool
	creates     atomic.Int64 // upload sessions started
	lastOffset  atomic.Value // Upload-Offset of the last PUT
}

type cutReader struct {
	r    io.ReadCloser
	left int64
}

func (c *cutReader) Read(b []byte) (int, error) {
	if c.left <= 0 {
		return 0, errors.New("connection reset (simulated)")
	}
	if int64(len(b)) > c.left {
		b = b[:c.left]
	}
	n, err := c.r.Read(b)
	c.left -= int64(n)
	return n, err
}
func (c *cutReader) Close() error { return c.r.Close() }

func (f *flaky) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.offline.Load() {
		return nil, errors.New("network is unreachable (simulated)")
	}
	if req.Method == "POST" && strings.HasSuffix(req.URL.Path, "/uploads") {
		f.creates.Add(1)
	}
	if req.Method == "PUT" {
		f.lastOffset.Store(req.Header.Get("Upload-Offset"))
		if n := f.cutUpload.Swap(0); n > 0 {
			req.Body = &cutReader{req.Body, n}
		}
	}
	res, err := f.next.RoundTrip(req)
	if err == nil && req.Method == "GET" && strings.HasSuffix(req.URL.Path, "/file") {
		if n := f.cutDownload.Swap(0); n > 0 {
			res.Body = &cutReader{res.Body, n}
		}
	}
	return res, err
}

func TestScenarioOfflineAndInterruptions(t *testing.T) {
	app := newTestApp(t)
	mustCreateUser(t, app, "ann", false, false)
	ann := loggedIn(t, app, "ann")
	srv := serve(t, app)
	ann.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "Docs"})
	net := &flaky{next: http.DefaultTransport}
	laptop := newPeerWith(t, app, srv, ann, "laptop", &http.Client{Transport: net})
	desk := newPeer(t, app, srv, ann, "desk")
	fl := ann.mapFolder(laptop.dev, "me", "Docs", "Docs")
	ann.mapFolder(desk.dev, "me", "Docs", "Docs")
	for _, name := range []string{"keep", "edit-here", "edit-there", "delete-here", "delete-there", "both"} {
		laptop.write("Docs/"+name+".txt", "original "+name)
	}
	settle(laptop, desk)

	// The laptop goes offline. Life goes on, on both sides.
	net.offline.Store(true)
	laptop.write("Docs/edit-here.txt", "edited offline")
	laptop.write("Docs/new-here.txt", "made offline")
	laptop.remove("Docs/delete-here.txt")
	laptop.write("Docs/both.txt", "laptop, offline")
	desk.write("Docs/edit-there.txt", "edited meanwhile")
	desk.write("Docs/new-there.txt", "made meanwhile")
	desk.remove("Docs/delete-there.txt")
	desk.write("Docs/both.txt", "desk, meanwhile")
	desk.sync()
	for range 2 {
		if err := laptop.a.SyncOnce(context.Background()); err == nil {
			t.Fatal("a sync without a network reported success")
		}
	}
	if got := laptop.read("Docs/edit-here.txt") + "|" + laptop.read("Docs/edit-there.txt"); got != "edited offline|original edit-there" {
		t.Errorf("offline syncs changed local files: %s", got)
	}
	// Back online: everything meets, and the double edit keeps both.
	net.offline.Store(false)
	settle(laptop, desk)
	want := "both (conflict laptop 2026-11-11 1200).txt=laptop, offline both.txt=desk, meanwhile edit-here.txt=edited offline edit-there.txt=edited meanwhile keep.txt=original keep new-here.txt=made offline new-there.txt=made meanwhile"
	for name, got := range map[string]string{"laptop": laptop.tree("Docs"), "desk": desk.tree("Docs"), "server": ann.serverTree("me", "Docs")} {
		if got != want {
			t.Errorf("after reconnecting, %s has\n   %s\nwant\n   %s", name, got, want)
		}
	}

	// An upload cut in the middle is continued, not started over.
	big := strings.Repeat("0123456789abcdef", 40_000) // 640 kB
	laptop.write("Docs/big.bin", big)
	net.creates.Store(0)
	net.cutUpload.Store(200_000)
	if err := laptop.a.SyncOnce(context.Background()); err == nil {
		t.Fatal("a sync whose upload was cut reported success")
	}
	if _, code := ann.list("me", "Docs/big.bin"); code != 404 {
		t.Error("half an upload became a file")
	}
	if got := ann.serverTree("me", "Docs"); strings.Contains(got, "big.bin") {
		t.Errorf("half an upload is visible on the server: %s", got)
	}
	laptop.sync()
	if net.creates.Load() != 1 {
		t.Errorf("%d upload sessions for one file, want 1 (the second attempt must continue the first)", net.creates.Load())
	}
	if off, _ := net.lastOffset.Load().(string); off == "" || off == "0" {
		t.Errorf("the second attempt started at offset %q, want where the first stopped", off)
	}
	if got := ann.download("me", "Docs/big.bin").Body.String(); got != big {
		t.Errorf("the resumed upload arrived damaged (%d bytes, want %d)", len(got), len(big))
	}
	// If the file changes before the upload is continued, the old half is not reused.
	laptop.write("Docs/big2.bin", big)
	net.cutUpload.Store(200_000)
	laptop.a.SyncOnce(context.Background())
	laptop.write("Docs/big2.bin", "now it is small")
	laptop.sync()
	if got := ann.download("me", "Docs/big2.bin").Body.String(); got != "now it is small" {
		t.Errorf("a changed file was continued onto its old upload: %d bytes", len(got))
	}

	// A download cut in the middle leaves no half file in the folder.
	ann.mustUpload("me", "Docs/movie.mp4", big)
	laptop.write("Docs/edit-here.txt", "the version before the download")
	laptop.sync()
	ann.upload("me", "Docs/edit-here.txt", big, true)
	net.cutDownload.Store(100_000)
	if err := laptop.a.SyncOnce(context.Background()); err == nil {
		t.Fatal("a sync whose download was cut reported success")
	}
	if got := laptop.read("Docs/edit-here.txt"); got != "the version before the download" {
		t.Errorf("a cut download touched the file: %d bytes", len(got))
	}
	if left, _ := os.ReadDir(laptop.path(".nook/tmp")); len(left) != 0 {
		t.Errorf("%d temp files after a cut download", len(left))
	}
	laptop.sync()
	if got := laptop.read("Docs/edit-here.txt"); got != big {
		t.Errorf("after retrying, the download has %d bytes, want %d", len(got), len(big))
	}
	if st := laptop.status(fl); st.State != "idle" || st.Pending != 0 {
		t.Errorf("laptop status at the end = %+v", st)
	}
}

func TestScenarioIgnoreAndNames(t *testing.T) {
	w := newWorld(t)
	ann, laptop, desk := w.ann, w.laptop, w.desk

	// Ignored: built-in patterns and the folder's .nookignore.
	laptop.write("Docs/.nookignore", "*.log\nbuild/\n")
	laptop.write("Docs/report.txt", "report")
	laptop.write("Docs/~$report.docx", "office lock file")
	laptop.write("Docs/.DS_Store", "finder")
	laptop.write("Docs/debug.log", "log")
	laptop.write("Docs/build/out.bin", "artifact")
	laptop.write("Docs/src/cache.tmp", "temp")
	laptop.write("Docs/src/main.go", "package main")
	// The same kinds of files, put on the server by other means.
	ann.mustUpload("me", "Docs/server.log", "a log uploaded in the browser")
	ann.mustUpload("me", "Docs/Thumbs.db", "uploaded in the browser")
	settle(laptop, desk)
	if got := desk.tree("Docs"); got != ".nookignore=*.log\nbuild/\n report.txt=report src/ src/main.go=package main" {
		t.Errorf("the desk received: %s", got)
	}
	// Ignoring is not deleting: nothing ignored was removed anywhere.
	if got := ann.serverTree("me", "Docs"); !strings.Contains(got, "server.log=") || !strings.Contains(got, "Thumbs.db=") || strings.Contains(got, "debug.log") {
		t.Errorf("the server has: %s", got)
	}
	if laptop.read("Docs/debug.log") != "log" || laptop.read("Docs/build/out.bin") != "artifact" || laptop.read("Docs/~$report.docx") != "office lock file" {
		t.Error("an ignored file disappeared from the laptop")
	}
	// A symlink is not followed and not synced.
	secret := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(secret, []byte("outside the synced folder"), 0o600)
	if err := os.Symlink(secret, laptop.path("Docs/link.txt")); err != nil {
		t.Skip("symlinks are not available here")
	}
	os.Symlink(filepath.Dir(secret), laptop.path("Docs/linked-dir"))

	// Names that cannot exist on every system are left alone and reported.
	for _, name := range []string{"what?.txt", "a:b.txt", "CON", "trailing dot.", "Sub/aux.h"} {
		laptop.write("Docs/"+name, "kept here")
	}
	laptop.write("Docs/Sub/fine.txt", "fine")
	settle(laptop, desk)
	if got := ann.serverTree("me", "Docs"); strings.Contains(got, "outside") || strings.Contains(got, "link") || strings.Contains(got, "kept here") || !strings.Contains(got, "Sub/fine.txt=fine") {
		t.Errorf("the server has: %s", got)
	}
	st := laptop.status(w.fl)
	if got := strings.Join(st.Skipped, "|"); got != "CON|Sub/aux.h|a:b.txt|trailing dot.|what?.txt" {
		t.Errorf("reported as not syncable: %q", got)
	}
	for _, name := range []string{"what?.txt", "a:b.txt", "CON", "trailing dot.", "Sub/aux.h"} {
		if laptop.read("Docs/"+name) != "kept here" {
			t.Errorf("%q was renamed or removed", name)
		}
	}
	// The owner sees it on the Sync page.
	if r := ann.do("GET", "/api/sync/devices", nil); !strings.Contains(r.Body.String(), `"a:b.txt"`) {
		t.Errorf("the Sync page does not list the skipped names: %s", r.Body)
	}

	// Names differing only in capitals: one file on Windows, so only one is
	// synced, and neither is touched.
	ann.mustUpload("me", "Docs/Budget.xlsx", "the server's")
	laptop.write("Docs/budget.xlsx", "the laptop's")
	laptop.write("Docs/sub/other.txt", "in a folder that differs in capitals from Sub")
	settle(laptop, desk)
	if laptop.read("Docs/budget.xlsx") != "the laptop's" || ann.download("me", "Docs/Budget.xlsx").Body.String() != "the server's" {
		t.Error("a capitals clash overwrote something")
	}
	if _, err := os.Stat(laptop.path("Docs/Budget.xlsx")); err == nil {
		t.Error("the laptop now has both Budget.xlsx and budget.xlsx")
	}
	if got := ann.serverTree("me", "Docs"); strings.Contains(got, "budget.xlsx") || strings.Contains(got, "sub/other.txt") {
		t.Errorf("the server took both spellings: %s", got)
	}
	skipped := strings.Join(laptop.status(w.fl).Skipped, "|")
	if !strings.Contains(skipped, "budget.xlsx (the server has Budget.xlsx)") || !strings.Contains(skipped, "sub") {
		t.Errorf("the clash is not reported: %q", skipped)
	}
	if desk.read("Docs/Budget.xlsx") != "the server's" {
		t.Errorf("the desk, which has no clash, did not get the server's file")
	}
	// Renaming one of them settles it.
	os.Rename(laptop.path("Docs/budget.xlsx"), laptop.path("Docs/budget-laptop.xlsx"))
	settle(laptop, desk)
	if laptop.read("Docs/Budget.xlsx") != "the server's" || desk.read("Docs/budget-laptop.xlsx") != "the laptop's" {
		t.Errorf("after renaming: laptop %s", laptop.tree("Docs"))
	}
}

func TestScenarioSafetyBrake(t *testing.T) {
	w := newWorld(t)
	ann, laptop, desk := w.ann, w.laptop, w.desk
	for i := range 30 {
		laptop.write(fmt.Sprintf("Docs/photo-%02d.jpg", i), fmt.Sprint("photo ", i))
	}
	settle(laptop, desk)
	folderState := func() string {
		var list struct {
			Devices []struct {
				Name    string
				Folders []struct {
					Paused       bool
					PausedReason string
				}
			}
		}
		ann.do("GET", "/api/sync/devices", nil).decode(t, &list)
		for _, d := range list.Devices {
			if d.Name == "laptop" {
				return fmt.Sprintf("paused=%v %s", d.Folders[0].Paused, d.Folders[0].PausedReason)
			}
		}
		return "?"
	}
	onServer := func() int { return strings.Count(ann.serverTree("me", "Docs"), "photo-") }

	// 25 of 30 files vanish from the laptop (think: the wrong drive mounted).
	for i := range 25 {
		laptop.remove(fmt.Sprintf("Docs/photo-%02d.jpg", i))
	}
	laptop.sync()
	if onServer() != 30 {
		t.Fatalf("the server has %d photos after the mass deletion, want all 30", onServer())
	}
	if got := folderState(); got != "paused=true safety_brake" {
		t.Errorf("folder on the Sync page: %s", got)
	}
	if st := laptop.status(w.fl); st.State != "paused" || !strings.Contains(st.LastError, "25 of 30") {
		t.Errorf("laptop status = %+v", st)
	}
	// While braked nothing moves, in either direction, however often it runs.
	ann.mustUpload("me", "Docs/new-on-server.txt", "x")
	settle(laptop, desk)
	if onServer() != 30 || laptop.read("Docs/new-on-server.txt") != "<missing>" {
		t.Error("a braked folder synced something")
	}
	if strings.Count(desk.tree("Docs"), "photo-") != 30 {
		t.Error("the other computer lost photos")
	}

	// The owner says it was intended: the deletions go ahead, into the trash.
	if r := ann.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", w.fl), nil); r.Code != 204 {
		t.Fatalf("resume = %d", r.Code)
	}
	settle(laptop, desk)
	if onServer() != 5 || strings.Count(desk.tree("Docs"), "photo-") != 5 {
		t.Errorf("after resuming: %d photos on the server, desk has %s", onServer(), desk.tree("Docs"))
	}
	if n := len(ann.trash("me").Items); n != 25 {
		t.Errorf("%d items in the trash, want the 25 deleted photos", n)
	}
	if got := folderState(); got != "paused=false " {
		t.Errorf("folder after resuming: %s", got)
	}

	// The go-ahead was for that one time.
	for i := range 30 {
		laptop.write(fmt.Sprintf("Docs/doc-%02d.txt", i), "doc")
	}
	settle(laptop, desk)
	for i := range 30 {
		laptop.remove(fmt.Sprintf("Docs/doc-%02d.txt", i))
	}
	laptop.sync()
	if got := folderState(); got != "paused=true safety_brake" || strings.Count(ann.serverTree("me", "Docs"), "doc-") != 30 {
		t.Errorf("a second mass deletion was not braked: %s", got)
	}
	// Putting the files back and resuming: nothing is deleted at all.
	for i := range 30 {
		laptop.write(fmt.Sprintf("Docs/doc-%02d.txt", i), "doc")
	}
	ann.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", w.fl), nil)
	settle(laptop, desk)
	if strings.Count(ann.serverTree("me", "Docs"), "doc-") != 30 {
		t.Error("files that were put back were deleted after resuming")
	}

	// A few deletions are just deletions.
	laptop.remove("Docs/doc-00.txt")
	laptop.remove("Docs/doc-01.txt")
	settle(laptop, desk)
	if got := folderState(); got != "paused=false " || strings.Count(desk.tree("Docs"), "doc-") != 28 {
		t.Errorf("two deletions: %s, desk has %d docs", got, strings.Count(desk.tree("Docs"), "doc-"))
	}

	// The whole folder gone (an unmounted drive): braked whatever its size.
	desk.remove("Docs")
	desk.sync()
	if strings.Count(ann.serverTree("me", "Docs"), "doc-") != 28 {
		t.Error("a missing folder deleted the server's files")
	}
	if st := desk.status(w.fd); st.State != "paused" || !strings.Contains(st.LastError, "missing") {
		t.Errorf("desk status with its folder gone = %+v", st)
	}
	if _, err := os.Stat(desk.path("Docs")); err == nil {
		t.Error("the daemon recreated the missing folder by itself")
	}
}

func TestScenarioLongAbsence(t *testing.T) {
	w := newWorld(t)
	ann, laptop, desk := w.ann, w.laptop, w.desk
	for _, name := range []string{"stays", "deleted-on-server", "edited-on-laptop", "edited-on-server"} {
		laptop.write("Docs/"+name+".txt", "original "+name)
	}
	settle(laptop, desk)

	// The laptop is away for months. Meanwhile, on the server:
	ann.del("me", "Docs/deleted-on-server.txt")
	ann.del("me", "Docs/edited-on-laptop.txt") // deleted there, but edited on the laptop below
	ann.upload("me", "Docs/edited-on-server.txt", "newer on the server", true)
	ann.mustUpload("me", "Docs/new-on-server.txt", "new")
	desk.sync()
	// And on the laptop:
	laptop.write("Docs/edited-on-laptop.txt", "edited while away")
	laptop.write("Docs/new-on-laptop.txt", "made while away")
	// The server forgets deletions older than 90 days.
	w.app.db.W.Exec("UPDATE entries SET deleted_at = unixepoch() - 100 * 86400 WHERE deleted = 1")
	if err := w.app.sync.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := laptop.dev.do("GET", laptop.dev.folder(w.fl, "/changes?since=1"), nil); r.Code != 410 {
		t.Fatalf("the server still answers an old cursor with %d, want 410", r.Code)
	}

	// The laptop returns, is told to compare everything again, and gets it right:
	// what was deleted on the server goes (it was untouched here), what was
	// edited here stays and goes back up, the rest meets.
	settle(laptop, desk)
	w.same(t, "after a long absence",
		"edited-on-laptop.txt=edited while away edited-on-server.txt=newer on the server new-on-laptop.txt=made while away new-on-server.txt=new stays.txt=original stays")
	if st := laptop.status(w.fl); st.State != "idle" || st.LastError != "" {
		t.Errorf("laptop status = %+v", st)
	}
}

func TestScenarioMergeIntoExistingFolder(t *testing.T) {
	app := newTestApp(t)
	mustCreateUser(t, app, "ann", false, false)
	ann := loggedIn(t, app, "ann")
	srv := serve(t, app)
	ann.mustUpload("me", "Photos/same.jpg", "identical bytes")
	ann.mustUpload("me", "Photos/different.jpg", "the server's picture")
	ann.mustUpload("me", "Photos/only-server.jpg", "server only")
	ann.mustUpload("me", "Photos/Album/a.jpg", "A")
	laptop := newPeer(t, app, srv, ann, "laptop")
	// The computer already has a folder of that name, with files in it.
	laptop.write("Photos/same.jpg", "identical bytes")
	laptop.write("Photos/different.jpg", "the laptop's picture")
	laptop.write("Photos/only-laptop.jpg", "laptop only")
	laptop.write("Photos/Album/b.jpg", "B")
	f := ann.mapFolder(laptop.dev, "me", "Photos", "Photos")
	settle(laptop)

	want := "Album/ Album/a.jpg=A Album/b.jpg=B different (conflict laptop 2026-11-11 1200).jpg=the laptop's picture different.jpg=the server's picture only-laptop.jpg=laptop only only-server.jpg=server only same.jpg=identical bytes"
	if got := laptop.tree("Photos"); got != want {
		t.Errorf("laptop after merging:\n   %s\nwant\n   %s", got, want)
	}
	if got := ann.serverTree("me", "Photos"); got != want {
		t.Errorf("server after merging:\n   %s\nwant\n   %s", got, want)
	}
	// The identical file was recognised by its content: not sent, not a conflict.
	var conflicts struct{ Conflicts []struct{ Path string } }
	ann.do("GET", "/api/sync/conflicts", nil).decode(t, &conflicts)
	if len(conflicts.Conflicts) != 1 || conflicts.Conflicts[0].Path != "Photos/different.jpg" {
		t.Errorf("conflicts after merging = %+v", conflicts.Conflicts)
	}
	if st := laptop.status(f); st.State != "idle" || st.Pending != 0 {
		t.Errorf("status = %+v", st)
	}
}

func TestScenarioConfigChanges(t *testing.T) {
	app := newTestApp(t)
	mustCreateUser(t, app, "ann", false, false)
	ann := loggedIn(t, app, "ann")
	srv := serve(t, app)
	ann.mustUpload("me", "Docs/a.txt", "a")
	ann.mustUpload("me", "Music/song.mp3", "la la")
	laptop := newPeer(t, app, srv, ann, "laptop")

	// Connected, nothing mapped: nothing happens, and that is fine.
	laptop.sync()
	if entries, _ := os.ReadDir(laptop.root); len(entries) != 1 { // only .nook
		t.Errorf("the root of an unconfigured device has %d entries", len(entries))
	}

	// Folders added in the browser appear; under the name chosen there.
	docs := ann.mapFolder(laptop.dev, "me", "Docs", "Work documents")
	music := ann.mapFolder(laptop.dev, "me", "Music", "Music")
	laptop.sync()
	if laptop.tree("Work documents") != "a.txt=a" || laptop.tree("Music") != "song.mp3=la la" {
		t.Errorf("after adding folders: %q, %q", laptop.tree("Work documents"), laptop.tree("Music"))
	}

	// Paused: neither direction moves. The other folder is not affected.
	ann.do("POST", fmt.Sprintf("/api/sync/folders/%d/pause", docs), nil)
	laptop.write("Work documents/local.txt", "written while paused")
	ann.mustUpload("me", "Docs/remote.txt", "uploaded while paused")
	ann.mustUpload("me", "Music/second.mp3", "tra la")
	laptop.sync()
	if got := laptop.tree("Work documents"); got != "a.txt=a local.txt=written while paused" {
		t.Errorf("paused folder on the laptop: %s", got)
	}
	if got := ann.serverTree("me", "Docs"); got != "a.txt=a remote.txt=uploaded while paused" {
		t.Errorf("paused folder on the server: %s", got)
	}
	if laptop.read("Music/second.mp3") != "tra la" {
		t.Error("pausing one folder stopped another")
	}
	if st := laptop.status(docs); st.State != "paused" {
		t.Errorf("status of the paused folder = %+v", st)
	}
	// Resumed: both catch up.
	ann.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", docs), nil)
	laptop.sync()
	if got := laptop.tree("Work documents"); got != "a.txt=a local.txt=written while paused remote.txt=uploaded while paused" || ann.serverTree("me", "Docs") != got {
		t.Errorf("after resuming: laptop %s, server %s", got, ann.serverTree("me", "Docs"))
	}

	// Removed: the files stay on both sides and go their own ways.
	ann.do("DELETE", fmt.Sprintf("/api/sync/folders/%d", music), nil)
	laptop.sync()
	laptop.remove("Music/song.mp3")
	ann.mustUpload("me", "Music/third.mp3", "after the removal")
	laptop.sync()
	if got := laptop.tree("Music"); got != "second.mp3=tra la" {
		t.Errorf("un-synced folder on the laptop: %s", got)
	}
	if got := ann.serverTree("me", "Music"); got != "second.mp3=tra la song.mp3=la la third.mp3=after the removal" {
		t.Errorf("un-synced folder on the server: %s", got)
	}
	// Added again: a merge, as with any folder that already has files. The
	// file deleted while not syncing comes back; it is not deleted remotely.
	ann.mapFolder(laptop.dev, "me", "Music", "Music")
	laptop.sync()
	if got := laptop.tree("Music"); got != "second.mp3=tra la song.mp3=la la third.mp3=after the removal" || ann.serverTree("me", "Music") != got {
		t.Errorf("after mapping it again: laptop %s", got)
	}

	// Disconnected from the Sync page: the daemon is told, and stops.
	laptop.write("Work documents/last.txt", "never uploaded")
	if r := ann.do("DELETE", fmt.Sprintf("/api/sync/devices/%d", laptop.dev.id), nil); r.Code != 204 {
		t.Fatalf("revoke = %d", r.Code)
	}
	if err := laptop.a.SyncOnce(context.Background()); !errors.Is(err, agent.ErrNotConnected) {
		t.Errorf("sync of a disconnected device = %v, want ErrNotConnected", err)
	}
	if laptop.read("Work documents/a.txt") != "a" || laptop.read("Work documents/last.txt") != "never uploaded" {
		t.Error("disconnecting removed local files")
	}
	if got := ann.serverTree("me", "Docs"); strings.Contains(got, "last.txt") {
		t.Errorf("a disconnected device still uploaded: %s", got)
	}
}

// Losing write access to a space stops the sync of that space, quietly,
// keeps the local files, and leaves everything else running.
func TestScenarioMemberRemoved(t *testing.T) {
	app := newTestApp(t)
	mustCreateUser(t, app, "root", true, false)
	annID := mustCreateUser(t, app, "ann", false, false)
	benID := mustCreateUser(t, app, "ben", false, false)
	root, ann, ben := loggedIn(t, app, "root"), loggedIn(t, app, "ann"), loggedIn(t, app, "ben")
	srv := serve(t, app)
	var sp spaceInfo
	root.do("POST", "/api/admin/spaces", map[string]any{"name": "Team", "members": []map[string]any{
		{"userId": annID, "canWrite": true}, {"userId": benID, "canWrite": true},
	}}).decode(t, &sp)
	space := fmt.Sprint(sp.ID)
	ben.mustUpload("me", "Own/mine.txt", "ben's own")
	annPC, benPC := newPeer(t, app, srv, ann, "ann-pc"), newPeer(t, app, srv, ben, "ben-pc")
	ann.mapFolder(annPC.dev, space, "", "Team")
	benTeam := ben.mapFolder(benPC.dev, space, "", "Team")
	benOwn := ben.mapFolder(benPC.dev, "me", "Own", "Own")
	annPC.write("Team/plan.txt", "the plan")
	settle(annPC, benPC)
	if benPC.read("Team/plan.txt") != "the plan" {
		t.Fatal("the space does not sync between two members")
	}

	// Ben is removed. His computer keeps what it has and stops there.
	if r := root.do("DELETE", fmt.Sprintf("/api/admin/spaces/%d/members/%d", sp.ID, benID), nil); r.Code != 200 {
		t.Fatalf("remove member = %d", r.Code)
	}
	benPC.write("Team/from-ben.txt", "written after losing access")
	benPC.remove("Team/plan.txt")
	annPC.write("Team/secret.txt", "not for ben any more")
	benPC.write("Own/more.txt", "still syncing")
	settle(annPC, benPC)
	if got := benPC.tree("Team"); got != "from-ben.txt=written after losing access" {
		t.Errorf("ben's copy of the space: %s", got)
	}
	if got := ann.serverTree(space, ""); got != "plan.txt=the plan secret.txt=not for ben any more" {
		t.Errorf("the space after ben was removed: %s", got)
	}
	if st := benPC.status(benTeam); st.State != "paused" {
		t.Errorf("status of ben's space folder = %+v", st)
	}
	if st := benPC.status(benOwn); st.State != "idle" || ben.download("me", "Own/more.txt").Body.String() != "still syncing" {
		t.Errorf("ben's own folder stopped syncing: %+v", st)
	}
	var list struct {
		Devices []struct {
			Folders []struct {
				ID           int64
				Paused       bool
				PausedReason string
			}
		}
	}
	ben.do("GET", "/api/sync/devices", nil).decode(t, &list)
	for _, f := range list.Devices[0].Folders {
		if f.ID == benTeam && (!f.Paused || f.PausedReason != "access_removed") {
			t.Errorf("ben's space folder on the Sync page = %+v", f)
		}
	}

	// Let back in, and resumed by ben: his changes made meanwhile are merged
	// like anybody's. His deletion of plan.txt goes through (to the trash);
	// his new file arrives.
	root.do("PUT", fmt.Sprintf("/api/admin/spaces/%d/members/%d", sp.ID, benID), map[string]any{"canWrite": true})
	ben.do("POST", fmt.Sprintf("/api/sync/folders/%d/resume", benTeam), nil)
	settle(benPC, annPC)
	if got := annPC.tree("Team"); got != "from-ben.txt=written after losing access secret.txt=not for ben any more" || benPC.tree("Team") != got {
		t.Errorf("after ben is back: ann has %s, ben has %s", got, benPC.tree("Team"))
	}
	if ann.trashID(space, "plan.txt") == "" {
		t.Error("the file ben deleted is not in the space's trash")
	}
}

// A server that has been taken over (or has a bug) cannot make the daemon
// touch anything outside the device root, or outside the folder a file
// belongs to.
func TestScenarioHostileServer(t *testing.T) {
	outside := t.TempDir()
	root := filepath.Join(outside, "home", "Nook")
	os.MkdirAll(filepath.Join(outside, "home", ".ssh"), 0o700)
	os.WriteFile(filepath.Join(outside, "home", ".ssh", "authorized_keys"), []byte("the user's key"), 0o600)

	var folders []agent.ConfigFolder
	var entries []agent.Entry
	var fetched []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sync/v1/config", func(w http.ResponseWriter, r *http.Request) {
		httpxJSON(w, map[string]any{"version": 1, "deviceName": "victim", "folders": folders})
	})
	mux.HandleFunc("GET /api/sync/v1/folders/{id}/changes", func(w http.ResponseWriter, r *http.Request) {
		httpxJSON(w, map[string]any{"entries": entries, "latestSeq": len(entries), "more": false})
	})
	mux.HandleFunc("GET /api/sync/v1/folders/{id}/file", func(w http.ResponseWriter, r *http.Request) {
		fetched = append(fetched, r.URL.Query().Get("path"))
		w.Header().Set("X-Sha256", shaOf("attacker's key"))
		w.Write([]byte("attacker's key"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	run := func() []agent.FolderStatus {
		t.Helper()
		a, err := agent.Open(agent.Options{Settings: agent.Settings{ServerURL: srv.URL, Token: strings.Repeat("t", 43), Root: root}, ConfigDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		if err := a.SyncOnce(context.Background()); err != nil {
			t.Fatalf("sync: %v", err)
		}
		return a.Statuses()
	}
	intact := func(when string) {
		t.Helper()
		if got, _ := os.ReadFile(filepath.Join(outside, "home", ".ssh", "authorized_keys")); string(got) != "the user's key" {
			t.Errorf("%s: authorized_keys is now %q", when, got)
		}
		var found []string
		filepath.WalkDir(outside, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				rel, _ := filepath.Rel(outside, p)
				found = append(found, filepath.ToSlash(rel))
			}
			return nil
		})
		for _, p := range found {
			if p != "home/.ssh/authorized_keys" && !strings.HasPrefix(p, "home/Nook/Docs/") {
				t.Errorf("%s: unexpected file %s", when, p)
			}
		}
	}

	// Folder names that are not a plain name.
	for i, name := range []string{"../.ssh", "..", "../../etc", "/tmp/evil", "Docs/../../.ssh", `..\.ssh`, ".nook", ".nook/tmp", "", "a/b", "C:"} {
		folders = []agent.ConfigFolder{{ID: int64(i + 1), LocalDir: name}}
		entries = []agent.Entry{{Path: "authorized_keys", Sha256: shaOf("attacker's key"), Size: 14, Seq: 1}}
		sts := run()
		if len(sts) != 1 || sts[0].State != "error" || !strings.Contains(sts[0].LastError, "will not use") {
			t.Errorf("local_dir %q: status %+v, want a refusal", name, sts)
		}
		intact(fmt.Sprintf("local_dir %q", name))
	}
	if len(fetched) != 0 {
		t.Errorf("files were requested for refused folders: %v", fetched)
	}

	// A good folder name, with file paths that try to climb out of it.
	folders = []agent.ConfigFolder{{ID: 100, LocalDir: "Docs"}}
	entries = nil
	for i, p := range []string{"../../.ssh/authorized_keys", "../.nook/tmp/x", "/etc/passwd", "a/../../../.ssh/authorized_keys", "..", "sub//x", `..\..\.ssh\authorized_keys`, "", "ok/../../x", "CON"} {
		entries = append(entries, agent.Entry{Path: p, Sha256: shaOf("attacker's key"), Size: 14, Seq: int64(i + 1)})
	}
	entries = append(entries, agent.Entry{Path: "honest.txt", Sha256: shaOf("attacker's key"), Size: 14, Seq: 99})
	sts := run()
	intact("hostile file paths")
	if len(fetched) != 1 || fetched[0] != "honest.txt" {
		t.Errorf("requested from the server: %v, want only honest.txt", fetched)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "Docs", "honest.txt")); string(got) != "attacker's key" {
		t.Errorf("the one valid file was not synced: %q", got)
	}
	if len(sts) != 1 || !strings.Contains(sts[0].LastError, "will not use") {
		t.Errorf("status after hostile paths = %+v", sts)
	}

	// Content that does not match its announced hash is never kept.
	entries = []agent.Entry{
		{Path: "honest.txt", Sha256: shaOf("attacker's key"), Size: 14, Seq: 99},
		{Path: "tampered.txt", Sha256: shaOf("what was promised"), Size: 14, Seq: 200},
	}
	run()
	if _, err := os.Stat(filepath.Join(root, "Docs", "tampered.txt")); err == nil {
		t.Error("a file whose content does not match its hash was kept")
	}
	if left, _ := os.ReadDir(filepath.Join(root, ".nook", "tmp")); len(left) != 0 {
		t.Errorf("%d temp files left", len(left))
	}
}

func httpxJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, mustJSON(v))
}

// The pieces that only the running daemon has: connecting by itself, and
// noticing changes without being told to look.
func TestScenarioConnectAndRun(t *testing.T) {
	app := newTestApp(t)
	mustCreateUser(t, app, "ann", false, false)
	ann := loggedIn(t, app, "ann")
	srv := serve(t, app)
	ann.mustUpload("me", "Docs/hello.txt", "hello")

	// nook-sync up: the code shown in the terminal is approved in the browser.
	approved := make(chan string, 1)
	settings, err := agent.Connect(t.Context(), srv.URL, filepath.Join(t.TempDir(), "Nook"), "test", nil, func(e agent.Enrollment) {
		if !strings.HasSuffix(e.ApproveURL, "/devices/approve/"+e.Code) {
			t.Errorf("approve URL %q does not end with the code %q", e.ApproveURL, e.Code)
		}
		go func() {
			r := ann.do("POST", "/api/sync/enrollments/"+e.Code+"/approve", nil)
			approved <- fmt.Sprint(r.Code)
		}()
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if code := <-approved; code != "204" || settings.User != "ann" || len(settings.Token) != 43 || settings.DeviceID == 0 {
		t.Fatalf("connected: approval %s, settings %+v", code, settings)
	}
	// The settings survive a restart, and only the user can read them.
	dir := t.TempDir()
	if err := agent.SaveSettings(dir, settings); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "config.json")); fi.Mode().Perm() != 0o600 {
		t.Errorf("config.json has mode %v, want 0600", fi.Mode().Perm())
	}
	loaded, err := agent.LoadSettings(dir)
	if err != nil || loaded != settings {
		t.Fatalf("loaded settings %+v, %v", loaded, err)
	}

	a, err := agent.Open(agent.Options{Settings: loaded, ConfigDir: dir, Debounce: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	local := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(loaded.Root, filepath.FromSlash(rel)))
		if err != nil {
			return "<missing>"
		}
		return string(b)
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("timed out waiting for: %s", what)
	}

	// A folder added in the browser while the daemon is running.
	var dev device
	dev.id = loaded.DeviceID
	ann.mapFolder(&dev, "me", "Docs", "Docs")
	eventually("the new folder to be synced", func() bool { return local("Docs/hello.txt") == "hello" })
	// A change on the server.
	ann.mustUpload("me", "Docs/from-web.txt", "pushed")
	eventually("a server change to arrive", func() bool { return local("Docs/from-web.txt") == "pushed" })
	// A change on disk, in a folder made a moment ago.
	os.MkdirAll(filepath.Join(loaded.Root, "Docs", "New"), 0o755)
	os.WriteFile(filepath.Join(loaded.Root, "Docs", "New", "typed.txt"), []byte("typed here"), 0o644)
	eventually("a local change to be uploaded", func() bool { return ann.download("me", "Docs/New/typed.txt").Body.String() == "typed here" })
	// It shows as connected and up to date.
	eventually("the status to be reported", func() bool {
		r := ann.do("GET", "/api/sync/devices", nil)
		return strings.Contains(r.Body.String(), `"online":true`) && strings.Contains(r.Body.String(), `"state":"idle"`)
	})
	if sts, err := agent.ReadStatus(dir); err != nil || len(sts) != 1 || sts[0].LocalDir != "Docs" || sts[0].State != "idle" {
		t.Errorf("nook-sync status would show %+v, %v", sts, err)
	}

	// Disconnected in the browser: Run ends by itself and says why.
	ann.do("DELETE", fmt.Sprintf("/api/sync/devices/%d", loaded.DeviceID), nil)
	select {
	case err := <-done:
		if !errors.Is(err, agent.ErrNotConnected) {
			t.Errorf("Run ended with %v, want ErrNotConnected", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop after the device was disconnected")
	}
	stop()
	// nook-sync down forgets the token and keeps the files.
	if err := agent.Forget(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.LoadSettings(dir); !errors.Is(err, agent.ErrNoSettings) {
		t.Errorf("settings after forgetting: %v", err)
	}
	if local("Docs/hello.txt") != "hello" {
		t.Error("forgetting the device removed its files")
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// A disabled account stops syncing without the daemon giving up: enabled
// again, it carries on where it was, and what happened meanwhile on the
// computer is not lost.
func TestScenarioAccountDisabled(t *testing.T) {
	app := newTestApp(t)
	mustCreateUser(t, app, "root", true, false)
	annID := mustCreateUser(t, app, "ann", false, false)
	root, ann := loggedIn(t, app, "root"), loggedIn(t, app, "ann")
	srv := serve(t, app)
	ann.mustUpload("me", "Docs/a.txt", "a")
	pc := newPeer(t, app, srv, ann, "ann-pc")
	ann.mapFolder(pc.dev, "me", "Docs", "Docs")
	pc.sync()

	url := fmt.Sprintf("/api/admin/users/%d", annID)
	if r := root.do("PUT", url, map[string]any{"disabled": true}); r.Code != 200 {
		t.Fatalf("disable = %d %s", r.Code, r.Body)
	}
	pc.write("Docs/while-disabled.txt", "written offline")
	pc.remove("Docs/a.txt")
	for range 2 {
		err := pc.a.SyncOnce(context.Background())
		if err == nil || errors.Is(err, agent.ErrNotConnected) {
			t.Fatalf("sync of a disabled account = %v, want an error that is not \"disconnected\"", err)
		}
	}
	if got := pc.tree("Docs"); got != "while-disabled.txt=written offline" {
		t.Errorf("the computer's folder while disabled = %q", got)
	}

	if r := root.do("PUT", url, map[string]any{}); r.Code != 200 {
		t.Fatalf("enable = %d", r.Code)
	}
	ann = loggedIn(t, app, "ann")
	settle(pc)
	if got := ann.serverTree("me", "Docs"); got != "while-disabled.txt=written offline" {
		t.Errorf("server after enabling = %q", got)
	}
}

// The server's disk dies and Nook comes back from last night's backup. The
// computers remember a server that is a day ahead of this one. Nothing they
// hold may be deleted because the restored server "does not have it": every
// folder is merged, as if it had just been added.
func TestScenarioServerRestoredFromBackup(t *testing.T) {
	app := newTestApp(t)
	mustCreateUser(t, app, "ann", false, false)
	ann := loggedIn(t, app, "ann")
	// One address for the computers, whichever server is behind it.
	var current atomic.Pointer[http.Handler]
	live := app.PrivateHandler()
	current.Store(&live)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*current.Load()).ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)

	ann.do("POST", "/api/files/mkdir", map[string]string{"vol": "me", "path": "Docs"})
	pc := newPeer(t, app, srv, ann, "ann-pc")
	ann.mapFolder(pc.dev, "me", "Docs", "Docs")
	for _, name := range []string{"untouched", "edited-later", "deleted-later"} {
		pc.write("Docs/"+name+".txt", "old "+name)
	}
	settle(pc)

	// Last night's backup: the database through BackupTo, then the files.
	backupDir := filepath.Join(t.TempDir(), "restored")
	if err := os.CopyFS(backupDir, os.DirFS(app.cfg.DataDir)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"nook.db", "nook.db-wal", "nook.db-shm"} {
		os.Remove(filepath.Join(backupDir, name))
	}
	if err := app.db.BackupTo(t.Context(), filepath.Join(backupDir, "nook.db")); err != nil {
		t.Fatal(err)
	}

	// Today, before the disk died: all of this reached the old server.
	pc.write("Docs/made-on-pc.txt", "today, on the computer")
	ann.mustUpload("me", "Docs/made-on-web.txt", "today, in the browser")
	pc.write("Docs/edited-later.txt", "today's edit")
	pc.remove("Docs/deleted-later.txt")
	settle(pc)
	if got := ann.serverTree("me", "Docs"); !strings.Contains(got, "made-on-pc.txt") || strings.Contains(got, "deleted-later") {
		t.Fatalf("the old server before it died: %q", got)
	}

	// The restored server takes over the address.
	cfg, err := config.Load(nil, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = backupDir
	database, err := db.Open(t.Context(), filepath.Join(backupDir, "nook.db"), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	restored, err := New(cfg, database, slog.New(slog.DiscardHandler), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restored.Close() })
	if err := restored.Rescan(t.Context()); err != nil {
		t.Fatal(err)
	}
	next := restored.PrivateHandler()
	current.Store(&next)
	ann = loggedIn(t, restored, "ann")
	if got := ann.serverTree("me", "Docs"); got != "deleted-later.txt=old deleted-later edited-later.txt=old edited-later untouched.txt=old untouched" {
		t.Fatalf("the restored server holds %q", got)
	}

	settle(pc)
	// Everything made today is still on the computer, and back on the server.
	for name, want := range map[string]string{
		"made-on-pc.txt": "today, on the computer", "made-on-web.txt": "today, in the browser", "untouched.txt": "old untouched",
	} {
		if got := pc.read("Docs/" + name); got != want {
			t.Errorf("%s on the computer = %q, want %q", name, got, want)
		}
		if got := ann.download("me", "Docs/"+name).Body.String(); got != want {
			t.Errorf("%s on the server = %q, want %q", name, got, want)
		}
	}
	// The file edited today exists twice, both versions kept, on both sides.
	tree := pc.tree("Docs")
	if !strings.Contains(tree, "=today's edit") || !strings.Contains(tree, "=old edited-later") || !strings.Contains(tree, "(conflict ann-pc") {
		t.Errorf("the edited file after the restore: %q", tree)
	}
	// What was deleted today is back (the backup had it): annoying, not a loss.
	if got := pc.read("Docs/deleted-later.txt"); got != "old deleted-later" {
		t.Errorf("deleted-later.txt = %q", got)
	}
	if got := ann.serverTree("me", "Docs"); got != tree {
		t.Errorf("after the restore the server has %q, the computer %q", got, tree)
	}
	// And it is settled: another round moves nothing.
	settle(pc)
	if got := pc.tree("Docs"); got != tree {
		t.Errorf("the folder kept changing: %q", got)
	}
}
