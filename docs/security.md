# Security

What Nook protects, how, and what it deliberately does not. Written for whoever runs
the server and wants to know what they are relying on.

## The model in one paragraph

Nook speaks plain HTTP and is reachable only through Tailscale. Tailscale (WireGuard)
encrypts the traffic and decides which devices can connect at all; Nook checks the
address of every client against the Tailscale ranges and refuses everyone else before
looking at the request. Behind that outer gate there is an ordinary login. Files are
stored as plain files; each user's are behind one permission check that administrators
do not pass either.

## What it protects against

| Threat | Protection |
|---|---|
| Attackers on the internet | Nook answers only clients inside `NOOK_ALLOWED_NETS` (Tailscale's ranges by default) and loopback. Nothing is exposed unless you enable Funnel, and then only the transfer pages (below). |
| Eavesdropping | WireGuard encrypts all tailnet traffic. |
| Password guessing | Argon2id (64 MiB, 3 passes). Failed sign-ins back off per address and per username, up to 15 minutes. Passwords need 8 characters and are checked against a list of common ones. The same answer for a wrong password, an unknown user and a disabled account. |
| Stolen database | It holds only hashes: of passwords (Argon2id), and of session, device and link tokens (SHA-256 of 256 random bits). See "Transfer links" for the one key that is not in the database. |
| Cross-site attacks (XSS, CSRF) | A strict Content-Security-Policy with no inline scripts or styles; session cookies are `HttpOnly` and `SameSite=Strict`; cross-origin requests that change anything are refused (`http.CrossOriginProtection`). |
| A malicious uploaded file | User files are served with `Content-Security-Policy: sandbox` and are shown in the browser only if they are images (not SVG), PDF, plain text, audio or video. Everything else, HTML and SVG included, is a download. |
| Users reading each other's files | Every file operation goes through one function that checks "is this the user's own volume, or a space they are a member of" and then confines the operation to that volume's directory with `os.Root`. A test matrix runs every endpoint as owner, other user, view-only member, non-member and administrator. |
| Path tricks (`../`, symlinks, odd names) | `os.Root` cannot be escaped by a path; symlinks on disk are never followed or listed; names are validated by one shared function, fuzz-tested, on the server and in the sync daemon. |
| Guessing a transfer link | 256-bit tokens; wrong link passwords back off and are capped per link. Expired, revoked, used-up and unknown links all give the same answer. |
| Someone else's computer being connected to your account | `nook-sync up` shows a code in the terminal; the approval page shows the same code and asks you, signed in, to confirm. |
| A compromised server reaching into a synced computer | The daemon touches one directory (`~/Nook`), chosen on the computer and opened with `os.Root`. Folder names sent by the server are validated; a server cannot make it read `~/.ssh` or write outside the root. |
| Losing data through sync | Every change a device sends names the version it replaces; a mismatch becomes a conflict copy, never an overwrite. Edits win over deletions. Files a device deletes go to the server's trash. A device that suddenly wants to delete most of a folder is paused until you confirm. |

## What it does not protect against

These are accepted for the beta. Know them.

- **Anyone who can join your tailnet** reaches the login page. They still need a Nook
  password, but the outer gate is your Tailscale account: secure it with two-factor
  authentication at the identity provider, and review the devices in your tailnet.
- **Your home network, if you add it to `NOOK_ALLOWED_NETS`.** That traffic is plain
  HTTP: passwords and files cross the LAN unencrypted.
- **Root or physical access to the Pi.** Files are stored in the clear. Encrypting the
  disk (install.md, Appendix D) covers a stolen disk, not a compromised running system.
- **A malicious administrator.** An administrator cannot open other people's files in
  Nook, but can reset a password and sign in as that user. The reset is recorded in the
  audit log and the user is told at their next sign-in. Whoever has a shell on the Pi can
  read everything regardless.
- **Malware on a synced computer.** It can change the files in `~/Nook`, and sync will
  faithfully carry the changes to the server. The trash (30 days) is the recovery path.
- **Anything the Pi runs besides Nook.** Nook trusts loopback: a local process can talk
  to it as a tailnet device could, and still needs a password.

## Accounts and sessions

- Accounts are created by an administrator; there is no self-registration and there are
  no default credentials. The first administrator is created on the command line.
- New and reset passwords are temporary: they are shown once to the administrator and
  must be replaced at the first sign-in. Nothing else works until they are.
- A session is a random 256-bit cookie, stored hashed. It ends after 7 days without use
  or 30 days in total. Changing a password, a reset, disabling an account or changing
  its role ends all of that user's sessions. **Settings** lists the signed-in browsers
  and can sign any of them out.
- There is no second factor in Nook. Tailscale is the first gate; put the second factor
  there.

## Sync devices

- A device has one token, issued once at approval and stored hashed. It opens the sync
  API only: not the files API, not the website. A browser session, likewise, is never
  accepted as a device.
- Changing or resetting a password does **not** disconnect devices. If a computer is
  lost, remove it on the **Sync** page: its token stops working immediately. The files
  already on it stay on it.
- Every sync request re-checks that the device is not revoked, the folder is still
  mapped, and the user can still write to the volume. Removing someone from a shared
  space stops their devices' sync of that space at once.

## Transfer links

- A link's token is derived from a key kept in `transfer.key` in the data directory
  (HMAC-SHA256 of the link's ID). The database stores only the token's hash. This is what
  lets the owner copy a link again later without the server storing it; the cost is that
  someone holding **both** the database and `transfer.key` can reconstruct the links.
  Both files are in the same directory with the same permissions, so in practice that is
  the same person. Losing the key does not break existing links; they just cannot be
  shown again.
- A password-protected link sets a one-hour cookie bound to that one link.
- Every download of a single file counts toward the link's limit, partial ones included.
  A counted download sets a 24-hour cookie bound to that file, so the same browser can
  resume it for free; a request that only asks for headers is free too.
- People using a receive link can upload and nothing else: they cannot list or read what
  others sent.

## The public listener (Funnel)

Off by default. When enabled, it is a second HTTP server with its own, short route table:
the two transfer pages and `/api/public/…`. The login page, the files API and the admin
API do not exist there; a test requests every private route on the public listener and
expects 404. It binds to loopback only, and Nook refuses to start otherwise.

Behind Funnel, Nook takes the visitor's address from `X-Forwarded-For`, and only from a
proxy listed in `NOOK_TRUSTED_PROXY`. Tailscale's proxy overwrites that header with the
connection's source address (checked in Tailscale's source on 2026-11-11; its
documentation does not promise it). If that address ever turned out to be a relay's and
not the visitor's, per-address limits would act per relay, and the per-link limits (100
password attempts an hour) would be what still holds. On the private listener the header
is never trusted.

