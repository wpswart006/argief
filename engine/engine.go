// Package engine runs sync rounds between a local folder and encrypted storage.
//
// Each device appends batches of file entries to its own log in storage and
// merges every device's log into, per path, the set of versions nothing supersedes.
// All devices pick the same winner from that set; a device whose local edit lost
// keeps it as a conflict copy, which then syncs like any new file.
package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"argief/store"
	"argief/vault"
)

const (
	chunkSize = 4 << 20
	metaDir   = ".argief" // temp downloads and trash, inside the synced folder
)

type Engine struct {
	Store    store.Store
	Keys     *vault.Keys
	Dir      string // the synced folder
	Device   string
	State    string // this device's index file
	FoldCase bool   // the folder's filesystem treats "A" and "a" as one name
	Warn     func(format string, args ...any)

	st  state
	now func() time.Time // for tests; nil means time.Now
}

type state struct {
	Applied map[string]uint64  `json:"applied"`          // per device, last log seq merged
	Global  map[string][]Entry `json:"global"`           // per path, versions nothing supersedes
	Local   map[string]local   `json:"local"`            // per path, what the file on disk holds
	Unused  map[string]int64   `json:"unused,omitempty"` // per chunk GC saw unused, since when (unix s)
}

// local is the version a file on disk holds, plus its stat when last synced.
type local struct {
	Entry Entry `json:"entry"`
	Size  int64 `json:"size"`
	MTime int64 `json:"mtime"`
	Exec  bool  `json:"exec"`
}

