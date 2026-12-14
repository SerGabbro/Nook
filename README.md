<p align="center"><img src="web/src/lib/assets/nook.svg" width="96" alt=""></p>

# Nook

**A small self-hosted cloud for a family or a small team, on a Raspberry Pi.** Files in the browser,
links to send and receive files, and folders kept in sync on your computers. Reached only through
[Tailscale](https://tailscale.com): no port to open, no domain, no certificate.

- **Cloud.** A web file manager: a personal space for each user, shared spaces with members who can
  read or also write, trash, search by name, uploads that resume after a dropped connection.
- **Transfers.** Send links, like WeTransfer, with expiry, password and download limit. Receive links,
  to collect files from someone without an account.
- **Sync.** `nook-sync`, a small daemon for Linux and Windows. `nook-sync up http://pi:8080`, approve
  in the browser, then choose the folders on the website. The server is the source of truth, and a
  safety brake stops a cycle that would delete too much.
- **Admin.** Accounts (no self-registration, no default password), spaces, disk use, and an audit log.

> **Beta.** Nook is meant for 2–10 people you know. It has had no external security review.

## Is it for me?

It is for one machine on your [tailnet](https://tailscale.com/kb/1136/tailnet): a Raspberry Pi 5 with an
SSD, or any 64-bit Linux box. It is not a Nextcloud replacement: there are no previews, no file
versions, no calendar, no mobile app, no WebDAV, and the sync daemon has no macOS client.

## Install

Docker on the Pi, about ten minutes: [docs/install.md](docs/install.md).

```sh
git clone <this repository> nook && cd nook/deploy
cp nook.env.example nook.env          # set NOOK_PRIVATE_URL
sudo docker compose up -d --build     # data in /srv/nook, see the install guide
sudo docker compose exec -it nook nookd admin create --username alice --admin
```

Backups, upgrades and recovery: [docs/operations.md](docs/operations.md).
Running without Docker: appendix C of the install guide.

## How it is built

| Part | What it is |
| --- | --- |
| `cmd/nookd`, `internal/` | the server: one static Go binary with the website embedded, SQLite, no cgo |
| `cmd/nook-sync`, `internal/agent` | the sync daemon (systemd user unit on Linux, scheduled task on Windows) |
| `web/` | Svelte 5 + TypeScript frontend, built by Vite into `web/dist` and embedded in `nookd` |
| `deploy/` | Docker Compose file, settings template, systemd unit, nftables firewall |
| `docs/` | installation, operations, [security model](docs/security.md), [sync protocol](docs/sync-protocol.md) |

The container runs as a non-root user on a read-only root, with no capabilities and no shell.

## Development

Go 1.27.5 or newer and Node 22 or newer.

```sh
make web       # frontend → web/dist (needed before build and test)
make test      # Go tests, including a sync scenario suite with real server and daemons
make lint      # gofmt, go vet, staticcheck, govulncheck, svelte-check, npm audit
make build     # bin/nookd, bin/nook-sync
make release   # dist/: nook-sync for Linux and Windows, nookd for Linux, SHA256SUMS
make image     # multi-arch Docker image (linux/arm64, linux/amd64)
make image-local  # image for this machine only, loaded as nook:latest
```

## Known limits

- Not yet tested on real machines: `nook-sync` on Windows, the install without Docker (`deploy/install.sh`),
  the firewall file (`deploy/nftables.conf`), public links through Tailscale Funnel, and a restore with restic.
- Inline PDF viewing and the sandbox policy on user files may not work together in every browser;
  "Download" always works.
- A restore from backup brings back files deleted after the backup was taken.
- The file list is not virtualized, and the Sync page polls every five seconds.
- One `nook-sync` daemon per user account on a computer.

More in [docs/security.md](docs/security.md#known-gaps). Changes between versions: [CHANGELOG.md](CHANGELOG.md).
To report a vulnerability, see [SECURITY.md](SECURITY.md).

## License

GNU Affero General Public License, version 3 or later. See [LICENSE](LICENSE).
If you run a modified Nook for other people, you must offer them its source code.

The code has not been audited by an independent expert.
