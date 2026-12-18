package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"argief/store"
	"argief/vault"
)

var (
	ctx  = context.Background()
	base = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
)

type env struct {
	t     *testing.T
	root  string // store directory
	store store.Store
	keys  *vault.Keys
}

func newEnv(t *testing.T) *env {
	root := t.TempDir()
	s, _ := store.NewLocal(root)
	keys, _ := vault.New(bytes.Repeat([]byte{7}, 32))
	return &env{t, root, s, keys}
}

func (v *env) device(name string) *Engine {
	d := v.t.TempDir()
	dir := filepath.Join(d, "Team")
	os.MkdirAll(dir, 0o755)
	return &Engine{Store: v.store, Keys: v.keys, Dir: dir, Device: name,
		State: filepath.Join(d, "index.json"), Warn: v.t.Logf}
}

func (v *env) sync(devs ...*Engine) {
	v.t.Helper()
	for _, d := range devs {
		if err := d.Sync(ctx); err != nil {
			v.t.Fatalf("%s: %v", d.Device, err)
		}
	}
}

func (v *env) logCount() int {
	keys, _ := v.store.List(ctx, "logs/")
	return len(keys)
}

func write(t *testing.T, d *Engine, path, content string, mtime time.Time) {
	t.Helper()
	p := d.abs(path)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(p, mtime, mtime)
}