// Sync runs one round: merge new log entries, upload local changes, apply the result locally.
func (e *Engine) Sync(ctx context.Context) error {
	unlock, err := lock(e.State + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.MkdirAll(filepath.Join(e.Dir, metaDir, "tmp"), 0o755); err != nil {
		return err
	}
	var raw []byte
	if e.st, raw, err = loadState(e.State); err != nil {
		return err
	}
	logs, err := e.listSeqs(ctx, "logs/")
	if err != nil {
		return err
	}
	snaps, err := e.listSeqs(ctx, "snapshots/")
	if err != nil {
		return err
	}
	if err := e.loadSnapshots(ctx, logs, snaps); err != nil {
		return err
	}
	if err := e.pull(ctx, logs); err != nil {
		return err
	}
	// Never reuse a seq, even if local state was lost or old logs were compacted away.
	next := uint64(1)
	for seq := range logs[e.Device] {
		next = max(next, seq+1)
	}
	for seq := range snaps[e.Device] {
		next = max(next, seq+1)
	}
	if err := e.push(ctx, next); err != nil {
		return err
	}
	e.reconcile(ctx, e.clock().Format(stampFormat))
	if err := saveState(e.State, e.st, raw); err != nil {
		return err
	}
	// Housekeeping failures don't undo the round; it is retried next time.
	if err := e.compact(ctx, logs[e.Device], snaps[e.Device]); err != nil {
		e.Warn("compacting log: %v", err)
	}
	e.purgeTrash()
	return os.WriteFile(e.State+".synced", []byte(e.clock().UTC().Format(time.RFC3339)), 0o600)
}

// Status summarises a device's index for `argief status`.
type Status struct {
	LastSync  time.Time // zero if this device never finished a round
	Files     int
	Bytes     int64
	Devices   int      // devices that have written to the vault
	Conflicts []string // conflict copies waiting for someone to review and delete
}

// ReadStatus reads the index at statePath; safe while a sync runs, since the index is replaced atomically.
func ReadStatus(statePath string) (Status, error) {
	var s Status
	st, _, err := loadState(statePath)
	if err != nil {
		return s, err
	}
	if b, err := os.ReadFile(statePath + ".synced"); err == nil {
		s.LastSync, _ = time.Parse(time.RFC3339, string(b))
	}
	s.Devices = len(st.Applied)
	for path, l := range st.Local {
		if l.Entry.Deleted {
			continue
		}
		s.Files++
		s.Bytes += l.Size
		if strings.Contains(pathpkg.Base(path), " (conflict ") {
			s.Conflicts = append(s.Conflicts, path)
		}
	}
	slices.Sort(s.Conflicts)
	return s, nil
}

func (e *Engine) pull(ctx context.Context, logs map[string]map[uint64]bool) error {
	for dev, seqs := range logs {
		// Only contiguous seqs: a gap may be a segment storage hasn't made visible yet.
		for seq := e.st.Applied[dev] + 1; seqs[seq]; seq++ {
			b, err := e.get(ctx, logKey(dev, seq))
			if err != nil {
				return err
			}
			var entries []Entry
			if err := json.Unmarshal(b, &entries); err != nil {
				return fmt.Errorf("%s: %w", logKey(dev, seq), err)
			}
			for _, en := range entries {
				if !validPath(en.Path) {
					e.Warn("ignoring invalid path %q from device %s", en.Path, dev)
					continue
				}
				en.Device = dev
				e.st.Global[en.Path] = add(e.st.Global[en.Path], en)
			}
			e.st.Applied[dev] = seq
		}
	}
	return nil
}

// push uploads local changes and writes them as log segment seq.
func (e *Engine) push(ctx context.Context, seq uint64) error {
	known := map[string]bool{}
	for _, set := range e.st.Global {
		for _, en := range set {
			for _, id := range en.Chunks {
				known[id] = true
			}
		}
	}
	seen := map[string]bool{}
	var entries []Entry
	err := filepath.WalkDir(e.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			e.Warn("%v", err)
			return nil
		}
		if p == e.Dir {
			return nil
		}
		if ignored(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(e.Dir, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if !d.Type().IsRegular() {
			e.Warn("skipping %s: not a regular file", name)
			return nil
		}
		// Store NFC; macOS resolves the NFC name to an NFD file, Linux doesn't.
		path := norm.NFC.String(name)
		if path != name {
			if _, err := os.Lstat(e.abs(path)); err != nil {
				e.Warn("skipping %s: name isn't Unicode NFC", name)
				return nil
			}
		}
		seen[path] = true
		fi, err := d.Info()
		if err != nil {
			e.Warn("%v", err)
			return nil
		}
		l, ok := e.st.Local[path]
		if ok && l.matches(fi) {
			return nil
		}
		en, err := e.upload(ctx, path, fi, known)
		if err != nil {
			e.Warn("%s: %v", path, err)
			return nil
		}
		set := e.st.Global[path]
		switch {
		case ok && l.Entry.sameContent(en): // touched, not changed
			e.st.Local[path] = stat(l.Entry, fi)
		case len(set) > 0 && winner(set).sameContent(en): // already synced, e.g. after losing local state
			e.st.Local[path] = stat(resolved(set), fi)
		default:
			en.Version = bump(l.Entry.Version, set, e.Device)
			entries = append(entries, en)
			e.st.Local[path] = stat(en, fi)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for path, l := range e.st.Local {
		if l.Entry.Deleted || seen[path] {
			continue
		}
		// Not seen can also mean skipped; only a missing file is a delete.
		if _, err := os.Lstat(e.abs(path)); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		en := Entry{Path: path, Deleted: true, MTime: time.Now().UnixNano(), Device: e.Device,
			Version: bump(l.Entry.Version, e.st.Global[path], e.Device)}
		entries = append(entries, en)
		e.st.Local[path] = local{Entry: en}
	}
	if len(entries) == 0 {
		return nil
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if err := e.put(ctx, logKey(e.Device, seq), b); err != nil {
		return err
	}
	for _, en := range entries {
		e.st.Global[en.Path] = add(e.st.Global[en.Path], en)
	}
	if e.st.Applied[e.Device] == seq-1 {
		e.st.Applied[e.Device] = seq
	}
	return nil
}

func (e *Engine) upload(ctx context.Context, path string, fi fs.FileInfo, known map[string]bool) (Entry, error) {
	f, err := os.Open(e.abs(path))
	if err != nil {
		return Entry{}, err
	}
	defer f.Close()
	en := Entry{Path: path, Size: fi.Size(), MTime: fi.ModTime().UnixNano(), Exec: isExec(fi), Device: e.Device}
	buf := make([]byte, chunkSize)
	var size int64
	for {
		n, err := io.ReadFull(f, buf)
		if n > 0 {
			id := e.Keys.ChunkID(buf[:n])
			if !known[id] {
				if err := e.put(ctx, chunkKey(id), buf[:n]); err != nil {
					return Entry{}, err
				}
				known[id] = true
			}
			en.Chunks = append(en.Chunks, id)
			size += int64(n)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return Entry{}, err
		}
	}
	after, err := os.Lstat(e.abs(path))
	if err != nil || size != fi.Size() || !stat(en, fi).matches(after) {
		return Entry{}, errors.New("changed while reading, retrying next round")
	}
	return en, nil
}

// reconcile makes each local file hold its path's winning version.
func (e *Engine) reconcile(ctx context.Context, stamp string) {
	for _, path := range slices.Sorted(maps.Keys(e.st.Global)) {
		set := e.st.Global[path]
		w := winner(set)
		l, ok := e.st.Local[path]
		switch {
		case ok && l.Entry.Version.compare(join(set)) == equal:
		case ok && l.Entry.sameContent(w):
			l.Entry = resolved(set)
			e.st.Local[path] = l
		case !ok && w.Deleted:
			e.st.Local[path] = local{Entry: resolved(set)}
		default:
			if err := e.apply(ctx, path, set, l, ok, stamp); err != nil {
				e.Warn("%s: %v", path, err)
			}
		}
	}
}

func (e *Engine) apply(ctx context.Context, path string, set []Entry, l local, have bool, stamp string) error {
	w, abs := winner(set), e.abs(path)
	gone := !have || l.Entry.Deleted
	if e.FoldCase && gone && !w.Deleted {
		for q, ql := range e.st.Local {
			if q != path && !ql.Entry.Deleted && strings.EqualFold(q, path) {
				return fmt.Errorf("differs only in case from %s, which this filesystem can't hold side by side", q)
			}
		}
	}
	if !e.unchanged(abs, l, gone) {
		if fi, err := os.Lstat(abs); err == nil && fi.IsDir() {
			return errors.New("a folder has the same name")
		}
		return nil // edited since the scan; the next round uploads it
	}
	var tmp string
	if !w.Deleted {
		var err error
		if tmp, err = e.download(ctx, w); err != nil {
			return err
		}
		defer os.Remove(tmp)
		if !e.unchanged(abs, l, gone) {
			return nil
		}
	}
	if !gone {
		// Our version is one of the survivors: it lost, so keep it under a new name.
		if !slices.ContainsFunc(set, func(s Entry) bool { return s.Version.compare(l.Entry.Version) == newer }) {
			if err := os.Rename(abs, e.freeName(conflictName(path, l.Entry))); err != nil {
				return err
			}
		} else if err := e.trash(path, stamp); err != nil {
			return err
		}
	}
	if w.Deleted {
		// Drop folders the delete emptied; Remove fails on non-empty ones.
		for d := pathpkg.Dir(path); d != "."; d = pathpkg.Dir(d) {
			if os.Remove(e.abs(d)) != nil {
				break
			}
		}
		e.st.Local[path] = local{Entry: resolved(set)}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, abs); err != nil {
		return err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return err
	}
	e.st.Local[path] = stat(resolved(set), fi)
	return nil
}

// unchanged reports whether the file on disk is still what the index says.
func (e *Engine) unchanged(abs string, l local, gone bool) bool {
	fi, err := os.Lstat(abs)
	if gone {
		return errors.Is(err, fs.ErrNotExist)
	}
	return err == nil && l.matches(fi)
}

// download writes w to a temp file in the synced folder and returns its path.
func (e *Engine) download(ctx context.Context, w Entry) (tmp string, err error) {
	perm := os.FileMode(0o666)
	if w.Exec {
		perm = 0o777
	}
	tmp = filepath.Join(e.Dir, metaDir, "tmp", rand.Text())
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chtimes(tmp, time.Unix(0, w.MTime), time.Unix(0, w.MTime))
		}
		if err != nil {
			os.Remove(tmp)
		}
	}()
	var size int64
	for _, id := range w.Chunks {
		b, err := e.get(ctx, chunkKey(id))
		if err != nil {
			return "", err
		}
		if e.Keys.ChunkID(b) != id {
			return "", fmt.Errorf("chunk %s doesn't match its ID", id)
		}
		if _, err := f.Write(b); err != nil {
			return "", err
		}
		size += int64(len(b))
	}
	if size != w.Size {
		return "", fmt.Errorf("downloaded %d bytes, want %d", size, w.Size)
	}
	return tmp, f.Sync()
}

func (e *Engine) trash(path, stamp string) error {
	dst := filepath.Join(e.Dir, metaDir, "trash", stamp, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(e.abs(path), dst)
}

// freeName returns path, or path with a number added if something already has that name.
func (e *Engine) freeName(path string) string {
	name := e.abs(path)
	ext := filepath.Ext(name)
	for i := 2; ; i++ {
		if _, err := os.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			return name
		}
		name = fmt.Sprintf("%s %d%s", strings.TrimSuffix(e.abs(path), ext), i, ext)
	}
}

// conflictName depends only on the losing entry, so devices that held the same
// loser create identical copies rather than a new conflict.
func conflictName(path string, loser Entry) string {
	base := pathpkg.Base(path)
	ext := pathpkg.Ext(base)
	if ext == base {
		ext = "" // dotfile like .bashrc
	}
	dev := loser.Device[:min(8, len(loser.Device))]
	when := time.Unix(0, loser.MTime).UTC().Format("20060102-150405")
	return fmt.Sprintf("%s (conflict %s %s)%s", strings.TrimSuffix(path, ext), dev, when, ext)
}

func (e *Engine) get(ctx context.Context, key string) ([]byte, error) {
	rc, err := e.Store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	return e.Keys.Open(key, b)
}

func (e *Engine) put(ctx context.Context, key string, plaintext []byte) error {
	return e.Store.Put(ctx, key, bytes.NewReader(e.Keys.Seal(key, plaintext)))
}

func (e *Engine) abs(path string) string { return filepath.Join(e.Dir, filepath.FromSlash(path)) }

func logKey(dev string, seq uint64) string { return fmt.Sprintf("logs/%s/%016d", dev, seq) }
func chunkKey(id string) string            { return "chunks/" + id[:2] + "/" + id }

// resolved is the winner under a version that supersedes every survivor,
// so the next local edit replaces all of them.
func resolved(set []Entry) Entry {
	w := winner(set)
	w.Version = join(set)
	return w
}

func stat(en Entry, fi fs.FileInfo) local {
	return local{Entry: en, Size: fi.Size(), MTime: fi.ModTime().UnixNano(), Exec: isExec(fi)}
}

func (l local) matches(fi fs.FileInfo) bool {
	return !l.Entry.Deleted && fi.Mode().IsRegular() && fi.Size() == l.Size &&
		fi.ModTime().UnixNano() == l.MTime && isExec(fi) == l.Exec
}

func isExec(fi fs.FileInfo) bool { return fi.Mode()&0o111 != 0 }

func ignored(name string) bool {
	return name == metaDir || name == ".DS_Store" || strings.HasSuffix(name, ".tmp") || strings.HasPrefix(name, "~$")
}

// validPath guards the local folder against entries from other devices' logs.
func validPath(p string) bool {
	if !fs.ValidPath(p) || p == "." || !norm.NFC.IsNormalString(p) {
		return false
	}
	return !slices.ContainsFunc(strings.Split(p, "/"), ignored)
}

// FoldsCase reports whether dir's filesystem treats "A" and "a" as one name (default on macOS).
func FoldsCase(dir string) (bool, error) {
	meta := filepath.Join(dir, metaDir)
	if err := os.MkdirAll(meta, 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(meta, "case-probe"), nil, 0o644); err != nil {
		return false, err
	}
	_, err := os.Lstat(filepath.Join(meta, "CASE-PROBE"))
	return err == nil, nil
}

func loadState(path string) (st state, raw []byte, err error) {
	st = state{Applied: map[string]uint64{}, Global: map[string][]Entry{}, Local: map[string]local{}}
	raw, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil, nil
	}
	if err != nil {
		return st, nil, err
	}
	return st, raw, json.Unmarshal(raw, &st)
}

// saveState skips the write when nothing changed, so idle rounds don't rewrite the index.
// shortcut: otherwise the whole index is rewritten; move to SQLite past ~100k files.
func saveState(path string, st state, old []byte) error {
	b, err := json.Marshal(st)
	if err != nil || bytes.Equal(b, old) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".index-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
