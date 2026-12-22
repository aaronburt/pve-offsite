# pve-offsite

[![Version](https://img.shields.io/github/v/tag/aaronburt/pve-offsite?label=version)](https://github.com/aaronburt/pve-offsite/pkgs/container/pve-offsite)
[![Build](https://github.com/aaronburt/pve-offsite/actions/workflows/docker.yml/badge.svg?branch=main)](https://github.com/aaronburt/pve-offsite/actions/workflows/docker.yml)

**Encrypted offsite backups for Proxmox VE, in one small container.**

Send your VMs and containers to S3 or Google Drive, encrypted before they leave your network.

> [!WARNING]
> **It doesn't run by itself yet.** Today you can create your configuration, check it, and [back up a guest offsite by hand](docs/proxmox.md#5-try-one-backup). Schedules, cleanup and reports come next. It has not been tried with a real Proxmox host, S3 or Google Drive yet.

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

That's it. Setup checks your answers as you go and tells you if anything is wrong.

## Change something later

Edit `config/config.toml`, then check it:

```sh
docker run --rm --read-only --cap-drop ALL \
  -v ./config:/config:ro \
  -v ./state:/state \
  -v /mnt/pve-backups:/backups:ro \
  ghcr.io/aaronburt/pve-offsite:latest check-config
```

It lists every mistake with its line number, checks your Proxmox host without changing anything, then sends one tiny encrypted test file to your offsite storage and back. To see every setting you can use, run:

```sh
docker run --rm ghcr.io/aaronburt/pve-offsite:latest print-config
```

## Good to know

- **Uploaded** means the backup arrived. **Verified** means it was downloaded again and matched the original exactly.
- Your webhook isn't used or checked yet.
- Backups go to one place, either S3 or Google Drive.
- It won't restore backups for you, back up the Proxmox host itself, or work with clusters.

See [all known limits](docs/configuration.md#known-limits).

## More

| Page | What's in it |
|---|---|
| [Prepare Proxmox](docs/proxmox.md) | Storage, API token and shared folder |
| [Uploads and verification](docs/offsite.md) | What is checked, and when |
| [Configuration](docs/configuration.md) | Every setting, secrets, webhooks and Google Drive |
| [Development](docs/development.md) | Tests, Docker image and versions |
