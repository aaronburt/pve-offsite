# Development

```sh
go test ./...
```

The tests never contact a real host or storage. They use the small stand-in for the Proxmox API in `internal/fakeproxmox`, and the real rclone with a second folder on the same machine as the storage. Some start the service as a separate process and kill it at every step, to prove that the last good backup survives. Tests that need rclone are skipped if it isn't installed, except in GitHub Actions, which installs the version named in the `Dockerfile`.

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