// tree is the synced folder's content, without argief's own files.
func tree(t *testing.T, d *Engine) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(d.Dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if ignored(de.Name()) && de.IsDir() {
			return fs.SkipDir
		}
		if !de.IsDir() && !ignored(de.Name()) {
			rel, _ := filepath.Rel(d.Dir, p)
			b, _ := os.ReadFile(p)
			out[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	return out
}

func sameTrees(t *testing.T, a, b *Engine) map[string]string {
	t.Helper()
	ta, tb := tree(t, a), tree(t, b)
	if !maps.Equal(ta, tb) {
		t.Fatalf("trees differ:\n%s: %v\n%s: %v", a.Device, keysOf(ta), b.Device, keysOf(tb))
	}
	return ta
}

func keysOf(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestPropagatesCreateEditDelete(t *testing.T) {
	v := newEnv(t)
	a, b := v.device("AAAAAAAAAA"), v.device("BBBBBBBBBB")
	big := strings.Repeat("0123456789abcdef", chunkSize/16*2+1000) // 2 identical chunks + a tail
	write(t, a, "hello.txt", "hello secret world", base)
	write(t, a, "docs/deep/big.bin", big, base)
	write(t, a, "empty", "", base)
	write(t, a, "run.sh", "#!/bin/sh", base)
	os.Chmod(a.abs("run.sh"), 0o755)
	write(t, a, ".DS_Store", "junk", base)
	v.sync(a, b)

	got := tree(t, b)
	if len(got) != 4 || got["hello.txt"] != "hello secret world" || got["docs/deep/big.bin"] != big || got["empty"] != "" {
		t.Fatalf("b has %v", keysOf(got))
	}
	if fi, _ := os.Stat(b.abs("run.sh")); fi.Mode()&0o100 == 0 {
		t.Error("exec bit lost")
	}
	if fi, _ := os.Stat(b.abs("hello.txt")); !fi.ModTime().Equal(base) {
		t.Errorf("mtime %v, want %v", fi.ModTime(), base)
	}
	filepath.WalkDir(v.root, func(p string, de fs.DirEntry, err error) error {
		if strings.Contains(p, "hello") || strings.Contains(p, "docs") {
			t.Errorf("plaintext name in store: %s", p)
		}
		if b, _ := os.ReadFile(p); !de.IsDir() && bytes.Contains(b, []byte("secret")) {
			t.Errorf("plaintext content in store: %s", p)
		}
		return nil
	})
	if chunks, _ := v.store.List(ctx, "chunks/"); len(chunks) != 4 { // hello, big's chunk + tail, run.sh
		t.Errorf("%d chunks stored, want 4 (identical chunks stored once)", len(chunks))
	}

	write(t, b, "hello.txt", "edited", base.Add(time.Minute))
	os.Remove(b.abs("docs/deep/big.bin"))
	v.sync(b, a)
	sameTrees(t, a, b)
	if _, err := os.Stat(a.abs("docs")); err == nil {
		t.Error("emptied folders left behind")
	}
	trash, _ := filepath.Glob(filepath.Join(a.Dir, metaDir, "trash", "*", "docs", "deep", "big.bin"))
	if len(trash) != 1 {
		t.Error("deleted file not in trash")
	}
	trash, _ = filepath.Glob(filepath.Join(a.Dir, metaDir, "trash", "*", "hello.txt"))
	if len(trash) != 1 {
		t.Error("overwritten file not in trash")
	}

	n := v.logCount()
	before, _ := os.Stat(a.State)
	v.sync(a, b, a, b)
	if v.logCount() != n {
		t.Error("idle rounds wrote logs")
	}
	if after, _ := os.Stat(a.State); !after.ModTime().Equal(before.ModTime()) {
		t.Error("idle rounds rewrote the index")
	}
}

func TestOfflineEditsToDifferentFilesMerge(t *testing.T) {
	v := newEnv(t)
	a, b := v.device("AAAA"), v.device("BBBB")
	write(t, a, "shared.txt", "v1", base)
	v.sync(a, b)
	write(t, a, "from-a.txt", "a", base)
	write(t, b, "from-b.txt", "b", base)
	write(t, b, "shared.txt", "v2", base.Add(time.Minute))
	v.sync(a, b, a)
	got := sameTrees(t, a, b)
	if len(got) != 3 || got["shared.txt"] != "v2" {
		t.Fatalf("got %v", got)
	}
}

func TestConcurrentEditKeepsBothVersions(t *testing.T) {
	v := newEnv(t)
	a, b, c := v.device("AAAA"), v.device("BBBB"), v.device("CCCC")
	write(t, a, "notes.txt", "v1", base)
	v.sync(a, b, c)
	write(t, a, "notes.txt", "from a", base.Add(1*time.Minute))
	write(t, b, "notes.txt", "from b", base.Add(2*time.Minute)) // later mtime wins
	v.sync(a, b, c, a, a, b, c)                                 // the conflict copy is made in one round, uploaded in the next

	got := sameTrees(t, a, b)
	sameTrees(t, b, c)
	wantCopy := "notes (conflict AAAA 20261217-120100).txt"
	if len(got) != 2 || got["notes.txt"] != "from b" || got[wantCopy] != "from a" {
		t.Fatalf("got %v", got)
	}
	s, err := ReadStatus(a.State)
	if err != nil || s.Files != 2 || s.Devices != 2 || // C never wrote
		!slices.Equal(s.Conflicts, []string{wantCopy}) || time.Since(s.LastSync) > time.Minute {
		t.Fatalf("status %+v, %v", s, err)
	}

	// Resolved: the next edit replaces every version, with no new conflict.
	write(t, c, "notes.txt", "merged", base.Add(-time.Hour)) // even with an older clock
	v.sync(c, a, b)
	got = sameTrees(t, a, c)
	if len(got) != 2 || got["notes.txt"] != "merged" {
		t.Fatalf("after resolving got %v", got)
	}
}

func TestEditBeatsConcurrentDelete(t *testing.T) {
	v := newEnv(t)
	a, b := v.device("AAAA"), v.device("BBBB")
	write(t, a, "f.txt", "v1", base)
	v.sync(a, b)
	os.Remove(a.abs("f.txt"))
	write(t, b, "f.txt", "kept", base.Add(time.Minute))
	v.sync(a, b, a)
	if got := sameTrees(t, a, b); len(got) != 1 || got["f.txt"] != "kept" {
		t.Fatalf("got %v", got)
	}
}

func TestCaseCollisionOnCaseInsensitiveFS(t *testing.T) {
	v := newEnv(t)
	a, b := v.device("AAAA"), v.device("BBBB")
	b.FoldCase = true
	var warnings []string
	b.Warn = func(f string, args ...any) { warnings = append(warnings, fmt.Sprintf(f, args...)) }
	write(t, a, "Readme.txt", "upper", base)
	write(t, a, "readme.txt", "lower", base)
	v.sync(a, b)
	if got := tree(t, b); len(got) != 1 || got["Readme.txt"] != "upper" {
		t.Fatalf("b has %v", got)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "differs only in case") {
		t.Fatalf("warnings %q", warnings)
	}
}

func TestLostIndexCausesNoConflictsOrUploads(t *testing.T) {
	v := newEnv(t)
	a, b := v.device("AAAA"), v.device("BBBB")
	write(t, a, "x.txt", "x", base)
	write(t, b, "y.txt", "y", base)
	v.sync(a, b, a)
	n := v.logCount()
	os.Remove(a.State)
	v.sync(a, b)
	if v.logCount() != n {
		t.Error("re-uploaded after losing the index")
	}
	if got := sameTrees(t, a, b); len(got) != 2 {
		t.Fatalf("got %v", got)
	}
}

func TestRejectsHostilePathsFromLogs(t *testing.T) {
	v := newEnv(t)
	b := v.device("BBBB")
	entries, _ := json.Marshal([]Entry{
		{Path: "../escape", Version: Version{"EVIL": 1}},
		{Path: "/etc/evil", Version: Version{"EVIL": 2}},
		{Path: ".argief/trash/x", Version: Version{"EVIL": 3}},
		{Path: "ok.txt", Version: Version{"EVIL": 4}},
	})
	key := logKey("EVIL", 1)
	v.store.Put(ctx, key, bytes.NewReader(v.keys.Seal(key, entries)))
	b.Warn = func(string, ...any) {}
	v.sync(b)
	if got := tree(t, b); len(got) != 1 || got["ok.txt"] != "" {
		t.Fatalf("b has %v", got)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(b.Dir), "escape")); err == nil {
		t.Fatal("wrote outside the synced folder")
	}
}

func TestTamperedLogFailsLoudly(t *testing.T) {
	v := newEnv(t)
	a, b := v.device("AAAA"), v.device("BBBB")
	write(t, a, "f", "x", base)
	v.sync(a)
	p := filepath.Join(v.root, "logs", "AAAA", "0000000000000001")
	blob, _ := os.ReadFile(p)
	blob[len(blob)-1] ^= 1
	os.WriteFile(p, blob, 0o644)
	if err := b.Sync(ctx); err == nil {
		t.Fatal("sync accepted a tampered log")
	}
}

func TestConflictName(t *testing.T) {
	l := Entry{Device: "ABCDEFGHIJKL", MTime: base.UnixNano()}
	for path, want := range map[string]string{
		"a/report.pdf": "a/report (conflict ABCDEFGH 20261217-120000).pdf",
		".bashrc":      ".bashrc (conflict ABCDEFGH 20261217-120000)",
		"Makefile":     "Makefile (conflict ABCDEFGH 20261217-120000)",
	} {
		if got := conflictName(path, l); got != want {
			t.Errorf("conflictName(%q) = %q, want %q", path, got, want)
		}
	}
}

// faulty fails the store operation numbered failAt, as a dropped connection or a crash would.
type faulty struct {
	store.Store
	ops, failAt int
}

func (f *faulty) fault() error {
	if f.ops++; f.ops == f.failAt {
		return errors.New("injected fault")
	}
	return nil
}

func (f *faulty) Put(ctx context.Context, key string, r io.Reader) error {
	if err := f.fault(); err != nil {
		return err
	}
	return f.Store.Put(ctx, key, r)
}

func (f *faulty) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := f.fault(); err != nil {
		return nil, err
	}
	return f.Store.Get(ctx, key)
}

func (f *faulty) List(ctx context.Context, prefix string) ([]string, error) {
	if err := f.fault(); err != nil {
		return nil, err
	}
	return f.Store.List(ctx, prefix)
}

func TestRecoversFromStoreFaultAtAnyPoint(t *testing.T) {
	want := map[string]string{"keep.txt": "keep", "edit.txt": "v2", "new.txt": "new", "from-b.txt": "b"}
	for failAt := 1; ; failAt++ {
		v := newEnv(t)
		a, b := v.device("AAAA"), v.device("BBBB")
		write(t, a, "keep.txt", "keep", base)
		write(t, a, "edit.txt", "v1", base)
		write(t, a, "gone.txt", "gone", base)
		v.sync(a, b)
		// A round for A that pulls, uploads, deletes and downloads.
		write(t, a, "edit.txt", "v2", base.Add(time.Minute))
		write(t, a, "new.txt", "new", base)
		os.Remove(a.abs("gone.txt"))
		write(t, b, "from-b.txt", "b", base)
		v.sync(b)

		f := &faulty{Store: v.store, failAt: failAt}
		a.Store, a.Warn = f, func(string, ...any) {}
		err := a.Sync(ctx)
		if f.ops < failAt { // the round ended before the fault: every operation has been covered
			if err != nil || failAt < 5 {
				t.Fatalf("clean round failed or too short: %d ops, %v", f.ops, err)
			}
			t.Logf("covered a fault at each of %d store operations", f.ops)
			return
		}
		v.sync(a, b, a, b)
		if got := sameTrees(t, a, b); !maps.Equal(got, want) {
			t.Fatalf("fault at op %d: got %v", failAt, got)
		}
	}
}
