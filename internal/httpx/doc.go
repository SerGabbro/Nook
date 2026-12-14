// Package httpx holds the HTTP plumbing shared by every handler: the
// middleware chain (panic recovery, request IDs, the IP allowlist, security
// headers, logging), JSON helpers and the uniform error format.
package httpx
