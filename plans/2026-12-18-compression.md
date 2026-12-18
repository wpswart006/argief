# Compress objects before encrypting them

Status: done 2026-12-18.

## Goal

Store and transfer fewer bytes. Today every object (chunks, log segments, snapshots) is sealed
uncompressed. Text, code, CSV, binaries and the JSON logs and snapshots shrink a lot. Media and
zip-based files (docx, xlsx) don't, and must not get bigger.

## Design

| Topic | Choice | Why |
|---|---|---|
| Where | Only in `vault.Seal` / `vault.Open` | Every object goes through these two (`engine.put`/`engine.get`), so chunks, logs and snapshots all get it and the engine doesn't change. It has to happen before encryption, because ciphertext doesn't compress. |
| Codec | zstd from `github.com/klauspost/compress/zstd`, default level | It is already in `go.sum` (minio pulls it in), so it only moves from indirect to direct and nothing new is downloaded. Chosen over stdlib `compress/flate` for speed. Level: see the benchmark. One shared encoder and decoder, made in `vault.New`. |
| Format | Object version byte `2` = sealed zstd frame. Version `1` stays = sealed raw bytes | It reuses the existing version byte, so there's no new header. |
| Incompressible data | Seal compresses, and writes v1 raw if the result isn't smaller | Media never grows. The cost is one wasted compression attempt per chunk; we accept that. |
| Authenticating the version | AD = the object's own version byte + key (it used to be the constant `objectVersion`) | Otherwise storage could flip v1↔v2 and we'd decompress bytes that were never compressed. v1 AD bytes are unchanged, so existing objects still open. |
| Decompression cap | `maxPlaintext` = 1 GiB, enforced with `zstd.WithDecoderMaxMemory` | Only key holders can write valid objects, so this is housekeeping, not a security boundary. It still stops a buggy or hostile peer from OOMing every machine. Snapshots are the largest objects; the cap has to be well above any realistic one. |
| Chunk IDs / dedup | Unchanged: HMAC over the plaintext | `download` checks `ChunkID` after `Open`, i.e. on the decompressed bytes. |
| Existing data | Not rewritten | Old v1 objects stay readable. New objects are written as v2 whenever that makes them smaller. Logs become v2 through normal compaction. |

## Rollout (decided: option 1)

An old binary that reads a v2 object fails with `unknown format`. In `pull` and `loadSnapshots`
that fails the whole sync round, so an un-upgraded machine **stops syncing** (no data loss) until
it is upgraded. Options:

1. **Just ship it** (chosen): a release note and a runbook line saying "upgrade every
   machine". This is fine while the vault's users are one team.
2. Two releases: first ship read support, then turn on writing v2 a release later.
3. A vault-level flag (`vault.json` version or a `features` field) that `argief` checks before
   writing v2. More code; only worth it once there are vaults we don't control.

## Changes

- `vault/vault.go`: `Keys` gains a zstd encoder and decoder. `objectVersion` is replaced by `rawObject` (1)
  and `zstdObject` (2). `Seal` compresses and picks v1 or v2.
  `Open` accepts v1 and v2 and decompresses v2. `objectAD` takes the version byte. `maxPlaintext`
  is a package var only so the test can lower it.
- `go.mod`: `klauspost/compress` moves to the direct requires.
- `engine/engine_test.go:276` calls `Seal` directly. That still works and needs no change.
- Docs: a README line under "End-to-end encrypted" (contents are compressed before encryption).
  A `docs/runbook.md` note on upgrading every machine together. Decision log in
  `plans/2026-12-17-e2e-file-sync.md`.

## Tests (unit, `vault/vault_test.go`: `TestSealCompresses`, `TestOpenCapsDecompressedSize`)

- Round trip: compressible data → v2 and smaller blob. Random data → v1.
- A v1 blob written the old way still opens.
- Flipping the version byte (1↔2) fails to open.
- Output above the cap → error, not OOM. Checked that the test fails when the cap is removed.

## Benchmark (2026-12-18)

Run on the 2-core arm64 dev box with a throwaway program: files split into 4 MiB chunks like
the engine, each sealed with `vault.Seal`, best of 3 runs. Corpus: Gutenberg books, arXiv PDFs,
picsum JPEGs, plus Go source, PNGs and binaries from the Go toolchain. CSV, a docx-like zip, and
log/snapshot JSON were generated.

| Category | Original | Stored | Saved | Seal MB/s | Open MB/s |
|---|---:|---:|---:|---:|---:|
| text | 4.1 MB | 1.5 MB | 62% | 204 | 927 |
| code (283 files) | 5.2 MB | 1.7 MB | 67% | 293 | 939 |
| pdf | 15.8 MB | 13.3 MB | 16% | 403 | 1328 |
| jpeg | 5.1 MB | 5.1 MB | 0% | 888 | 1394 |
| png | 0.3 MB | 0.3 MB | 0% | 1134 | 1404 |
| binaries | 17.5 MB | 6.9 MB | 61% | 261 | 893 |
| csv | 10.5 MB | 2.8 MB | 74% | 315 | 1186 |
| docx-like zip | 1.6 MB | 1.6 MB | 0% | 1080 | 1431 |
| log segment | 0.1 MB | 0.03 MB | 69% | 241 | 1254 |
| snapshot (50k files) | 17.9 MB | 5.1 MB | 71% | 335 | 1215 |

Every object decrypted back to exactly the original bytes. Encryption alone runs at about 1450 MB/s. The slowest case, text at about 200 MB/s, is still
far faster than any upload link, so compression never limits sync speed. Incompressible data
costs one failed attempt and still seals at about 900–1100 MB/s.

Levels (compressed/original on text, code, csv, snapshot, then speed on text): fastest
.41/.34/.27/.28 at 269 MB/s, default .38/.32/.26/.29 at 217, better .36/.31/.25/.28 at 179,
best .34/.30/.23/.30 at 44. **We keep default.** The other levels change size by only a few
percent.

## Security note

Compressing before encrypting makes ciphertext length depend on content (the CRIME/BREACH family).
Those attacks need an attacker who can inject chosen plaintext next to a secret in the same object
and watch the sizes. Here an object holds one file's chunk or one device's log, and anyone who can
write into the vault already holds the key. Storage already sees object sizes. The extra leak is
how compressible a chunk is. We accept that.

## Not doing

A per-vault on/off switch, a choice of codec or level, compression in `store` (it would see only
ciphertext), and recompressing existing objects.
