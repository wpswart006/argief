# E2E-encrypted file sync over dumb storage

Status: v1 milestones 1–5 done 2026-12-17; S3 verified against Garage. Windows (6) deferred.

## Goal

Keep one folder in sync across several people's machines (macOS, Linux; Windows later),
like the OneDrive/Google Drive desktop client, and nothing else:

- No web UI, no sharing links, no online editing, no on-demand placeholders.
- End-to-end encrypted: storage only ever sees ciphertext and random-looking names.
- No backend: clients talk straight to a storage bucket/folder. Storage is pluggable.

## Why not rclone bisync + crypt (decided: build)

`rclone bisync` over an `rclone crypt` remote already does ~80% of this
(70+ storage backends, encrypted names and content, macOS/Linux/Windows, no backend).
What it lacks, and why we build:

- Not live: runs on a timer, no file watching.
- Several machines syncing against one remote at once can race; there is no
  cross-client lock or merge model, so concurrent edits rely on bisync's per-run heuristics.
- No content dedupe; whole files are re-uploaded on change.

Several people write to the same vault at once, so the race above is the deciding factor.

## Decisions

| Topic | Choice | Why |
|---|---|---|
| Language | Go | Single static binary, trivial cross-compile to mac/linux/windows, good crypto in `x/crypto`. Python (old `.venv` here) is painful to ship as a desktop daemon, especially on Windows. |
| Trust model | One vault = one master key shared by several people; holding the key = full access, forever | Decided 2026-12-17: no per-person access, no revocation ever. |
| Concurrency on storage | Each device writes only under its own prefix; every object is write-once | No locks, no compare-and-swap, so it works on any dumb store, even eventually consistent ones. |
| Merge model | Per-file version vectors (Syncthing model) | Detects true concurrent edits without a server clock. |
| Local state | One JSON index per device, rewritten atomically each round | Enough for v1; move to SQLite (`modernc.org/sqlite`, pure Go) past ~100k files. |
| Compression | zstd before encryption, in `vault.Seal`; object version 2. Raw (v1) when it doesn't shrink | Decided 2026-12-18, see `plans/2026-12-18-compression.md`. Old binaries can't read v2: upgrade all machines together. |

## Storage interface

The whole pluggable surface:

```go
type Store interface {
    Put(ctx context.Context, key string, r io.Reader) error // atomic: object fully visible or absent
    Get(ctx context.Context, key string) (io.ReadCloser, error)
    List(ctx context.Context, prefix string) ([]string, error)
    Delete(ctx context.Context, key string) error
}
```

v1 backends:

- `local` — a directory. Also covers NAS mounts (NFS/SMB), USB drives, and is the test backend.
- `s3` — any S3-compatible store: self-hosted MinIO/Garage, B2, R2, Wasabi, AWS.

Later: `sftp`, `webdav`, or one `rclone` adapter that unlocks all of rclone's backends.

## Remote layout

```
vault.json                      # KDF params + master key wrapped by passphrase (no plaintext secrets)
logs/<device-id>/<seq>          # encrypted, append-only batches of file entries
snapshots/<device-id>/<seq>     # encrypted full-state checkpoint (compaction)
chunks/<xx>/<chunk-id>          # encrypted file content
```

- `device-id` is random per install. A device that loses its local state re-joins as a
  new device, so `seq` is never reused.
- Readers fetch `logs/<other-device>/` segments with seq > last seen, and only apply
  contiguous ones (tolerates eventual consistency).

## Crypto

- Master key: 32 random bytes, wrapped in `vault.json` with Argon2id(passphrase) +
  XChaCha20-Poly1305. Changing the passphrase rewraps; data is not re-encrypted.
- Subkeys via HKDF: one for encryption, one for chunk IDs.
- The labels mixed into key derivation (`"argief vault v1"`, `"argief object encryption v1"`,
  `"argief chunk id v1"`) are part of the format: never change them, even if the tool is renamed.
