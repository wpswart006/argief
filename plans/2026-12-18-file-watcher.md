# Local file watcher for `argief run`

Status: parked 2026-12-18; the one-minute poll is fine for now. Open question if picked up: macOS approach (see below).

## Goal

Local edits start uploading within a few seconds instead of up to a minute.
Remote changes still arrive on the one-minute poll; storage can't push.

## Design: the watcher only nudges

The watcher doesn't tell `Sync` which paths changed. It only says "something changed,
run a round soon". `Sync` keeps doing its full stat scan, so:

- `engine.Sync`, the index format and `argief sync` don't change.
- Any watcher failure (missed events, queue overflow, watch limit, network filesystem,
  failed start) only means falling back to today's behaviour: the minute tick still
  catches everything.

| Topic | Choice | Why |
|---|---|---|
| API | `engine.Watch(ctx, dir) (<-chan struct{}, error)`, channel buffered 1, non-blocking send | Many events coalesce into one pending round, and events during a round queue exactly one more. |
| Debounce | Send 1s after the last event. No maximum wait | Editors save in bursts. A file that never goes quiet (a growing log) is still picked up by the minute tick. |
| Filtering | Don't watch `.argief/`. Drop events whose name is `ignored()` | Without this, temp downloads in `.argief/tmp` would trigger rounds. |
| Our own writes | Accept them: applying a download renames into the folder and triggers one extra round | That round finds nothing and writes nothing, so there's no loop. It costs a stat scan and two storage LISTs. Dropping events seen during a round would also drop real edits made during that round. |
| Run loop | `select` on ctx, `time.After(syncEvery)` and the watch channel | Change is about 5 lines in `cmdRun`. A watch error is logged once and `run` keeps polling. |
| GC round | Unchanged | |

## Linux: inotify via `golang.org/x/sys/unix` (already a dependency)

- One watch per directory, added while walking the folder: create, delete, moves in and out,
  close-after-write, attrib (for the exec bit).
- When a directory is created or moved in, walk it and add watches. A file created there
  before its watch exists is still found, because the nudge starts a full scan.
- Renamed directories: re-walk instead of fixing up a wd→path map.
  `inotify_add_watch` on an already-watched directory just returns the same wd.
- `IN_Q_OVERFLOW` nudges.
- `ENOSPC` (hit `fs.inotify.max_user_watches`): warn once that changes in the rest of the
  folder arrive within a minute, then keep the watches already added.
  Kernels since 5.11 set this limit based on RAM, so it is rarely hit.
- No fsnotify: it doesn't recurse on Linux either and is unusable on macOS (below), so it would
  only save parsing the event buffer (about 15 lines).

## macOS: open question

fsnotify and kqueue need one open file per watched file, which doesn't work for big folders.
FSEvents is the right mechanism (it watches a whole tree with one stream), but the Go bindings
need cgo, and releases are built with `CGO_ENABLED=0` on Ubuntu.

| Option | Covers | Cost |
|---|---|---|
| **A. FSEvents via `github.com/fsnotify/fsevents` (recommended)** | Everything | Uses cgo. Release builds darwin binaries in a new `macos-latest` job. A `darwin && !cgo` build falls back to polling, so cross-compiling from Linux still works. |
| B. kqueue on directories only (x/sys, no cgo) | Create, delete, rename, and atomic saves (most Cocoa apps, Office) | Misses in-place writes (VS Code, `cp` over a file, appends), which wait for the tick. |
| C. Linux only for now | Nothing on macOS | Zero. |

## Changes

- `engine/watch_linux.go`, `engine/watch_darwin.go`, `engine/watch_other.go` (returns an error, so polling only).
- `cmd/argief/main.go`: the `cmdRun` select, and the usage text "sync on local changes and every minute".
- Docs: README command table, `docs/runbook.md` §6, the "No file watcher" bullet in
  `plans/2026-12-17-e2e-file-sync.md`.
- Option A only: `.github/workflows/release.yml` darwin job, `go.mod`.
- No service file changes. launchd already needs Full Disk Access for protected folders,
  and FSEvents needs nothing more.

## Tests (unit, in `engine`)

Use a temp dir and a nudge expected within 3s for each of: create a file, write in place
to an existing file, chmod +x, create a subdir and then a file in it, rename a dir and then
create a file inside it. No nudge within 3s for a write under `.argief/` or to `x.tmp`.
These run on Linux in CI. The macOS file runs only on a Mac, so it gets a manual check
before release.

## Not doing

Passing changed paths to `Sync` (partial scans), a config option for debounce,
Windows (`ReadDirectoryChangesW`, with milestone 6).
