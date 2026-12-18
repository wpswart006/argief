package engine

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func (v *env) count(prefix string) int {
	keys, _ := v.store.List(ctx, prefix)
	return len(keys)
}

func TestCompactionKeepsLateNewAndResetDevicesWorking(t *testing.T) {
	keepLogs = 2
	t.Cleanup(func() { keepLogs = 100 })
	v := newEnv(t)
	a, b := v.device("AAAA"), v.device("BBBB")
	write(t, a, "first.txt", "1", base)
	v.sync(a, b) // b stops here, at a's first segment
	for i := range 10 {
		write(t, a, fmt.Sprintf("f%d.txt", i), "x", base)
		v.sync(a)
	}
	if n := v.count("logs/AAAA/"); n >= 2*keepLogs+1 {
		t.Fatalf("%d log segments left, want compaction", n)
	}
	if n := v.count("snapshots/AAAA/"); n != 1 {
		t.Fatalf("%d snapshots, want 1", n)
	}

	v.sync(b) // its next segment is gone: loads the snapshot
	sameTrees(t, a, b)
	c := v.device("CCCC")
	v.sync(c)
	sameTrees(t, a, c)

	// A loses its index: it must neither reuse a seq nor re-upload.
	logs, _ := v.store.List(ctx, "logs/AAAA/")
	snaps, _ := v.store.List(ctx, "snapshots/AAAA/")
	newest := max(slices.Max(logs)[len("logs/"):], slices.Max(snaps)[len("snapshots/"):])
	os.Remove(a.State)
	v.sync(a)
	if after, _ := v.store.List(ctx, "logs/AAAA/"); slices.Max(after) != slices.Max(logs) {
		t.Fatal("re-uploaded after losing the index")
	}
	write(t, a, "after.txt", "new", base)
	v.sync(a, b)
	after, _ := v.store.List(ctx, "logs/AAAA/")
	if got := slices.Max(after)[len("logs/"):]; got <= newest {
		t.Fatalf("wrote %s, not after %s", got, newest)
	}
	sameTrees(t, a, b)
}

func TestGCDeletesOnlyChunksUnusedForLong(t *testing.T) {
	v := newEnv(t)
	a, b := v.device("AAAA"), v.device("BBBB")
	now := base
	a.now = func() time.Time { return now }
	gc := func(want int) {
		t.Helper()
		n, err := a.GC(ctx)
		if err != nil || n != want {
			t.Fatalf("GC deleted %d, %v; want %d", n, err, want)
		}
	}
	write(t, a, "f.txt", "old content", base)
	write(t, a, "tmp.txt", "reused later", base)
	v.sync(a, b)
	write(t, a, "f.txt", "new content", base.Add(time.Minute))
	os.Remove(a.abs("tmp.txt"))
	v.sync(a, b)
	chunks := v.count("chunks/")

	gc(0) // both old chunks noted as unused
	write(t, b, "copy.txt", "reused later", base)
	v.sync(b) // b uses that content again
	now = now.Add(gcAfter - time.Hour)
	gc(0)
	now = now.Add(2 * time.Hour)
	gc(1) // "old content" only
	if v.count("chunks/") != chunks-1 {
		t.Fatal("wrong chunk count after GC")
	}
	c := v.device("CCCC")
	v.sync(c)
	if got := sameTrees(t, a, c); got["copy.txt"] != "reused later" || got["f.txt"] != "new content" {
		t.Fatalf("got %v", got)
	}
}

func TestGCRefusesWhenBehind(t *testing.T) {
	v := newEnv(t)
	a := v.device("AAAA")
	v.store.Put(ctx, logKey("XXXX", 2), bytes.NewReader(nil)) // seq 1 not visible yet
	if _, err := a.GC(ctx); err == nil || !strings.Contains(err.Error(), "XXXX") {
		t.Fatalf("GC while behind: %v", err)
	}
}

func TestPurgesOldTrash(t *testing.T) {
	v := newEnv(t)
	a := v.device("AAAA")
	a.now = func() time.Time { return base }
	dir := func(age time.Duration) string {
		p := filepath.Join(a.Dir, metaDir, "trash", base.Add(-age).Format(stampFormat))
		os.MkdirAll(filepath.Join(p, "sub"), 0o755)
		return p
	}
	old, recent := dir(trashFor+48*time.Hour), dir(trashFor-48*time.Hour)
	v.sync(a)
	if _, err := os.Stat(old); err == nil {
		t.Error("old trash kept")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Error("recent trash purged")
	}
}
