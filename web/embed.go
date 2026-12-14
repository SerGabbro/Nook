// Package web exposes the built frontend (web/dist) to the Go build.
//
// An embed directive cannot reach outside its own directory, so this tiny package
// lives next to the frontend sources; internal/webui does the serving.
// Run `make web` first: dist/ must exist for the server to compile.
package web

import "embed"

// Dist holds dist/app (private SPA) and dist/public (transfer pages).
//
//go:embed all:dist
var Dist embed.FS
