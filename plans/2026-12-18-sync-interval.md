# Configurable sync interval for `argief run`

Status: done 2026-12-18.

## Goal

Each machine can choose how often `argief run` syncs, instead of the fixed one minute.
Shorter means others' changes arrive sooner. Longer means fewer storage requests.

## Design

| Topic | Choice | Why |
|---|---|---|
| Where | `argief run -every 30s` | Chosen over a `config.json` field: the setting sits next to the command in the service file. |
| Format | A Go duration (`30s`, `5m`, `1h`), via the standard `flag` package's `Duration` | No parsing code of our own. |
| Default | 1m | Existing service files keep working unchanged. |
| Floor | Below 10s is an error | Each round lists every device's log in storage. At 10s that is already about 17k LISTs a day per machine. |
| Bad value | `run` exits at start with the error | A typo shouldn't quietly fall back to the default. The service log shows it, and `status` shows the last sync getting old. |
| When read | When `run` starts. Change it by editing the service file and restarting | |
| GC | Stays daily (`gcEvery`) | Not related to the interval. |

## Changes

- `cmd/argief/main.go`: `runInterval(args)` parses `-every` and checks the floor.
  `cmdRun` takes the interval. Usage text updated.
- Docs: README command table, `docs/runbook.md` §6 (how to add it to the service files),
  decision 4 in `plans/2026-12-17-e2e-file-sync.md`.
- `plans/2026-12-18-file-watcher.md`: dropped "interval" from its "Not doing" line. If the watcher
  lands, this flag sets how often remote changes are polled.
- Service files in `contrib/` unchanged.

## Test (unit, `cmd/argief/main_test.go`)

`TestRunInterval`: no flag → 1m, `30s`, `=10s`, and errors for `9s`, `-1m`, `5x`,
a missing value and a stray argument.

## Not doing

A `config.json` field, reloading without a restart, a configurable GC interval, a maximum.
