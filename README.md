# PiBod

A small, local-only NAS dashboard for a Raspberry Pi running DietPi. One Go binary serves an embedded Astro UI and a JSON API. Samba does the file sharing, Docker runs containers, restic makes backups. PiBod is the glue and the UI. There is no Node runtime, database or reverse proxy on the Pi.

**Why "PiBod"?** *Pi* is for the Raspberry Pi. *Bod* is Norwegian for a storage shed, the little room where you keep your stuff. PiBod is a storage shed on a Raspberry Pi.

Open it at `http://<pi-address>/`, using the Pi's IP or hostname.

> **Status: pre-alpha.** PiBod is a personal project that has run on one Raspberry Pi. It has not had an outside security review. It manages Docker, disks and Samba with root rights, so keep it on your local network: never expose it to the internet. Use it at your own risk.

| Page | What it does |
|---|---|
| **Overview** | Live CPU per core, load, RAM/swap, SoC temperature, throttling/undervoltage, network per interface; last backup per job (red when overdue) |
| **Disks** | Usage, live I/O, SMART health/temperature/hours; mount, unmount, add to fstab, format (data disks only) |
| **Docker** | Containers with CPU/RAM, start/stop/restart/remove, live logs; images: pull, prune; volumes |
| **Stacks** | Compose editor (YAML highlighting, validated before save, `.bak` kept); up/down/pull/restart with live output |
| **Files** | Browse the data disk: upload (large files, progress), download, preview, edit text, rename, move, delete |
| **Backups** | Nightly system backup (config, stacks, Samba, fstab…); restic jobs for folders and Docker volumes; browse snapshots and restore |
| **SMB** | Network shares (guest or per-user, read or read/write, recycle bin), SMB users, live sessions |

## First steps

1. **Change the admin password** (on the Pi): `sudo pibod passwd`.
2. **Reboot once after the first install** (`sudo reboot`): it turns on the kernel's memory accounting, so Docker can show container RAM, and proves the data disk mounts on its own.
3. **Share a folder:** SMB → **New share** → pick a folder, choose guest or password access. Windows: `\\<pi-address>\<share>`; macOS: `smb://<pi-address>/<share>`.
   Folders that existed before PiBod are read-only over SMB until you click **Fix permissions…** on the share. That hands every file in it to the `pibod-share` user, so it's your call.
4. **Back up your data:** Backups → **New backup job** → pick folders/volumes and a target on a *different* disk or a remote. Write the repository password down somewhere off the Pi.

## Where things live

```
/mnt/data/                  data disk (the default path; set with deploy.ps1 -Data)
  <your folders>/           existing files stay as they are; PiBod never formats or wipes this disk
  stacks/<name>/            compose.yaml, .env, compose.yaml.bak
  docker/                   Docker's data-root (images, containers, volumes)
  backups/system/           nightly system backups, newest 14 kept
  restore/                  default target for restic restores
  pibod/                    restic cache, DB dumps, temp files, backup history
/etc/pibod/config.yaml      PiBod settings (the only thing PiBod writes to the SD card)
/etc/samba/pibod-*.conf     generated from PiBod's settings; don't edit by hand
```

## Build and deploy (from the Windows PC)

