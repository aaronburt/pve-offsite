# Uploads, verification and cleanup

rclone encrypts each backup on your machine and sends it to your storage. Only a full download that matches the original counts as verified.

## What happens to a backup

`backup 101` does this for guest 101:

| Step | What is checked | Result |
|---|---|---|
| 1. Proxmox writes the archive | The whole file is unpacked, and its size and SHA-256 are saved | Local copy checked |
| 2. rclone encrypts and uploads it | The storage's checksum, where it has one | |
| 3. Quick check | Size and encrypted checksum, compared with the local archive | **Uploaded** |
| 4. Full download, if `download_after_upload = true` | Size and SHA-256 of the decrypted file | **Verified** |

An upload never replaces a file that is already offsite.

The running service does the same for every guest on `backup.schedule`, one guest at a time:

- **A failed backup** is reported, and tried again at the next scheduled time.
- **A failed upload** is tried again every hour. The local copy is compared with its saved SHA-256 first.
- **If Proxmox can't be reached** or a check of it fails, no backup starts. It is tried again every 15 minutes.
- **If the service was stopped** when a backup was due, it makes that backup when it starts again. If it was stopped in the middle of one, that guest waits for its next scheduled time.

## Scheduled full downloads

On `file_integrity.full_download_schedule`, copies are downloaded and compared in this order, up to `max_per_run`:

1. The newest copy of each guest, if it was never verified. The guest that has waited longest goes first.
2. Everything else that was never verified, or not for half of `max_age`. The copy that has waited longest goes first.

A backup that is due goes before the next download. If a copy goes unverified for longer than `max_age`, you get a report. A copy larger than `max_per_run` is never downloaded, so raise the limit if one is reported.

## Cleaning up

The service cleans up a guest after each upload, and after each full download that matches.

**On your server**, a backup is deleted only if all of these are true:

- A newer one is still there, is offsite and passed its quick check.
- `retention.keep_local` newer ones are kept.
- The service made it. Proxmox shows the note `pve-offsite` on those. Change that note, or mark the backup as protected, to keep it forever.

A failed or unfinished upload is given up once a newer backup is offsite and `keep_local` no longer keeps its local copy.

**Offsite**, `keep_last` keeps the newest copies. Then `keep_daily`, `keep_weekly` and `keep_monthly` each keep the newest copy of that many more days, weeks or months, the way Proxmox counts them. On top of that:

- The newest verified copy is never deleted, even if the settings above would not keep it.
- Nothing is deleted until the guest has a verified copy that is still there. With the defaults, that can mean about a week of extra copies at first.
- Damaged or missing copies don't count as kept. A damaged one is deleted only after a newer one is verified.
- Files the service has no record of are never deleted.

Proxmox is never asked to delete old backups by its own rules. Google Drive keeps deleted files in its trash for 30 days, where they still use space.

If a guest is deleted, its existing backups stay until you delete them. If its ID is then used for a new guest, Proxmox 9.2.33 and later can tell the two apart, so the new guest's backups never replace the old one's. On older versions they can't be told apart.

## Checking by hand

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
- **State folder:** `copies/` has one small file per upload, with its size, SHA-256 and when it was uploaded and verified. `schedule.json` remembers when each guest was last backed up and what is wrong at the moment. Neither holds secrets.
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
- If the state folder is lost, copies already offsite can't be verified against their original SHA-256 any more, and are never cleaned up. They can still be downloaded and decrypted.
- If the service is killed during an S3 upload, unfinished parts can stay in the bucket and cost money. A bucket rule that removes incomplete uploads after a few days clears them.
- A copy that was found damaged or missing is not checked again on the schedule. `verify` checks the newest copy that was uploaded, whatever happened to it before.
- Backups, uploads and downloads happen one at a time, so a very long upload delays the next guest's backup. This keeps the load and the disk space low.
- A backup that Proxmox finished while the service was stopped is not uploaded. It is deleted with the other old local copies.
- If you change `destination.remote`, copies at the old place are left alone and need deleting by hand.
- Google Drive accepts about 750 GB of uploads a day.
