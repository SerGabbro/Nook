package webui

import (
	"io/fs"
	"net/http"
	"strings"

	"nook/web"
)

// Asset URL prefixes. They differ so both builds can be mounted on the
// private mux while the public mux only exposes PublicAssetsPrefix.
const (
	AppAssetsPrefix    = "/assets/"
	PublicAssetsPrefix = "/p-assets/"
)

// AppIndex serves the private SPA shell for any client-side route.
func AppIndex() http.Handler { return index("dist/app/app.html") }

// PublicIndex serves the shell of the public transfer pages.
func PublicIndex() http.Handler { return index("dist/public/public.html") }

// AppAssets serves the hashed assets of the private SPA under AppAssetsPrefix.
func AppAssets() http.Handler { return assets("dist/app/assets", AppAssetsPrefix) }

// PublicAssets serves the hashed assets of the public pages under PublicAssetsPrefix.
func PublicAssets() http.Handler { return assets("dist/public/p-assets", PublicAssetsPrefix) }

// ThemeScript serves theme.js, the tiny blocking script that sets the theme
// before first paint. It is an external file because the CSP forbids inline
// scripts. Both builds ship an identical copy.
func ThemeScript() http.Handler {
	body := mustRead("dist/public/theme.js")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(body)
	})
}

func index(name string) http.Handler {
	body := mustRead(name)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// The shell references hashed assets, so it must always be revalidated.
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(body)
	})
}

func assets(dir, prefix string) http.Handler {
	sub, err := fs.Sub(web.Dist, dir)
	if err != nil {
		panic(err)
	}
	files := http.StripPrefix(prefix, http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r) // no directory listings
			return
		}
		// File names contain a content hash, so they can be cached forever.
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		files.ServeHTTP(w, r)
	})
}

func mustRead(name string) []byte {
	b, err := web.Dist.ReadFile(name)
	if err != nil {
		panic("webui: " + name + " missing from the embedded frontend; run `make web`")
	}
	return b
}