Requirements: Go, Node.js, PowerShell 7 (`pwsh`), OpenSSH, key-based SSH access to the Pi as a sudo user (DietPi: `dietpi`), and the data disk already mounted (default `/mnt/data`, see step 2 of [Disaster recovery](#disaster-recovery-dead-sd-card)).

```powershell
cd web; npm install; cd ..
pwsh -File deploy.ps1 -Pi dietpi@<pi-address>   # builds the UI + arm64 binary, copies it, runs deploy/install.sh on the Pi
```

Deploy a release: `git checkout <tag>; pwsh -File deploy.ps1 -Pi dietpi@<pi-address>`. Set `$env:PIBOD_PI` to skip `-Pi`; use `-Data /mnt/<disk>` if your data disk is mounted elsewhere.

`deploy/install.sh` is idempotent and holds the whole base setup: DietPi update settings, volatile journald, memory cgroup, Docker (official repo, `data-root` on the data disk), Samba/smartmontools/restic via apt, the `pibod` and `pibod-share` users, config dir, root helper, sudoers, systemd unit. Docker and Samba are set to refuse to start without the data disk, so they never fill the SD card. The script never formats, partitions or mounts disks.

## Updating the Pi

DietPi's automatic updates are off on purpose. To update: Backups → system backup → **Back up now**, then on the Pi `sudo apt update && sudo apt full-upgrade`, and reboot if the kernel changed.

## Disaster recovery (dead SD card)

1. Flash DietPi and enable SSH (giving the Pi its old IP or hostname saves reconfiguring clients).
2. Mount the data disk: add `UUID=<uuid> /mnt/data ext4 noatime,nofail 0 2` to `/etc/fstab` (`lsblk -f` shows the UUID), then `sudo mount -a`.
3. `pwsh -File deploy.ps1 -Pi dietpi@<pi-address>`, then `sudo pibod passwd`.
4. Log in → Backups → **Upload backup…** → pick the newest file from `/mnt/data/backups/system/` (or your PC) → review the changes → **Restore these files**.

Shares, stacks, backup jobs and SMB users come back; SMB users keep their passwords (Samba's `passdb.tdb` is in the backup). Start your stacks again from the Stacks page.

## Troubleshooting

| Symptom | Check |
|---|---|
| Page doesn't load | `sudo systemctl status pibod`, `journalctl -u pibod -n 50` |
| Container RAM shows "n/a" | Reboot once after install (memory cgroup) |
| SMART "unavailable" | Some USB bridges hide SMART; nothing to fix in PiBod |
| Can't write to a share | The share needs *write* for that user/guest, and the folder needs **Fix permissions…** |
| Throttling warning on Overview | Power supply too weak or Pi too hot |
| Docker/Samba won't start | Data disk not mounted: `findmnt /mnt/data` |
| SMB stuck around 50 MB/s from Windows 11 (Pi 4) | Windows requires SMB signing, and the Pi 4 has no AES instructions, so signing runs in software on one core. On a trusted LAN: admin PowerShell `Set-SmbClientConfiguration -RequireSecuritySignature $false -Force`, then reconnect. A Pi 5 has AES instructions, so it keeps full speed with signing on. |

## Security model

- LAN only, port 80, plain HTTP. For remote access use Tailscale/WireGuard; never port-forward.
- One admin login: Argon2id (128 MiB, t=3, p=2), session cookie `HttpOnly; SameSite=Strict`, CSRF header on every change, 5 logins/min per IP, at most 2 hashes at once. Every API route except login needs a session. SMB users can't log in to the dashboard.
- The service runs as the unprivileged `pibod` user with one extra capability, `CAP_NET_BIND_SERVICE`, to open port 80. It's in the `docker` group, which is root-equivalent: treat the admin password like a root password.
- Root work goes through `/usr/local/lib/pibod/pibod-helper` (`pibod helper …`) with fixed subcommands. It validates every argument itself, re-checks the boot disk, generates Samba config from structured settings (raw config text never crosses the sudo boundary), and only touches Linux users marked `pibod-smb`. `deploy/sudoers` allows just this helper, `smartctl -a -j`, and restic (needed to read Docker volumes).
- The boot device (SD card) is detected at runtime and blocked in the backend and the helper. Formatting needs the exact device name typed plus a second confirmation, and a system backup is taken first.
- The file browser uses `os.Root`, so `../`, absolute paths and symlinks pointing outside the data folders are refused. Downloads are served with a sandbox CSP.

## Development

```powershell
go test ./...                 # parsers, sandboxing, Samba golden files, scheduler, backups
cd web; npm run dev           # UI on :4321, proxies /api to a pibod on localhost:80
```

Samba golden files: `go test ./internal/smb -run TestGolden -update`, then review the diff.

```
cmd/pibod/         entrypoint: serve, passwd, helper, version
internal/api/      HTTP handlers, auth, SSE
internal/stats/    CPU, RAM, temps, throttling, network
internal/disks/    lsblk, SMART, mounts, format (guarded)
internal/docker/   containers, images, logs, stats
internal/compose/  stacks, validation, up/down
internal/files/    sandboxed file browser
internal/backup/   system backup, restic, scheduler, restore
internal/smb/      Samba config generation, users, status
web/               Astro UI (embedded into the binary)
deploy/            install.sh, systemd unit, sudoers, helper wrapper
```

## Known limits

- Symlinks with absolute targets inside the data folders show as broken in the file browser (`os.Root` refuses them). Relative symlinks work.
- Moving files between two different data disks isn't supported.
- restic over SFTP uses root's SSH keys on the Pi.

## License

GPL-3.0. See [LICENSE](LICENSE).