- Every object: zstd-compressed if that shrinks it (version byte 2, else 1), then
  XChaCha20-Poly1305, random nonce, **version byte + object key as associated data**
  (storage can't swap or rename objects undetected).
- Chunk ID = HMAC-SHA256(chunk-id key, plaintext). Gives dedupe without letting the
  storage provider confirm known files.
- File paths and all metadata live only inside encrypted log entries.
- Storage still learns: object count, sizes (to ~4 MiB granularity), timing, number of devices.
- Out of scope: storage deleting or rolling back objects (we detect tampering, not withholding).
- No revocation, by decision: anyone who ever held the key keeps access.

## Sync model

File entry (inside a log segment):

```
path (NFC, '/'-separated, relative) · deleted · size · mtime · exec bit · chunk IDs · version vector {device: counter}
```

Content is split into fixed 4 MiB chunks. Small files = one chunk.

**Upload (local change):**
1. Scan finds a change vs the index (size/mtime/exec bit). Hash it; re-stat after
   hashing and skip this round if the file changed mid-read.
2. Upload chunks not already known.
3. Write the log segment (version = known vector with own counter + 1).
4. Update the local index.

Crash at any step is safe: orphan chunks are GC'd later, an unwritten log means it
retries next round.

**Download (remote entry R vs local L for one path):**
- R dominates L → apply: download to temp file in the same dir, verify chunk hashes,
  re-check the local file still matches the index (user may have just edited it),
  move the old file to `.argief/trash/`, atomic rename, update index.
- L dominates or equal → nothing.
- Concurrent, same content → not a conflict; merge vectors.
- Concurrent, different content → conflict. Deterministic winner (newer mtime, then
  device ID) keeps the path; the loser is written as
  `name (conflict <device> <date>).ext`. Since the loser's name and content are
  deterministic, two devices resolving the same conflict produce identical entries
  rather than a new conflict.

**Deletes** are tombstone entries. Deleted/overwritten local files go to
`.argief/trash/` (purged after 30 days from milestone 5) rather than being unlinked.

**Change detection:**
- One full sync round every 60s: it scans the folder (stat only; files are hashed only
  if size/mtime/exec changed) and lists `logs/` in storage. Local and remote changes both
  arrive within about a minute, which is acceptable.
- No file watcher (fsnotify): it would only make local uploads start sooner, needs a watch
  per folder on Linux and one open file per watched file on macOS. Add it if a minute is too slow.
- No push from storage is possible without a backend.

**Path rules (fixed now so Windows doesn't break the format later):**
- Store NFC (macOS hands out NFD).
- Two paths differing only by case collide on default macOS (APFS is case-insensitive):
  treat as a conflict on case-insensitive filesystems.
- Symlinks, xattrs, resource forks, permissions beyond the exec bit, empty dirs: not synced in v1 (warn on symlinks).
- Ignore list: built-ins now; glob patterns in config later (`.argief/`, `.DS_Store`, `*.tmp`, `~$*`).

**Compaction and GC:**
- Each round, a device with 200+ own log segments writes `snapshots/<device>/<seq>` (its
  merged view) and deletes all but its newest 100 segments and its older snapshots. A device
  whose next needed segment is gone (far behind, new, or reset) loads that snapshot instead.
- `gc` (and `run`, at start and daily) deletes chunks unused by every surviving version.
  Storage gives no reliable object ages, so it is two-pass: a chunk is noted as unused with
  the local time, and deleted only if still unused on a run 7+ days later. GC refuses to
  run unless it has read every device's full log.
- Trash folders older than 30 days are deleted at the end of each round.

## CLI

```
argief init  <store-url>          # create vault, set passphrase
argief join  <store-url> <dir>    # add this device + local folder
argief sync                       # one round, then exit
argief run                        # daemon: watch + poll
argief status                     # last sync, file count, devices, conflict copies
argief gc                         # chunk GC (compaction runs in every sync)
```

Service files checked into the repo: a systemd user unit and a launchd plist.
Config: one file in the user config dir. Master key cached in a 0600 file there
(shortcut; upgrade to OS keychain when Windows lands or if laptops need it).

## Milestones

1. **Core** (done) — Store interface + `local` backend, crypto, vault `init`/`join`.
   Tests: crypto round-trip, tamper/swap detection, wrong passphrase.
2. **One-shot sync** (done) — local index, scan, log write/read, merge, conflicts, trash.
   Tests: table-driven merge/version-vector unit tests; two-client test on a `local`
   store with temp dirs (offline edits, concurrent edit, delete vs edit, case collision).
3. **S3 backend** (done, verified on Garage) — shared Store contract test suite, run against `local` in unit tests
   and against MinIO in one integration test.
4. **Daemon** (done) — `run` (a round every minute); `status`;
   systemd/launchd files. Fault-injecting Store wrapper to test crash/retry.
5. **Housekeeping** (done) — snapshots, log compaction, chunk GC.
6. **Windows (deferred)** — reserved names/characters, long paths, files locked by
   other processes, service install. Format needs no change thanks to path rules above.

v1 done = two macOS/Linux machines sync a folder through MinIO; storage holds no
plaintext; offline edits merge; concurrent edits produce conflict copies; `kill -9`
at any point loses no data.

### Notes from milestone 2

- Survivors per path are kept as a set (versions nothing supersedes), not a single
  entry, so every device reaches the same result whatever order logs arrive in.
- After resolving a conflict, a device records the join of all survivors' versions,
  so its next edit supersedes every one of them.
- A conflict copy is made in one round and uploaded in the next.
- A device that loses its index re-hashes files and adopts matching entries: no
  re-upload, no conflicts.
- Equal mtimes are common (coarse kernel timestamps); the device-ID tie-break decides.
- Compaction (milestone 5) must keep `applied` working when old log segments vanish.

### Notes from milestone 3

- Client library: `minio-go` (lighter than the AWS SDK, speaks to any S3-compatible server).
- Store URL: `s3://host[:port]/bucket[/prefix]`, `s3+http://` for no TLS. Credentials
  only from the environment or `~/.aws/credentials`; URLs with credentials are rejected,
  since the URL is saved in each device's config.
- The bucket must already exist; argief never creates or configures buckets.
- Region is auto-detected; add a `region` option only if a provider needs it.
- Integration test: `ARGIEF_S3_TEST_URL=s3+http://127.0.0.1:3900/test go test ./store`, run 2026-12-17
  against Garage v1.1.0 in Docker (MinIO no longer publishes pullable images). Also verified
  there: two-user sync with the binary (9 MB multi-chunk file, edit, delete, conflict, gc),
  credentials from env and from `~/.aws/credentials`, region auto-detection, no plaintext in the bucket.

### Notes from milestone 4

- `run` retries a failed round on the next tick; SIGINT/SIGTERM exit cleanly. A manual
  `sync` works while `run` is idle; during a round it reports that one is running.
- Idle rounds don't rewrite the index. The last-sync time lives in `index.json.synced`.
- The fault-injection test fails each store operation of a busy round in turn and checks
  that the following rounds converge with nothing lost.
- Service files: `contrib/systemd/argief.service`, `contrib/launchd/argief.plist`. Both
  expect the binary at `/usr/local/bin/argief`. macOS needs Full Disk Access for folders
  under Desktop/Documents/Downloads.
- `status` doesn't show pending (unsynced) local changes; that needs a dry-run scan.

### Notes from milestone 5

- Snapshots merge safely in any order because the survivor-set merge is order-independent.
- Seq allocation also counts own snapshots, so a reset device never reuses a seq whose
  log was compacted away.
- Known GC limit: if a device re-uploads the exact content of a chunk GC is about to
  delete, in the few seconds between GC's catch-up and its delete, that chunk is lost.
  Fixing it needs object ages from storage (a `Store` change) or a lock in storage.
- Tombstones for deleted paths are kept forever in indexes and snapshots (small, but they grow).
- The compaction and GC tests were checked to fail when snapshot loading or the in-use check is broken.

## Not doing (v1)

Selective sync, on-demand/placeholder files (needs FUSE/FileProvider/CFAPI),
sharing between users, version history restore, content-defined chunking,
bandwidth limits, key rotation/device revocation, size padding, GUI/tray icon.

## Resolved questions (2026-12-17)

1. Build rather than use rclone: yes, because several people write concurrently.
2. Language: Go. The old `teamdrive` Python venv is not reused.
3. Several people share one key; holding the key = access; no revocation, ever.
4. Remote latency: 1 minute is fine, so poll every 60s. `run -every` changes it per machine
   (`plans/2026-12-18-sync-interval.md`).
