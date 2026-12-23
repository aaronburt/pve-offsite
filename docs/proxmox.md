# Prepare Proxmox

You do this once, in a root shell on the Proxmox host. The service itself never needs root there.

> [!NOTE]
> These commands follow the Proxmox VE 9.2 admin guide, but have not been tried on a real host yet.

## 1. Make a storage just for these backups

```sh
pvesm add dir offsite-dump --path /mnt/offsite --content backup --prune-backups keep-all=1
```

Proxmox writes the backups to `/mnt/offsite/dump`. Pick a disk with room for at least one backup of every guest.

Don't reuse a storage that holds guest disks. The token below could then restore a backup over a guest.

## 2. Make a limited API token

```sh
pveum role add OffsiteGuests --privs "VM.Audit VM.Backup"
pveum role add OffsiteStorage --privs "Datastore.AllocateSpace"
pveum user add offsite@pve
pveum user token add offsite@pve backup --privsep 1
pveum acl modify /vms --users offsite@pve --tokens 'offsite@pve!backup' --roles OffsiteGuests
pveum acl modify /storage/offsite-dump --users offsite@pve --tokens 'offsite@pve!backup' --roles OffsiteStorage
```

The fourth command shows the token secret **once**. Setup asks for it, along with the token ID `offsite@pve!backup`.

The token can't change guests or manage the host. The service also uses it to delete its own old local backups, because the shared folder below is read-only. If it leaked, someone could delete these backups, or start a backup that shuts a guest down for a while.

## 3. Share the backup folder

If Docker runs in an unprivileged LXC on the same host, replace `200` with its ID:

```sh
pct set 200 -mp0 /mnt/offsite/dump,mp=/mnt/pve-backups,ro=1
pct set 200 -features nesting=1,keyctl=1
```

Then restart the LXC. The host keeps the folder read-only, so nothing inside the LXC can delete your backups through it.

If Docker runs in a VM or on another machine, share `/mnt/offsite/dump` read-only over NFS and mount it there at `/mnt/pve-backups`.

An LXC with a shared folder like this one can't be checked for snapshot support. To back it up too, allow a short pause in case it needs one:

```toml
[[guest]]
id = 200
allow_suspend = true
```

## 4. Find the certificate fingerprint

It is in the web interface under your node's **System > Certificates**, or run:

```sh
openssl x509 -in /etc/pve/local/pve-ssl.pem -noout -fingerprint -sha256
```

If you installed your own certificate, use `pveproxy-ssl.pem` instead.

Next: [set up pve-offsite](../README.md#set-it-up).

## 5. Try one backup

After setup, back up one guest by its ID, such as `101`. Pick one you can afford to lose:

```sh
docker run --rm --read-only --cap-drop ALL \
  -v ./config:/config:ro \
  -v ./state:/state \
  -v /mnt/pve-backups:/backups:ro \
  ghcr.io/aaronburt/pve-offsite:latest backup 101
```

Proxmox makes a snapshot backup, then the whole archive is read back to check it. It is then encrypted, uploaded and [checked again](offsite.md).

`backup` deletes nothing. Once you start the service with `run`, it treats these backups as its own and [cleans up old ones](offsite.md#cleaning-up).

The backup is refused if:

- it would pause a container that you haven't given `allow_suspend`. This also applies while that container is stopped, because it could be started in the meantime.
- the storage has less free space than the guest's last backup took.
