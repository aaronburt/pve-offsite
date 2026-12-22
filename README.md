# pve-offsite

Backs up Proxmox VE guests offsite, encrypted with rclone. It is being built in stages. So far it can help you create the configuration, and check it for mistakes. **It does not make backups yet.**

## Configuration

There are two files, both mounted read-only:

- `config.toml` says what to back up, when, and how long to keep it. It never holds secrets.
- `rclone.conf` says where backups go and how they are encrypted. It holds your storage keys and encryption passwords, so treat the whole file as a secret.

The smallest working `config.toml`, also in [examples/config.toml](examples/config.toml):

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

Replace the fingerprint with your own server's. It is shown in Proxmox under the node's System > Certificates.

### Creating it with questions

Make two folders that the container's user, `65532`, can write to. Then run `setup`:

```sh
sudo install -d -o 65532 -g 65532 config state
docker run --rm -it \
  -v ./config:/config \
  -v ./state:/state \
  -v /mnt/pve-backups:/backups:ro \
  ghcr.io/aaronburt/pve-offsite:latest setup
```

It asks for the settings that have no safe default, checks each answer, and finishes by running `check-config`. The storage questions come from rclone itself. It writes these files, readable only by user `65532`:

- `config/config.toml`
- `config/rclone.conf`, with two generated encryption passwords
- `config/secrets/`, with one file for each secret

**Keep a copy of `rclone.conf` somewhere else.** Without its two passwords the offsite backups cannot be read.

Good to know:

- Nothing is saved until every question is answered, and existing files are only replaced if you say yes.
- An existing `rclone.conf` is never replaced, because that could lock you out of your backups. Setup uses the encrypted remote already in it.
- If you keep your `config.toml` and there is no `rclone.conf`, setup asks only the storage questions. Your `config.toml` should then use `remote = "encrypted:"`.
- Google Drive needs [your own client ID](https://rclone.org/drive/#making-your-own-client-id), and rclone on a computer with a browser. rclone shows a command to run there, and you paste the result back.

### Creating it by hand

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

### Checking it

```sh
docker run --rm --read-only --cap-drop ALL --network none \
  -v ./config:/config:ro \
  -v /mnt/pve-backups:/backups:ro \
  -v ./state:/state \
  ghcr.io/aaronburt/pve-offsite:latest check-config
```

Here `./config` holds `config.toml`, `rclone.conf` and the secret files. The container runs as user `65532`, which must be able to read the config, the secret files and the backup folder, and to write to the state folder. Use `--config <path>` for a config file somewhere else.

`check-config` lists every problem it finds, with line numbers for `config.toml`. It exits with 0 if the configuration is valid, 1 if it is not, and 2 if the command was typed wrongly. If the file is not valid TOML, only the first mistake is shown, because the rest can't be read reliably.

### Secrets

Each secret comes from a file or from an environment variable, never both:

```toml
token_secret_file = "/config/secrets/pve_token"
```

```toml
token_secret = "${PVE_TOKEN}"
```

Files are safer, because anyone with access to Docker can read a container's variables. A secret typed straight into `config.toml` is rejected. Messages never repeat the value of a setting, in case a secret was put in the wrong place.

Any other text setting can use `${NAME}` too. A missing or empty variable is an error. Only that exact form counts, so a plain `$` is left alone, and a value is never searched for more variables.

### Settings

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
| `retention.keep_daily`, `keep_weekly`, `keep_monthly` | `0` | Older offsite copies to keep per guest | 0 to 9999 |
| `retention.prune_offsite` | `true` | Delete old offsite copies; use `false` if the storage expires them itself | `true` or `false` |
| `file_integrity.download_after_upload` | `false` | Download and check every upload straight away | `true` or `false` |
| `file_integrity.full_download_schedule` | `0 4 * * 0` | When full download checks run | Five-field cron line |
| `file_integrity.max_per_run` | `"100GiB"` | Most to download in one run | A size, or `"0"` for no limit |
| `file_integrity.max_age` | `"35d"` | Alert if a copy goes unchecked for longer | A duration no shorter than the longest wait between full download checks |
| `limits.upload` | `"0"` | Upload speed limit per second | A size, or `"0"` for no limit |
| `limits.upload_concurrency` | `4` | Parts uploaded at once | 1 to 32 |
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

### Webhook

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

Use an `https` address if the webhook is outside your own network, because `http` sends the headers unencrypted.

### What rclone.conf must have

- The destination is a `crypt` remote with both passwords set. File contents and file names are encrypted, so `no_data_encryption` is off and `filename_encryption` is `standard`.
- It points directly at an `s3` or `drive` remote. S3 needs a bucket name.
- S3 has an access key or `env_auth = true`, and its `storage_class` is not `GLACIER` or `DEEP_ARCHIVE`, which can't be downloaded straight away.
- Drive has its own client ID and a sign-in that can be renewed, or a service account.

### Known limits

- `check-config` does not contact anything yet. It can't tell whether the Proxmox token works, a guest exists, the encryption passwords are right or the webhook answers.
- It writes and deletes one empty file in the state folder to prove the folder is writable.
- `setup` covers S3 with an access key and Google Drive with a browser sign-in. For anything else, such as a service account, make `rclone.conf` by hand.
- rclone shows the storage keys as you type them during `setup`.
- An `rclone.conf` locked with its own password is not supported.
- A header or webhook address that mixes typed text with a variable is accepted, so a secret typed next to a `${NAME}` is not noticed.
- Only one destination is supported.

## Development

```sh
go test ./...
```

The code has no comments, and a test fails if any are added to Go, YAML, TOML, shell, rclone config or Docker files. Directives such as `//go:embed` are allowed. `go.mod` is left out because Go writes its own markers there.

## Docker image

Images are published to `ghcr.io/aaronburt/pve-offsite` for `linux/amd64` and `linux/arm64`. The container runs as user `65532`, not root, and works with a read-only filesystem:

```sh
docker run --rm --read-only --cap-drop ALL ghcr.io/aaronburt/pve-offsite:latest
```

GitHub may create the package as private on the first publish. To let others pull it, change its visibility in the package settings. GitHub does not allow a public package to be made private again.

## Versions

Versions are `Major.Minor`. Each one is an image tag such as `0.4` and a Git tag such as `v0.4`. The `latest` image tag points to the newest version.

- **Opening or updating a pull request** runs the tests, builds the image and runs it locked down. Nothing is published and the version does not change.
- **Merging a pull request into `main`** adds one to the minor, then publishes the image and the Git tag.
- **The major** comes from the `MAJOR_VERSION` repository variable, under Settings > Secrets and variables > Actions > Variables. It is `0` until you create the variable. The workflow only reads it.

To move to a new major, set `MAJOR_VERSION` to the new number. The next merge publishes that major with the minor back at 0, for example `0.7` then `1.0`. The first version ever published is `0.0`.

Known limits:

- A push straight to `main` also counts as one change and publishes a version.
- `MAJOR_VERSION` cannot go below a major that is already released. The publish job fails if it does.
- A failed publish does not use up a number. Re-run it, or the next merge includes the change. Re-running a commit that is already released publishes nothing.
- If merges land seconds apart and GitHub runs them out of order, the older one is skipped because the newer image already contains it.

## Keeping actions current

The workflow uses major version tags such as `actions/checkout@v7`, so it picks up new releases within that major by itself. Dependabot checks weekly for new majors and new base images, and opens a pull request for them. The trade-off is that the workflow trusts the action owners not to move a tag to bad code, which pinning to a commit would prevent.
