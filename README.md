# argief

Self-hosted, end-to-end encrypted folder sync, like the OneDrive or Google Drive
desktop client and nothing else. There is no server of its own: every machine
talks straight to storage you choose, and that storage only ever sees ciphertext.

- **Sync only:** one folder, kept the same on every machine. No web UI, sharing
  links or online editing.
- **End-to-end encrypted:** file contents, names and folder structure are compressed and encrypted
  before they leave your machine (XChaCha20-Poly1305, Argon2id passphrase).
- **No backend:** each machine appends to its own log in storage, so machines
  never lock or overwrite each other.
- **Pluggable storage:** a local or mounted folder (NAS, USB drive), or any
  S3-compatible bucket (Garage, MinIO, Backblaze B2, Cloudflare R2, AWS S3).
- **Several people, one vault:** everyone with the passphrase can read and write
  everything. Access can't be revoked.
- **macOS and Linux.** Windows builds but isn't supported yet.

## Quick start

Requires Go 1.26 or newer.

```sh
go build -o argief ./cmd/argief && sudo install argief /usr/local/bin/

argief init s3://s3.example.com/my-bucket/team   # once, by one person
argief join s3://s3.example.com/my-bucket/team ~/Team   # on every machine
argief run                                        # or install it as a service
```

Changes reach other machines within about a minute. If two people edit the same
file at once, both versions are kept: one under the original name, the other as
`name (conflict <device> <time>).ext`.

The **[runbook](docs/runbook.md)** covers setup step by step: storage and
credentials, running as a service, adding people, conflicts, recovery and
troubleshooting.

## Commands

| Command | What it does |
|---|---|
| `argief init <store>` | Create a vault in `<store>`; asks for a passphrase (12+ characters). |
| `argief join <store> <dir>` | Set up this machine to sync `<dir>` with the vault. |
| `argief sync` | Run one sync round. |
| `argief run [-every 1m]` | Sync every minute (or every `-every`, at least `10s`) until stopped; clean up storage daily. |
| `argief status` | Show the last sync, file count, devices and conflict copies. |
| `argief gc` | Delete storage chunks unused for 7 days. |

`<store>` is a directory path, a `file://` URL, or `s3://host/bucket[/prefix]`
(`s3+http://` for a server without TLS).

## Know before you rely on it

- The passphrase and each machine's cached key give full access, forever. Keep
  the passphrase somewhere safe: without it, no new machine can join.
- Storage can see how many objects there are, their approximate sizes and when
  they change, but not names or contents.
- Not synced: symlinks, empty folders, permissions other than the executable bit,
  extended attributes, and `.DS_Store`, `*.tmp` and `~$*` files.

## Development

```sh
go test ./...
```

To release, push a tag such as `git tag v0.1.0 && git push origin v0.1.0`.
`.github/workflows/release.yml` tests, builds macOS and Linux binaries (amd64 and
arm64) and publishes them with a `SHA256SUMS` file as a GitHub release.

S3 integration tests need a server; see `store/s3_test.go` and
[memory/s3-test-server.md](memory/s3-test-server.md). The design and its
decisions are in [plans/2026-12-17-e2e-file-sync.md](plans/2026-12-17-e2e-file-sync.md).

## License

MIT; see [LICENSE](LICENSE).
