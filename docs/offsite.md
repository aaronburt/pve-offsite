# Uploads and verification

rclone encrypts each backup on your machine and sends it to your storage. Only a full download that matches the original counts as verified.

## What happens to a backup

`backup 101` does this for guest 101:

| Step | What is checked | Result |
|---|---|---|
| 1. Proxmox writes the archive | The whole file is unpacked, and its size and SHA-256 are saved | Local copy checked |
| 2. rclone encrypts and uploads it | The storage's checksum, where it has one | |
| 3. Quick check | Size and encrypted checksum, compared with the local archive | **Uploaded** |
| 4. Full download, if `download_after_upload = true` | Size and SHA-256 of the decrypted file | **Verified** |

An upload never replaces a file that is already offsite, and no offsite backup is deleted yet, even an old one.

To run step 4 later for a guest's newest upload, use `verify`. It works even if the local copy is gone:

```sh
docker run --rm --read-only --cap-drop ALL \
  -v ./config:/config:ro \
  -v ./state:/state \
  -v /mnt/pve-backups:/backups:ro \
  ghcr.io/aaronburt/pve-offsite:latest verify 101
```

It exits with 0 only if every guest you name was verified. A copy that is missing, cut short, changed or can't be decrypted loses its verified mark. If the download itself fails, such as when the internet is down, the earlier result is kept.

Full downloads use your internet connection, and S3 providers may charge for them. Nothing is written to disk while checking.

## Where things are kept

- **Offsite:** one folder per guest, such as `encrypted:101/`, with the names Proxmox gave the archives. Names are encrypted too. You can read them with plain rclone and your `rclone.conf`.
- **State folder:** `copies/` has one small file per upload, with its size, SHA-256 and when it was uploaded and verified. It holds no secrets.
- **Memory:** rclone gets a private copy of `rclone.conf` in `/dev/shm`, because it saves renewed Google sign-ins. Your own file is never written to.

Settings in `RCLONE_*` environment variables are ignored, so they can't override the `rclone.conf` that was checked.

## Speed

`limits.upload` caps the upload speed. For S3, `limits.upload_concurrency` sets how many parts go at once. Google Drive sends one part at a time, so larger parts help on a fast line. Add this to the Drive remote in `rclone.conf`, at the cost of that much memory:

```ini
chunk_size = 64M
```

## Known limits

- Tested with the real rclone, but only against a folder on the same machine. S3 and Google Drive have not been tried yet.
- The quick check is weaker on S3. For large files it reads a checksum that rclone stored itself, so it can miss later damage. Only a full download finds that.
- If the state folder is lost, copies already offsite can't be verified against their original SHA-256 any more. They can still be downloaded and decrypted.
- If the service is killed during an S3 upload, unfinished parts can stay in the bucket and cost money. A bucket rule that removes incomplete uploads after a few days clears them.
- A failed upload is not tried again later. The local copy stays.
- Google Drive accepts about 750 GB of uploads a day.
