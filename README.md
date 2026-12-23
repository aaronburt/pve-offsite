# pve-offsite

[![Version](https://img.shields.io/github/v/tag/aaronburt/pve-offsite?label=version)](https://github.com/aaronburt/pve-offsite/pkgs/container/pve-offsite)
[![Build](https://github.com/aaronburt/pve-offsite/actions/workflows/docker.yml/badge.svg?branch=main)](https://github.com/aaronburt/pve-offsite/actions/workflows/docker.yml)

**Encrypted offsite backups for Proxmox VE, in one small container.**

Send your VMs and containers to S3 or Google Drive, encrypted before they leave your network.

> [!WARNING]
> **It has not been tried with a real Proxmox host, S3 or Google Drive yet.** It deletes old backups by itself once it runs, so [try one guest you can afford to lose](docs/proxmox.md#5-try-one-backup) first.

## Before you start

- **Proxmox:** a backup storage and an API token. [Copy the commands here](docs/proxmox.md).
- **Offsite storage:** an S3 bucket with an access key, or a Google account with [a client ID](docs/configuration.md#google-drive).
- **Docker**, somewhere that can see the Proxmox backup folder.

## Set it up

**1. Make two folders**, as root:

```sh
install -d -o 65532 -g 65532 config state
```

**2. Answer the questions.** Change `/mnt/pve-backups` if your backup folder is somewhere else:

```sh
docker run --rm -it \
  -v ./config:/config \
  -v ./state:/state \
  -v /mnt/pve-backups:/backups:ro \
  ghcr.io/aaronburt/pve-offsite:latest setup
```

**3. Copy `config/rclone.conf` somewhere safe**, such as a password manager. Without it, nobody can read your backups, including you.

Setup checks your answers as you go and tells you if anything is wrong.

**4. Start it:**

```sh
docker run -d --name pve-offsite --restart unless-stopped \
  --read-only --cap-drop ALL \
  -v ./config:/config:ro \
  -v ./state:/state \
  -v /mnt/pve-backups:/backups:ro \
  ghcr.io/aaronburt/pve-offsite:latest run
```

That's it. Every guest is backed up at 02:00 UTC each night, and `docker logs pve-offsite` shows what happened.

## Change something later

Edit `config/config.toml`, check it, then run `docker restart pve-offsite`:

```sh
docker run --rm --read-only --cap-drop ALL \
  -v ./config:/config:ro \
  -v ./state:/state \
  -v /mnt/pve-backups:/backups:ro \
  ghcr.io/aaronburt/pve-offsite:latest check-config
```

It lists every mistake with its line number, checks your Proxmox host without changing anything, sends one tiny encrypted test file to your offsite storage and back, and sends your webhook a test report. To see every setting you can use, run:

```sh
docker run --rm ghcr.io/aaronburt/pve-offsite:latest print-config
```

## Good to know

- **Uploaded** means the backup arrived. **Verified** means it was downloaded again and matched the original exactly.
- **Old backups are deleted** once newer ones are safe. By default you keep 1 copy on your server and 3 offsite. The newest verified copy offsite is never deleted. [See the rules](docs/offsite.md#cleaning-up).
- **Add a webhook**, or nothing tells you when backups fail. [See what it sends](docs/configuration.md#webhook).
- Backups go to one place, either S3 or Google Drive.
- It won't restore backups for you, back up the Proxmox host itself, or work with clusters.

See [all known limits](docs/configuration.md#known-limits).

## More

| Page | What's in it |
|---|---|
| [Prepare Proxmox](docs/proxmox.md) | Storage, API token and shared folder |
| [Uploads, verification and cleanup](docs/offsite.md) | What is checked, what is deleted, and when |
| [Configuration](docs/configuration.md) | Every setting, secrets, webhooks and Google Drive |
| [Development](docs/development.md) | Tests, Docker image and versions |
