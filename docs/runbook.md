# argief runbook

Step by step: from nothing to a folder syncing between several people's
machines, then the day-to-day jobs, recovery and troubleshooting.

- [1. What you need](#1-what-you-need)
- [2. Prepare storage](#2-prepare-storage)
- [3. Build and install](#3-build-and-install)
- [4. Create the vault (once)](#4-create-the-vault-once)
- [5. Add a machine](#5-add-a-machine)
- [6. Run in the background](#6-run-in-the-background)
- [7. Add a person](#7-add-a-person)
- [8. Day to day](#8-day-to-day)
- [9. Where things live](#9-where-things-live)
- [10. Recovery](#10-recovery)
- [11. Troubleshooting](#11-troubleshooting)

## 1. What you need

- **Storage** every machine can reach: an S3-compatible bucket, or a folder
  every machine mounts (NAS share, USB drive).
- **Go 1.26 or newer** on one machine, to build the binary.
- **A passphrase** of at least 12 characters. Everyone who joins needs it.
  Choose a long one: anyone who can read the storage can try to guess it offline.
- **macOS or Linux** on every machine.

One machine (one user account) syncs one folder with one vault.

## 2. Prepare storage

### S3-compatible bucket

1. Create the bucket. argief never creates or configures buckets.
2. Create an access key that can list, read, write and delete objects in that
   bucket. Everyone may share one key, or each person gets their own.
3. Pick a prefix (a folder inside the bucket) if the bucket holds anything else.

The store address is `s3://<host>[:port]/<bucket>[/<prefix>]`, for example
`s3://s3.eu-central-003.backblazeb2.com/acme-files/team`. Use `s3+http://` only for
a server without TLS on a trusted network.

Credentials never go in the address. Put them on each machine in `~/.aws/credentials`:

```ini
[default]
aws_access_key_id = <key id>
aws_secret_access_key = <secret>
```

`AWS_PROFILE` selects another profile. The environment variables
`AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY` (or `MINIO_ROOT_USER`/`MINIO_ROOT_PASSWORD`)
also work, but a background service doesn't see your shell's variables, so prefer the file.

To keep the credentials file somewhere else, set `AWS_SHARED_CREDENTIALS_FILE` to
its path; the format is the same. If you use `AWS_PROFILE` or
`AWS_SHARED_CREDENTIALS_FILE`, set them for the service too (section 6). On Linux, run
`systemctl --user edit argief` and add:

```ini
[Service]
Environment=AWS_PROFILE=r2
Environment=AWS_SHARED_CREDENTIALS_FILE=/home/you/.config/argief-s3-credentials
```

On macOS, add them to `argief.plist`:

```xml
<key>EnvironmentVariables</key>
<dict>
	<key>AWS_SHARED_CREDENTIALS_FILE</key>
	<string>/Users/you/.config/argief-s3-credentials</string>
</dict>
```

Keep the file readable only by you (`chmod 600`).

### Local or mounted folder

Use the folder's path, for example `/mnt/nas/argief-vault`. The folder must be
mounted at that same path on every machine.

If several user accounts write to it (a shared NAS), give them a common group
and a umask of `002`. Otherwise one person's files can't be read by the others.

## 3. Build and install

Download `argief-<os>-<arch>` from the repo's GitHub Releases page, rename it to
`argief`, make it executable (`chmod +x`) and install it as below. The Mac binaries
aren't signed, so macOS blocks a browser download until you run
`xattr -d com.apple.quarantine argief`. Or build it yourself:

```sh
git clone <this repo> && cd argief
go build -o argief ./cmd/argief
sudo install argief /usr/local/bin/
```

To build for a Mac from Linux (or the other way round):

```sh
GOOS=darwin GOARCH=arm64 go build -o argief-mac ./cmd/argief    # Apple Silicon
GOOS=darwin GOARCH=amd64 go build -o argief-mac ./cmd/argief    # Intel Mac
GOOS=linux  GOARCH=amd64 go build -o argief-linux ./cmd/argief
```

The binary has no dependencies; copy it to `/usr/local/bin/argief` on each machine.
The service files expect it there.

## 4. Create the vault (once)

One person, on any machine with the credentials set up:

```sh
argief init s3://s3.example.com/acme-files/team
```

It asks for the passphrase twice, then writes `vault.json` to the store.
`vault.json` holds the vault's key, locked with the passphrase. It refuses to run
if the store already holds a vault, so it can't overwrite one by accident.

## 5. Add a machine

On every machine, including the one that ran `init`:

```sh
argief join s3://s3.example.com/acme-files/team ~/Team
argief sync
```

`join` asks for the passphrase, creates `~/Team` if needed, and gives the machine
a random device ID. The first `sync` uploads what's in the folder and downloads
everything else.

The folder may already hold files: identical copies of files in the vault are
recognised and not uploaded again. A file that differs from the vault's version
is treated as an edit made at the same time, so you may get a conflict copy (see 8).

To script it, the passphrase can be piped in: `printf '%s\n' "$PASS" | argief join ...`.
Keep it out of your shell history.

## 6. Run in the background

`argief run` syncs every minute and cleans up storage at start and once a day.
Install it as a service so it starts at login.

To sync more or less often, add `-every` with a duration of `10s` or more, such as
`argief run -every 30s`. In the service files, add it after `run`: on the `ExecStart`
line on Linux, or as another `<string>` in `ProgramArguments` on macOS. Then restart
the service. Each round lists every machine's log in storage, so a shorter interval
means more storage requests.

### Linux (systemd user service)

```sh
mkdir -p ~/.config/systemd/user
cp contrib/systemd/argief.service ~/.config/systemd/user/
systemctl --user enable --now argief
loginctl enable-linger "$USER"     # optional: keep syncing while logged out
journalctl --user -u argief -f     # logs
```

### macOS (launchd agent)

```sh
cp contrib/launchd/argief.plist ~/Library/LaunchAgents/
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/argief.plist
tail -f /tmp/argief.log            # logs
launchctl bootout gui/$(id -u)/argief   # stop
```

If the synced folder is under Desktop, Documents or Downloads, give
`/usr/local/bin/argief` **Full Disk Access** in System Settings > Privacy & Security.
Otherwise macOS blocks the service from reading the folder.

A manual `argief sync` while the service is running is fine. If it lands in the
middle of the service's round, it says another sync is running; run it again.

## 7. Add a person

Give them, over a channel you trust (a password manager, not email):

1. the store address,
2. S3 credentials (their own key, or the shared one),
3. the passphrase.

They then follow sections 3, 5 and 6. Remember that **access can't be taken back**:
anyone who has had the passphrase, or a machine's key file, can read and change
everything in the vault for good. To shut someone out, see
[Start over with a new vault](#start-over-with-a-new-vault).

## 8. Day to day

**Status:** `argief status` shows the folder, store, device ID, when this machine
last synced, how many files and devices there are, and any conflict copies. If
the last sync is more than a few minutes old while the service should be running,
check its logs.

**Conflicts:** when two machines change the same file between syncs, every
machine keeps the same winner: an edit beats a delete, then the newer modification
time wins. The losing version is saved next to it as
`name (conflict <device> <time>).ext`, and syncs like any other file. Compare
the two, keep what you want, and delete the conflict copy.

**Deleted or overwritten by someone else:** this machine moves its old copy to
`.argief/trash/<date-time>/<path>` inside the synced folder, and keeps it for 30
days. Restore a file by moving it back into the folder; it syncs as a new edit.
There is no version history beyond this trash.

**Storage cleanup:** `run` deletes storage chunks no file has used for 7 days,
once a day. `argief gc` does the same by hand. It refuses to run until it has
read every machine's full log, so a "try again later" message is harmless.

**What isn't synced:** symlinks, empty folders, permissions other than the
executable bit, extended attributes, and files named `.DS_Store`, `*.tmp` or `~$*`.

## 9. Where things live

| Where | What |
|---|---|
| `~/.config/argief/` (Linux; or `$XDG_CONFIG_HOME/argief`) | This machine's settings and state |
| `~/Library/Application Support/argief/` (macOS) | The same, on a Mac |
| `…/config.json` | Store address, synced folder, device ID |
| `…/key` | The vault key, unlocked. **Full access to the vault**; readable only by you |
| `…/index.json` | What this machine has synced; safe to delete (see 10) |
| `<folder>/.argief/` | Trash and temporary downloads; never synced |
| `<store>/vault.json` | The vault key, locked with the passphrase |
| `<store>/logs/`, `snapshots/`, `chunks/` | Encrypted change logs and file contents |

## 10. Recovery

**Machine lost, stolen or reinstalled.** On the new install, run section 5 again.
It gets a new device ID and downloads everything. A stolen machine's `key` file
gives full access to the vault; if that matters, start over with a new vault.

**Sync fails reading `index.json`, or you suspect it is wrong.** Stop the service,
delete `index.json` from the config folder, run `argief sync`. The machine
re-reads every file and matches it against the vault. Nothing is re-uploaded
unless it differs.

**Move the synced folder.** Stop the service, move the folder (`mv` keeps file
times), change `dir` in `config.json` to the new absolute path, start the service.

**Stop syncing on a machine.** Stop and remove the service, then delete the
config folder. The files stay where they are, no longer synced.

**Forgotten passphrase.** Machines that already joined keep working, but no new
machine can join and there is no command to change the passphrase. Start over
with a new vault.

### Start over with a new vault

Use this to change the passphrase, shut someone out, or move to other storage.

1. Stop the service on every machine.
2. Create the new vault: `argief init <new store>`.
3. On one machine with a complete, up-to-date folder: delete the config folder,
   `argief join <new store> <same folder>`, then `argief sync` to upload everything.
4. On every other machine: delete the config folder, `join` the new store with the
   same folder, and `sync`. Identical files aren't re-uploaded.
5. Start the services again. Delete the old store once you no longer need it.

Anyone shut out keeps whatever they already downloaded or could decrypt.

## 11. Troubleshooting

| Message | Meaning and fix |
|---|---|
| `this device hasn't joined a vault; run argief join first` | Run `argief join` (section 5). |
| `this device already joined a vault; remove … to join again` | Each user account syncs one vault. To switch, delete the config folder first. |
| `… already holds a vault` | `init` found an existing vault; `join` it instead. |
| `wrong passphrase` | Check the passphrase. `unsupported or corrupt vault` means `vault.json` itself is damaged. |
| `passphrase must be at least 12 characters` | Choose a longer passphrase at `init`. |
| `another argief sync is running on this device` | The service is mid-round. Wait a moment and retry. |
| `Access Denied`, `Invalid signature`, `The specified bucket does not exist` | S3 credentials or address are wrong, or the key lacks list/read/write/delete on the bucket. |
| `unsupported store …` / `want s3://host/bucket/prefix` | Fix the store address; credentials must not be in it. |
| `object "…": chacha20poly1305: message authentication failed` | An object in storage was changed or corrupted, or belongs to another vault. Sync stops rather than accept it. Check who else writes to that bucket or prefix. |
| `can't read all of device …'s log yet, try again later` | From `gc`: another machine's latest change isn't visible yet. Harmless; it retries daily. |
| `…: differs only in case from …` | Two people created names like `Report.txt` and `report.txt`; the Mac can hold only one. Rename one on a Linux machine. |
| `…: a folder has the same name` | A file and a folder share a name on different machines. Rename one. |
| `skipping …: name isn't Unicode NFC` | (Linux) A file name uses decomposed accents, usually copied from a Mac disk. Rename the file. |
| `skipping …: not a regular file` | Symlinks and special files aren't synced. |
| `…: changed while reading, retrying next round` | The file was being written during the scan. Harmless. |
