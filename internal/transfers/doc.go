// Package transfers implements send links (files offered for download) and
// receive links (a page where others upload into one of my folders). The
// management API is private; the handlers under /api/public/ are the only
// part of Nook that the public listener exposes, so they trust nothing but
// the token in the URL.
package transfers
