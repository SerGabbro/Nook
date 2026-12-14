#!/bin/sh
# Installs Nook without Docker: the nookd binary, a locked-down systemd
# service and a data directory. Run it again to upgrade: it replaces the
# binary and the unit and never touches your data or your settings.
#
#   make release                                   # on any machine with Go and Node
#   sudo deploy/install.sh dist/nookd-linux-arm64  # on the Pi (amd64 elsewhere)
#
# See docs/install.md, "Without Docker".
set -eu

DATA_DIR=/srv/nook
ENV_FILE=/etc/nook/nook.env
here=$(dirname "$0")

die() {
	echo "install.sh: $*" >&2
	exit 1
}

[ "$(id -u)" -eq 0 ] || die "run me as root (sudo $0 $*)"
[ $# -eq 1 ] || die "usage: $0 path/to/nookd-linux-<arch>"
binary=$1
[ -f "$binary" ] || die "$binary: no such file (build it with: make release)"
[ -f "$here/nookd.service" ] || die "nookd.service not found next to this script"
command -v systemctl >/dev/null || die "this script needs systemd"
# A binary for the wrong architecture would only fail later, as a service
# that never starts.
"$binary" version >/dev/null 2>&1 || die "$binary does not run on this machine (wrong architecture?)"

if ! id nook >/dev/null 2>&1; then
	useradd --system --home-dir "$DATA_DIR" --no-create-home --shell /usr/sbin/nologin nook
	echo "Created the system user 'nook'."
fi

fresh=yes
[ -e "$DATA_DIR/nook.db" ] && fresh=no
install -d -o nook -g nook -m 0700 "$DATA_DIR"
# Stop before replacing the binary of a running service.
systemctl stop nookd.service 2>/dev/null || true
install -o root -g root -m 0755 "$binary" /usr/local/bin/nookd
install -o root -g root -m 0644 "$here/nookd.service" /etc/systemd/system/nookd.service

if [ ! -e "$ENV_FILE" ]; then
	install -d -o root -g root -m 0755 "$(dirname "$ENV_FILE")"
	install -o root -g root -m 0644 "$here/nook.env.example" "$ENV_FILE"
	echo "Wrote $ENV_FILE: set NOOK_PRIVATE_URL in it to this machine's Tailscale name."
fi

systemctl daemon-reload
systemctl enable --now nookd.service
echo "nookd $(/usr/local/bin/nookd version) is installed and running."

if [ "$fresh" = yes ]; then
	cat <<MSG

Next, create the first administrator:

    sudo -u nook env NOOK_DATA_DIR=$DATA_DIR nookd admin create --username YOURNAME --admin

then open http://<this machine's Tailscale name>:8080
MSG
fi
