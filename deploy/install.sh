#!/bin/sh
# PiBod install / base setup for DietPi (Debian 13 trixie, arm64). Idempotent: safe to re-run.
# Usage (as root): DATA=/mnt/data sh install.sh [path/to/pibod-binary]
# It never formats, partitions or mounts disks: mount the data disk first (UUID=, nofail in fstab).
set -eu

DATA="${DATA:-/mnt/data}"
BIN="${1:-}"
HERE="$(cd "$(dirname "$0")" && pwd)"

[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }
mountpoint -q "$DATA" || { echo "$DATA is not a mounted data disk" >&2; exit 1; }

echo "== DietPi: no automatic DietPi updates, apt updates notify-only"
sed -i 's/^CONFIG_CHECK_DIETPI_UPDATES=.*/CONFIG_CHECK_DIETPI_UPDATES=0/; s/^CONFIG_CHECK_APT_UPDATES=.*/CONFIG_CHECK_APT_UPDATES=1/' /boot/dietpi.txt

echo "== journald volatile (logs stay in RAM)"
mkdir -p /etc/systemd/journald.conf.d
printf '[Journal]\nStorage=volatile\nRuntimeMaxUse=32M\n' > /etc/systemd/journald.conf.d/pibod.conf
systemctl restart systemd-journald

echo "== memory cgroup (Pi kernel default is off; Docker needs it for container RAM stats/limits, applies after reboot)"
CMDLINE=/boot/firmware/cmdline.txt
if [ -f "$CMDLINE" ] && ! grep -q 'cgroup_enable=memory' "$CMDLINE"; then
	cp -a "$CMDLINE" "$CMDLINE.pibod-bak"
	sed -i '1 s/$/ cgroup_enable=memory/' "$CMDLINE"
	echo "   reboot needed for the memory cgroup"
fi

echo "== data disk layout (existing files are left alone)"
mkdir -p "$DATA/docker" "$DATA/stacks" "$DATA/backups/system" "$DATA/restore" "$DATA/pibod/tmp" "$DATA/pibod/restic-cache" "$DATA/pibod/docker-config"

echo "== Docker (official apt repo), data-root on the data disk"
mkdir -p /etc/docker
if [ ! -f /etc/docker/daemon.json ]; then
	printf '{\n  "data-root": "%s/docker",\n  "log-driver": "local"\n}\n' "$DATA" > /etc/docker/daemon.json
fi
if ! command -v docker >/dev/null; then
	apt-get update
	apt-get install -y ca-certificates curl
	install -m 0755 -d /etc/apt/keyrings
	curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc
	chmod a+r /etc/apt/keyrings/docker.asc
	. /etc/os-release
	echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian $VERSION_CODENAME stable" > /etc/apt/sources.list.d/docker.list
	apt-get update
	apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
fi

echo "== Docker and Samba only start with the data disk mounted (never write to the SD card instead)"
for svc in docker smbd; do
	mkdir -p "/etc/systemd/system/$svc.service.d"
	printf '[Unit]\nRequiresMountsFor=%s\n' "$DATA" > "/etc/systemd/system/$svc.service.d/pibod-data.conf"
done
systemctl daemon-reload

echo "== Samba, smartmontools, restic (apt, never dietpi-software for Samba)"
apt-get install -y samba smartmontools restic

echo "== Samba base config: PiBod owns only pibod-global.conf and pibod-shares.conf"
touch /etc/samba/pibod-global.conf /etc/samba/pibod-shares.conf
if ! grep -q 'pibod-global.conf' /etc/samba/smb.conf; then
	cp -a /etc/samba/smb.conf /etc/samba/smb.conf.dist
	cat > /etc/samba/smb.conf <<'EOF'
# Managed layout: PiBod writes only the two included files. Edit shares in the PiBod UI.
[global]
   server role = standalone server
   server min protocol = SMB2
   disable netbios = yes
   smb ports = 445
   log level = 1
   logging = systemd
   include = /etc/samba/pibod-global.conf
   include = /etc/samba/pibod-shares.conf
EOF
	testparm -s >/dev/null
	systemctl disable --now nmbd 2>/dev/null || true
	systemctl restart smbd
fi

echo "== users: pibod (service), pibod-share (owner of shared files)"
id pibod >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin pibod
usermod -aG docker,video pibod
id pibod-share >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin pibod-share
# the file browser manages share folders too (they're group-writable pibod-share)
usermod -aG pibod-share pibod
chown pibod:pibod "$DATA/stacks" "$DATA/backups" "$DATA/backups/system" "$DATA/restore" "$DATA/pibod" "$DATA/pibod/tmp" "$DATA/pibod/restic-cache" "$DATA/pibod/docker-config"

echo "== config dir (setgid so rewritten config keeps group pibod)"
install -d -m 2770 -o root -g pibod /etc/pibod
if [ ! -f /etc/pibod/config.yaml ]; then
	printf 'listen: ":80"\ndata_roots:\n  - %s\npassword_hash: ""\n' "$DATA" > /etc/pibod/config.yaml
fi
# v0.9 used :8080; the dashboard now lives on plain http://<pi>/
sed -i -E 's/^listen: "?:8080"?$/listen: ":80"/' /etc/pibod/config.yaml
chown root:pibod /etc/pibod/config.yaml
chmod 0660 /etc/pibod/config.yaml

echo "== root helper"
install -d -m 0755 /usr/local/lib/pibod
install -m 0755 -o root -g root "$HERE/pibod-helper" /usr/local/lib/pibod/pibod-helper

echo "== sudoers allow-list"
install -m 0440 "$HERE/sudoers" /etc/sudoers.d/pibod.tmp
visudo -c -f /etc/sudoers.d/pibod.tmp
mv /etc/sudoers.d/pibod.tmp /etc/sudoers.d/pibod

if [ -n "$BIN" ]; then
	echo "== binary + service"
	install -m 0755 "$BIN" /usr/local/bin/pibod
	install -m 0644 "$HERE/pibod.service" /etc/systemd/system/pibod.service
	systemctl daemon-reload
	systemctl enable pibod
	systemctl restart pibod
fi

echo "done. Set the admin password with: sudo pibod passwd"
