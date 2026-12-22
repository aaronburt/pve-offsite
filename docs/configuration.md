# Configuration

There are two files. The service only reads them.

- `config.toml` says what to back up, when, and how long to keep it. It never holds secrets.
- `rclone.conf` says where backups go and how they are encrypted. It holds your storage keys and encryption passwords, so treat the whole file as a secret.

**On this page:** [Smallest config](#smallest-config) · [Setup](#setup) · [Creating the files by hand](#creating-the-files-by-hand) · [Checking](#checking) · [Settings](#settings) · [Secrets](#secrets) · [Webhook](#webhook) · [What rclone.conf must have](#what-rcloneconf-must-have) · [Known limits](#known-limits)

## Smallest config

This backs up every guest at 02:00 UTC each night. It is also in [examples/config.toml](../examples/config.toml).

```toml
[proxmox]
url = "https://192.0.2.10:8006"
token_id = "offsite@pve!backup"
token_secret_file = "/config/secrets/pve_token"
fingerprint = "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF"

[backup]
storage = "offsite-dump"

[destination]
remote = "encrypted:"
```

Everything else has a [default](#settings).

## Setup

`setup` asks for the settings that have no safe default, checks each answer, and finishes by running `check-config`. The storage questions come from rclone itself. It writes these files, readable only by user `65532`:

- `config/config.toml`
- `config/rclone.conf`, with two generated encryption passwords
- `config/secrets/`, with one file for each secret

Nothing is saved until every question is answered, and existing files are only replaced if you say yes.

An existing `rclone.conf` is never replaced, because that could lock you out of your backups. Setup uses the encrypted remote already in it. If you keep your `config.toml` and there is no `rclone.conf`, setup asks only the storage questions. Your `config.toml` should then use `remote = "encrypted:"`.

### Google Drive

You need two things before you start:

- **Your own client ID.** Follow [rclone's guide](https://rclone.org/drive/#making-your-own-client-id). Publish the Google app rather than leaving it in "Testing", or the sign-in stops working after a week.
- **rclone on a computer with a browser.** Setup shows a command to run there, and you paste the result back.

## Creating the files by hand

`print-config` prints a `config.toml` with every setting and its default, ready to edit:

```sh
docker run --rm ghcr.io/aaronburt/pve-offsite:latest print-config > config.toml
```

Change the values under `[proxmox]` and `backup.storage`, move the file into the config folder, put each secret in the file it names, and remove `[webhook]` if you have none. You can then run `setup` to make only `rclone.conf`, or make it yourself with `rclone config`. The image includes rclone. You need two remotes, one for your storage (`s3` or `drive`) and one of type `crypt` that points at it:

```ini
[storage]
type = s3
provider = AWS
region = us-east-1
access_key_id = ...
secret_access_key = ...

[encrypted]
type = crypt
remote = storage:my-bucket/proxmox
password = ...
password2 = ...
```

## Checking

`check-config` lists every problem it finds, with line numbers for `config.toml`. It exits with 0 if the configuration is valid, 1 if it is not, and 2 if the command was typed wrongly. If the file is not valid TOML, only the first mistake is shown, because the rest can't be read reliably.

The container runs as user `65532`. It must be able to read the config, the secret files and the backup folder, and to write to the state folder. Use `--config <path>` for a config file somewhere else.

If the files are valid, `check-config` then reads from Proxmox and changes nothing there. It rejects:

- A certificate that doesn't match, or a token that is refused.
- A token without the rights it needs, or with any beyond [the ones it should have](proxmox.md#2-make-a-limited-api-token). Read-only rights ending in `.Audit` are allowed.
- A backup storage that is offline, deletes old backups by itself, or can also hold guest disks.
- A `backup.path` where a backup that Proxmox lists is missing or has another size.
- A guest in `config.toml` that isn't on the node.

It warns about containers that would be skipped because they can't be snapshotted.

Last, it checks the offsite storage. It lists the top of the encrypted remote and rejects it if anything there can't be opened with your passwords, so use a folder that holds nothing else. It then uploads one tiny encrypted file named `pve-offsite-check`, downloads it and compares it. The file stays there and is replaced by the next check. If `prune_offsite` is on, it also makes sure that files can be deleted.

If you have a webhook, it gets one report with the event `test`.

`run` makes the same Proxmox and storage checks before its first backup. If one fails, it sends a report and tries again every 15 minutes. A mistake in the files makes it stop at once.

Add `--offline` to check only the files.

## Settings

| Setting | Default | What it does | Accepted values |
|---|---|---|---|
| `proxmox.url` | required | Address of the Proxmox API | `https`, with a port and no path |
| `proxmox.token_id` | required | API token name | `user@realm!name` |
| `proxmox.token_secret_file` or `token_secret` | required | API token secret | A file, or text using `${NAME}` |
| `proxmox.fingerprint` | none | Trust the certificate with this SHA-256 fingerprint | 32 hex pairs separated by colons; not with `ca_file` |
| `proxmox.ca_file` | none | Trust certificates from this authority | A PEM file; not with `fingerprint` |
| `proxmox.node` | the only node | Node name | Letters, digits and hyphens |
| `backup.storage` | required | Proxmox storage that backups are written to | A storage name |
| `backup.path` | `/backups` | Where that storage's backup folder is mounted | A readable folder |
| `backup.schedule` | `0 2 * * *` | When backups run | Five-field cron line |
| `backup.timezone` | `UTC` | Time zone for every schedule | A name such as `Europe/London` |
| `backup.guests` | `"all"` | Guests to back up | `"all"` or a list of IDs |
| `backup.exclude` | `[]` | Guests to skip | A list of IDs not in `guests` |
| `backup.allow_suspend` | `false` | Allow pausing a container that can't be snapshotted, including one with bind mounts | `true` or `false` |
| `destination.remote` | required | Encrypted remote to upload to | A `crypt` remote and an optional folder, such as `encrypted:` or `encrypted:home` |
| `destination.rclone_config` | `/config/rclone.conf` | Where `rclone.conf` is mounted | A readable file |
| `retention.keep_local` | `1` | Local copies to keep per guest | 1 to 9999 |
| `retention.keep_last` | `3` | Newest offsite copies to keep per guest | 1 to 9999 |
| `retention.keep_daily`, `keep_weekly`, `keep_monthly` | `0` | [Older offsite copies](offsite.md#cleaning-up) to keep per guest | 0 to 9999 |
| `retention.prune_offsite` | `true` | Delete old offsite copies; use `false` if the storage expires them itself | `true` or `false` |
| `file_integrity.download_after_upload` | `false` | Download and check every upload straight away | `true` or `false` |
| `file_integrity.full_download_schedule` | `0 4 * * 0` | When full download checks run | Five-field cron line |
| `file_integrity.max_per_run` | `"100GiB"` | Most to download in one run | A size, or `"0"` for no limit |
| `file_integrity.max_age` | `"35d"` | Report a copy that goes unverified for longer, and verify copies again after half this time | A duration no shorter than the longest wait between full download checks |
| `limits.upload` | `"0"` | Upload speed limit per second | A size, or `"0"` for no limit |
| `limits.upload_concurrency` | `4` | Parts uploaded at once; S3 only | 1 to 32 |
| `webhook.url_file` or `url` | required in `[webhook]` | Where reports go | A file, or text using `${NAME}`, holding an `http` or `https` address |
| `webhook.heartbeat` | `"1h"` | How often to report being alive | `"1m"` to `"24h"`, or `"0"` for off |
| `webhook.headers` | none | Headers to send, such as a login | Text using `${NAME}` |
| `webhook.header_files` | none | The same, with each value in a file | Files |
| `state.path` | `/state` | The one folder the service writes to | A writable folder |
| `log.level` | `"info"` | Log detail | `debug`, `info`, `warn` or `error` |

- **Cron lines** have minute, hour, day of month, month and day of week. Sunday is `0` or `SUN`, not `7`.
- **Sizes** are whole numbers with `K`, `M`, `G` or `T`, counted in steps of 1024. `20M` and `20MiB` are the same. `20MB` is rejected because it usually means something else.
- **Durations** are whole numbers with `m`, `h` or `d`.

One guest can differ from the rest. A `[[guest]]` section needs an `id` and can set `schedule`, `keep_last`, `keep_daily`, `keep_weekly`, `keep_monthly` and `allow_suspend`:

```toml
[[guest]]
id = 105
schedule = "0 3 * * 0"
keep_last = 14
```

## Secrets

Each secret comes from a file or from an environment variable, never both:

```toml
token_secret_file = "/config/secrets/pve_token"
```

```toml
token_secret = "${PVE_TOKEN}"
```

Files are safer, because anyone with access to Docker can read a container's variables. A secret typed straight into `config.toml` is rejected. Messages never repeat the value of a setting, in case a secret was put in the wrong place.

Any other text setting can use `${NAME}` too. A missing or empty variable is an error. Only that exact form counts, so a plain `$` is left alone, and a value is never searched for more variables.

## Webhook

The `[webhook]` section is optional, but without it nothing tells you when backups fail or stop. Every header counts as a secret, because the service can't tell which ones are:

```toml
[webhook]
url_file = "/config/secrets/webhook_url"
heartbeat = "1h"

[webhook.headers]
Authorization = "Bearer ${WEBHOOK_TOKEN}"

[webhook.header_files]
X-Api-Key = "/config/secrets/webhook_api_key"
```

Use an `https` address if the webhook is outside your own network, because `http` sends the headers unencrypted. Redirects are not followed, so your headers can't be passed on to another address.

Each report is a `POST` with a small JSON body:

```json
{
  "event": "uploaded",
  "time": "2026-12-22T02:14:09Z",
  "version": "0.6",
  "message": "Guest 101: uploaded, not verified yet",
  "guest": 101,
  "archive": "vzdump-qemu-101-2026_12_22-02_00_00.vma.zst",
  "size": 5368709120,
  "sha256": "..."
}
```

| `event` | Sent when |
|---|---|
| `started` | The service started and its checks passed |
| `uploaded` | A backup is offsite, but not verified |
| `verified` | A full download matched the original |
| `failed` | A backup, upload, full download, cleanup or check failed |
| `warning` | Something needs a look, such as a skipped guest or a job that has run for 12 hours |
| `heartbeat` | Every `webhook.heartbeat`, to show that the service is alive |
| `test` | You ran `check-config` |

`notes` lists what Proxmox logged about a backup, such as disks it left out. A heartbeat has a `status` with `last_uploaded`, `last_verified`, `next_backup`, the current `job` and when it started, and every open problem and warning.

- **Alert on three things:** a `failed` event, a heartbeat with `problems`, and no heartbeat for a while. The service can't tell you that it has died.
- **A monitor that only counts messages**, such as a plain ping address, takes a `failed` report as a sign of life. Use something that reads the JSON.
- **A report that can't be delivered** is tried three times, then only logged. Its problem stays in the heartbeats until it is solved.
- **Problems that are tried again by themselves**, such as an upload, are reported once and not on every try.

## What rclone.conf must have

- The destination is a `crypt` remote with both passwords set. File contents and file names are encrypted, so `no_data_encryption` is off and `filename_encryption` is `standard`.
- It points directly at an `s3` or `drive` remote. S3 needs a bucket name.
- S3 has an access key or `env_auth = true`, and its `storage_class` is not `GLACIER` or `DEEP_ARCHIVE`, which can't be downloaded straight away.
- Drive has its own client ID and a sign-in that can be renewed, or a service account.

## Known limits

- `guests = "all"` means every guest the token can see. A guest hidden from the token is not backed up. You get a warning only if the service has seen it before.
- A schedule between the clock times that are skipped when summer time starts does not run that day. `UTC` has no such gap.
- While the backup storage is empty, `check-config` can't confirm that `backup.path` is its folder. It warns, and the first backup settles it.
- The local check proves that an archive is undamaged and is the kind Proxmox writes. It does not prove that the guest would restore.
- Disks and mount points that Proxmox leaves out, such as bind mounts, are not in the backup. Reports repeat what Proxmox logged about them.
- There is no time limit on a backup that Proxmox reports as still running, but you get a warning after 12 hours. If the service is stopped, Proxmox finishes the backup by itself.
- `check-config` writes and deletes one empty file in the state folder to prove the folder is writable.
- `setup` covers S3 with an access key and Google Drive with a browser sign-in. For anything else, such as a service account, make `rclone.conf` by hand.
- rclone shows the storage keys as you type them during `setup`.
- An `rclone.conf` locked with its own password is not supported.
- A header or webhook address that mixes typed text with a variable is accepted, so a secret typed next to a `${NAME}` is not noticed.
- Only one destination is supported.

[Uploads, verification and cleanup](offsite.md#known-limits) has its own list.
