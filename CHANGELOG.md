# Changelog

## 0.1.0 (2026-12-14)

First public release, a beta.

- **Cloud**: a personal space for every user, shared spaces with read-only or read/write members, trash, search by name,
  resumable uploads, folders downloaded as zip.
- **Transfers**: send links with expiry, password and download limit; receive links whose files wait in an inbox until
  they are saved into the cloud.
- **Sync**: `nook-sync` for Linux and Windows, enrolled from the browser and configured on the Sync page, with a safety
  brake against mass deletions.
- **Admin**: overview, users, spaces, activity log, system page; `nookd admin` on the command line, with online backups.
- Docker image for linux/arm64 and linux/amd64: non-root, read-only, no capabilities.
