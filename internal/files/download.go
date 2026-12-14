package files

import (
	"archive/zip"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"

	"nook/internal/names"
	"nook/internal/storage"
)

// userContentCSP is sent with every response whose body is a user's file.
// The sandbox means that even if a browser renders the file, it runs no
// script and has no origin: an uploaded file cannot attack the app.
const userContentCSP = "sandbox; default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'"

// inlineTypes are the only files that may be displayed in the browser
// ("Open"). Everything else, notably HTML and SVG, is always a download.
var inlineTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".avif": "image/avif", ".bmp": "image/bmp", ".ico": "image/x-icon",
	".pdf": "application/pdf",
	".txt": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8", ".log": "text/plain; charset=utf-8",
	".csv": "text/plain; charset=utf-8",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".ogg": "audio/ogg", ".oga": "audio/ogg",
	".opus": "audio/ogg", ".wav": "audio/wav", ".flac": "audio/flac",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime", ".ogv": "video/ogg",
}

// InlineType returns the content type for showing name in the browser, or
// "" if it must be downloaded instead.
func InlineType(name string) string {
	return inlineTypes[strings.ToLower(path.Ext(name))]
}

// SetUserContentHeaders marks a response as untrusted user content.
func SetUserContentHeaders(w http.ResponseWriter, name string, inline bool) {
	h := w.Header()
	h.Set("Content-Security-Policy", userContentCSP)
	h.Set("Cache-Control", "private, no-cache")
	disposition := "attachment"
	contentType := "application/octet-stream"
	if t := InlineType(name); inline && t != "" {
		disposition, contentType = "inline", t
	}
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
}

// HandleDownload is GET /api/files/download?vol=&path=[&inline=1].
// Range requests work, so large downloads resume and media can seek.
func (s *Service) HandleDownload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	vol, err := s.volumes.Resolve(r.Context(), q.Get("vol"), false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := names.CleanPath(q.Get("path"))
	if err != nil || p == "" {
		s.fail(w, r, cmpErr(err, errBadRequest))
		return
	}
	f, info, err := vol.FS.Open(p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer f.Close()
	SetUserContentHeaders(w, info.Name, q.Get("inline") == "1")
	http.ServeContent(w, r, "", info.Mtime, f)
}

// HandleZip is GET /api/files/zip?vol=&paths=a&paths=b: the selected files
// and folders as one archive, streamed without compression (zip.Store) so a
// Raspberry Pi can keep up with the network.
func (s *Service) HandleZip(w http.ResponseWriter, r *http.Request) {
	vol, err := s.volumes.Resolve(r.Context(), r.URL.Query().Get("vol"), false)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	paths, err := queryPaths(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// Check everything exists before the first byte: after that, an error
	// can no longer become a proper error response.
	for _, p := range paths {
		if _, err := vol.FS.Stat(p); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	name := "files.zip"
	if len(paths) == 1 {
		_, base := names.Split(paths[0])
		name = base + ".zip"
	}
	SetUserContentHeaders(w, name, false)
	w.Header().Set("Content-Type", "application/zip")

	zw := zip.NewWriter(w)
	seen := map[string]bool{}
	for _, p := range paths {
		err := vol.FS.Walk(p, func(rel string, info storage.Info, open func() (*os.File, error)) error {
			if seen[rel] {
				return nil // the same name selected twice (e.g. a folder and its child)
			}
			seen[rel] = true
			hdr := &zip.FileHeader{Name: rel, Method: zip.Store, Modified: info.Mtime}
			if info.IsDir {
				hdr.Name += "/"
				_, err := zw.CreateHeader(hdr)
				return err
			}
			f, err := open()
			if err != nil {
				return err
			}
			defer f.Close()
			out, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, f)
			return err
		})
		if err != nil {
			// Abort the connection: a cut-off download is visibly broken,
			// whereas a tidy end would look like a complete archive.
			s.log.Warn("files: zip aborted", "err", err)
			panic(http.ErrAbortHandler)
		}
	}
	if err := zw.Close(); err != nil {
		panic(http.ErrAbortHandler)
	}
}
