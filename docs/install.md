# Installing Nook

Nook runs on a Raspberry Pi 5 with an SSD (any 64-bit Linux machine works) and is reached
only through [Tailscale](https://tailscale.com). There is no port to open on your router,
no domain and no certificate to manage.

The main path below takes about ten minutes. The appendices cover HTTPS inside the
tailnet, public transfer links, running without Docker, and disk encryption.

## What you need

- A Raspberry Pi 5 running a 64-bit OS (Raspberry Pi OS or Debian 12+), with the SSD
  mounted, for example at `/srv`.
- A Tailscale account. Protect it with two-factor authentication at your identity
  provider: whoever can add a device to your tailnet can reach Nook's login page.
- This repository on the Pi (`git clone`, or copy it over).

## 1. Tailscale and Docker on the Pi

```sh
curl -fsSL https://tailscale.com/install.sh | sh
sudo tailscale up                 # prints a link: open it and sign in

curl -fsSL https://get.docker.com | sh
```

In the Tailscale admin console, check that **MagicDNS** is on (DNS page). It gives the Pi
a name, used below as `pi`: run `tailscale status` to see the real one. Every device that
should use Nook needs Tailscale installed and signed in to the same tailnet.

## 2. The data directory

Everything Nook stores lives in one directory on the SSD. The container runs as user
65532 and refuses to start unless the directory belongs to it and nobody else can read it.

```sh
sudo mkdir -p /srv/nook
sudo chown -R 65532:65532 /srv/nook
sudo chmod 700 /srv/nook
```

## 3. Settings

```sh
cd deploy
cp nook.env.example nook.env
```

Edit `nook.env` and set `NOOK_PRIVATE_URL` to the address people will type, with the
Pi's Tailscale name: `http://pi:8080`. It is used in transfer links and in the command
that connects a computer for sync. Everything else can stay as it is; the file explains
each setting.

## 4. Start

```sh
sudo docker compose up -d --build
```

The first run builds the image on the Pi, which takes a few minutes; later starts are
immediate. `sudo docker compose ps` should show the container as `healthy` within half a
minute. If it restarts instead, `sudo docker compose logs nook` says why in its last line
(usually the owner or mode of `/srv/nook`).

To build elsewhere instead: `make image` on a faster machine, then
`docker save nook:latest | ssh pi sudo docker load`, and start with
`sudo docker compose up -d`.

## 5. The first administrator

There are no default credentials. Create the first account from the command line; it asks
for a password (at least 8 characters, and not a common one):

```sh
sudo docker compose exec -it nook nookd admin create --username alice --admin
```

## 6. Open it

From any device on your tailnet: **http://pi:8080**. Sign in, then:

- **Admin › Users** creates the other accounts. Each new user gets a temporary password
  that you pass on; they choose their own at the first sign-in.
- **Admin › Shared spaces** creates folders several people use together.
- **Sync** shows how to connect a computer (see "Connecting a computer" below).

That is the whole installation. Before you put anything in it that you cannot lose, set
up backups: [operations.md](operations.md).

## Connecting a computer (sync)

`nook-sync` is one small program for Linux and Windows. Build it with `make release`
(the files appear in `dist/`) and copy the one for the computer to it. Then, on that
computer:

```sh
nook-sync up http://pi:8080
```

It prints an address and a short code. Open the address, check that the page shows the
same code, and confirm. From then on it runs in the background and starts by itself when
you log in. Which folders are synced is chosen on the **Sync** page of the website; they
appear under `~/Nook` (`%USERPROFILE%\Nook` on Windows).

`nook-sync status` shows what it is doing. `nook-sync down` disconnects the computer and
keeps the files.

## The firewall (recommended)

`deploy/nftables.conf` closes the Pi to everything except Tailscale: Nook and SSH answer
only on the tailnet. Read the warning at the top of the file before enabling it, since it
also closes SSH from your home network.

```sh
sudo cp deploy/nftables.conf /etc/nftables.conf
sudo nft -c -f /etc/nftables.conf     # checks the file, changes nothing
sudo systemctl enable --now nftables
```

---

## Appendix A: HTTPS inside the tailnet

Tailscale already encrypts everything between your devices, so this is optional. It is
worth doing if you want the browser's padlock, or features browsers reserve for HTTPS
(one-click "Copy link" without the fallback, for instance).

1. In the Tailscale admin console, enable **HTTPS certificates** (DNS page).
2. On the Pi:

   ```sh
   sudo tailscale serve --bg --https=443 http://127.0.0.1:8080
   ```

3. In `nook.env`:

   ```sh
   NOOK_PRIVATE_URL=https://pi.your-tailnet.ts.net
   NOOK_TRUSTED_PROXY=127.0.0.1/32
   ```

   then `sudo docker compose up -d`. `NOOK_TRUSTED_PROXY` is what lets Nook mark its
   session cookie `Secure` when Tailscale says the request came over HTTPS.

One thing changes: every request now reaches Nook from `127.0.0.1`, so the audit log
shows that address for everybody, and the per-address limit on failed sign-ins counts all
users together (the per-username limit is unaffected). The plain `http://pi:8080` address
keeps working next to the HTTPS one.

## Appendix B: Public transfer links (Tailscale Funnel)

Out of the box, a transfer link works for people on your tailnet. To send a link to
anyone on the internet, Nook has a second, separate listener that serves **only** the
transfer pages: no login page, no files, no API except the link's own.

1. Enable Funnel for the Pi in your tailnet policy (the Tailscale docs call this the
   `funnel` node attribute), and HTTPS certificates as in Appendix A.
2. In `nook.env`:

   ```sh
   NOOK_PUBLIC_ADDR=127.0.0.1:8081
   NOOK_PUBLIC_URL=https://pi.your-tailnet.ts.net:8443
   NOOK_TRUSTED_PROXY=127.0.0.1/32
   ```

   and `sudo docker compose up -d`. Nook refuses to start if `NOOK_PUBLIC_ADDR` is not a
   loopback address: the public listener is only ever reached through Funnel.
3. On the Pi:

   ```sh
   sudo tailscale funnel --bg --https=8443 http://127.0.0.1:8081
   ```

New links then use the public address. **Point Funnel at port 8081 and never at 8080**:
8080 is the whole application, and Nook trusts connections from the Pi itself.
`tailscale funnel status` shows what is exposed; `sudo tailscale funnel --https=8443 off`
closes it again, and existing links go back to working on the tailnet only.

## Appendix C: Without Docker

For a machine where you would rather not run Docker. You get the same server as a
systemd service with the same restrictions (its own user, read-only system, no
privileges, 512 MB memory limit).

```sh
make release                                    # on any machine with Go and Node
sudo deploy/install.sh dist/nookd-linux-arm64   # on the Pi; nookd-linux-amd64 on a PC
```

The script creates the user `nook`, the data directory `/srv/nook`, the settings file
`/etc/nook/nook.env` (set `NOOK_PRIVATE_URL` there) and the service `nookd`. Then:

```sh
sudo -u nook env NOOK_DATA_DIR=/srv/nook nookd admin create --username alice --admin
sudo systemctl restart nookd        # after editing /etc/nook/nook.env
journalctl -u nookd -f              # the log
```

To upgrade, run the script again with the new binary. It never touches the data or the
settings file. Wherever this documentation says `sudo docker compose exec nook nookd …`,
use `sudo -u nook env NOOK_DATA_DIR=/srv/nook nookd …`, and `/srv/nook` where it says
`/data`.

## Appendix D: Disk encryption (LUKS)

Nook stores files as plain files, which is what makes backup and recovery simple. If the
Pi or its SSD could be stolen, encrypt the SSD's partition with LUKS and put `/srv/nook`
on it. Nook needs no setting for this.

In outline, for an **empty** partition (this erases it):

```sh
sudo cryptsetup luksFormat /dev/sdX1
sudo cryptsetup open /dev/sdX1 nookdata
sudo mkfs.ext4 /dev/mapper/nookdata
sudo mount /dev/mapper/nookdata /srv
```

The trade-off is at boot. Either someone types the passphrase after every restart
(Nook stays down until then: a power cut at night means no Nook until morning), or the
key is stored on the Pi's SD card, which protects a stolen SSD but not a stolen Pi.
Choose knowingly, keep the passphrase somewhere that is not the Pi, and remember that
encryption does nothing against someone who gets into the running system.