## The audit log

Sign-ins and failures, password changes and resets, session and device changes, sync
folder changes, shared-space and user administration, transfer creation, downloads and
uploads are recorded with time, user and address. Users see their own entries in
**Settings**, administrators see all in **Admin › Activity**. Entries are never changed
or deleted, and outlive the accounts they refer to. Tokens, passwords and cookies are
never written to the audit log or the server log.

## Hardening of the process

- **Docker:** runs as an unprivileged user (65532) in an image with no shell and no
  package manager, read-only root filesystem, all capabilities dropped,
  `no-new-privileges`, memory and process limits. Base images are pinned by digest.
- **Without Docker:** the systemd unit confines it likewise (own user, read-only system,
  no capabilities, system-call filter, one writable directory).
- **Files on disk:** the data directory is `0700`, files `0600`. Nook checks the
  directory's owner and mode at start and refuses to run otherwise.
- **Dependencies:** four Go modules beyond the standard library and three runtime
  packages in the frontend (see `go.mod` and `web/package.json`). `make lint` runs
  `govulncheck` and `npm audit`.

## Known gaps

- Inline PDF viewing and the sandbox policy on user files have not been checked together
  in every browser. A browser may refuse to display a sandboxed PDF; "Download" always
  works.
- Nook has had no external security review.

## Reporting a problem

A problem with your own server: keep the server log (`sudo docker compose logs nook`) and the audit log, and note the
version (**Admin › System**). A vulnerability in Nook itself: report it privately as described in
[SECURITY.md](../SECURITY.md), not in a public issue.
