# Security

## Reporting a problem

Please do not open a public issue for a vulnerability. Use GitHub's private vulnerability reporting on this repository and
include the steps to reproduce it, the version (**Admin › System**) and, if you can, the relevant part of the server log.
There is no bounty.

Only the latest release is supported: fixes are not backported.

## What Nook protects against, and what it does not

The security model, the threats it covers, the hardening of the process and the known gaps are described in
[docs/security.md](docs/security.md). In short: Nook is reached only through Tailscale, every user sees only their own files
and the spaces they belong to, and the container runs without privileges. It has had no external security review.
