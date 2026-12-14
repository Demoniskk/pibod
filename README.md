# PiBod

A small, local-only NAS dashboard for a Raspberry Pi running DietPi. One Go binary serves an embedded Astro UI and a JSON API. Samba does the file sharing, Docker runs containers, restic makes backups. PiBod is the glue and the UI.

**Pages:** Overview (live CPU/RAM/temp/throttling/network, backup status) · Disks (usage, SMART, I/O, mount/unmount/format) · Docker (containers, logs, images) · Stacks (compose editor) · Files (sandboxed browser) · Backups (system + restic) · SMB (shares, users, sessions).

## Build and deploy (from the Windows PC)

Requirements: Go, Node.js, OpenSSH, key-based SSH access to `dietpi@192.168.0.50`.

```powershell
cd web; npm install; cd ..
.\deploy.ps1          # builds the UI + arm64 binary, copies it, runs deploy/install.sh on the Pi
```

To deploy a release: `git checkout v0.9.0; .\deploy.ps1`.

`deploy/install.sh` is idempotent and holds the whole base setup: DietPi update settings, volatile journald, memory cgroup, Docker (official repo, `data-root` on the data disk), Samba/smartmontools/restic via apt, the `pibod` and `pibod-share` users, config dir, root helper, sudoers, systemd unit. It never formats, partitions or mounts disks.

Then set the admin password on the Pi: `sudo pibod passwd`. Open `http://192.168.0.50:8080`.

## Disaster recovery

Fresh SD card with DietPi → mount the data disk (`UUID=… /mnt/data ext4 noatime,nofail 0 2` in fstab) → `.\deploy.ps1` → log in → Backups → **Upload backup…** → pick the latest system backup (from the PC, or from `/mnt/data/backups/system/`) → review the changes → **Restore**. SMB users are recreated and keep their passwords (Samba's `passdb.tdb` is in the backup).

Keep a copy of each restic **repository password** outside the Pi. Without it the data backups can't be read.

## Security model

- LAN only, port 8080. For remote access use Tailscale/WireGuard; never port-forward.
- One admin login: Argon2id (128 MiB, t=3, p=2), session cookie `HttpOnly; SameSite=Strict`, CSRF header on every change, 5 logins/min per IP, at most 2 hashes at once. Every API route except login needs a session.
- The service runs as the unprivileged `pibod` user (in the `docker` group, which is root-equivalent: treat the admin password like a root password).
- Root work goes through `/usr/local/lib/pibod/pibod-helper` (`pibod helper …`) with fixed subcommands. It validates every argument itself, re-checks the boot disk, generates Samba config from structured settings (raw config text never crosses the sudo boundary), and only touches Linux users marked `pibod-smb`. `deploy/sudoers` allows just this helper, `smartctl -a -j`, and restic (needed to read Docker volumes).
- The boot device (SD card) is detected at runtime and blocked in the backend and the helper.
- The file browser uses `os.Root`, so `../`, absolute paths and symlinks pointing outside the data folders are refused. Downloads are served with a sandbox CSP.

## Development

```powershell
go test ./...                 # parsers, sandboxing, Samba golden files, scheduler, backups
cd web; npm run dev           # UI on :4321, proxies /api to a local pibod on :8080
```

Samba golden files: `go test ./internal/smb -run TestGolden -update`, then review the diff.

## Known limits

- Symlinks with absolute targets inside the data folders show as broken in the file browser (`os.Root` refuses them). Relative symlinks work.
- Moving files between two different data disks isn't supported.
- Existing folders (e.g. `/mnt/data/Media`) stay owned by their current user. Use **Fix permissions…** on a share to hand them to `pibod-share` so SMB users and the file browser can write.
- restic over SFTP uses root's SSH keys on the Pi.
