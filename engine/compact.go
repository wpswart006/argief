package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	// keepLogs is how many of its newest log segments a device keeps after a snapshot;
	// devices further behind than that load the snapshot instead.
	keepLogs = 100
	// gcAfter is how long a chunk must stay unused before GC deletes it. Chunks are
	// uploaded before the log entry that uses them, so this must far exceed any round.
	gcAfter = 7 * 24 * time.Hour
	// trashFor is how long replaced and deleted local files stay in the trash.
	trashFor = 30 * 24 * time.Hour
)

const stampFormat = "20060102-150405"

// snapshot is a device's merged view: every log up to Applied, compacted.
type snapshot struct {
	Applied map[string]uint64  `json:"applied"`
	Global  map[string][]Entry `json:"global"`
}

func snapshotKey(dev string, seq uint64) string { return fmt.Sprintf("snapshots/%s/%016d", dev, seq) }

// listSeqs lists <prefix><device>/<seq> keys as seqs per device.
func (e *Engine) listSeqs(ctx context.Context, prefix string) (map[string]map[uint64]bool, error) {
	keys, err := e.Store.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := map[string]map[uint64]bool{}
	for _, k := range keys {
		parts := strings.Split(strings.TrimPrefix(k, prefix), "/")
		seq, err := strconv.ParseUint(parts[len(parts)-1], 10, 64)
		if len(parts) != 2 || err != nil {
			continue
		}
		if out[parts[0]] == nil {
			out[parts[0]] = map[uint64]bool{}
		}
		out[parts[0]][seq] = true
	}
	return out, nil
}

// loadSnapshots merges a device's latest snapshot when the next log we need from it was compacted away.
// Merging is safe because add keeps the same survivors whatever order entries arrive in.
func (e *Engine) loadSnapshots(ctx context.Context, logs, snaps map[string]map[uint64]bool) error {
	for dev, seqs := range snaps {
		latest := slices.Max(slices.Collect(maps.Keys(seqs)))
		if latest <= e.st.Applied[dev] || logs[dev][e.st.Applied[dev]+1] {
			continue
		}
		key := snapshotKey(dev, latest)
		b, err := e.get(ctx, key)
		if err != nil {
			return err
		}
		var snap snapshot
		if err := json.Unmarshal(b, &snap); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		for path, set := range snap.Global {
			if !validPath(path) {
				e.Warn("ignoring invalid path %q in %s", path, key)
				continue
			}
			for _, en := range set {
				en.Path = path
				e.st.Global[path] = add(e.st.Global[path], en)
			}
		}
		for d, seq := range snap.Applied {
			e.st.Applied[d] = max(e.st.Applied[d], seq)
		}
	}
	return nil
}

// compact snapshots this device's view once it has 2*keepLogs log segments,
// then deletes all but its newest keepLogs segments and its older snapshots.
func (e *Engine) compact(ctx context.Context, own, ownSnaps map[uint64]bool) error {
	seq := e.st.Applied[e.Device]
	if len(own) < 2*keepLogs || seq < slices.Max(slices.Collect(maps.Keys(own))) {
		return nil
	}
	b, err := json.Marshal(snapshot{e.st.Applied, e.st.Global})
	if err != nil {
		return err
	}
	// Snapshot first: a crash before the deletes only leaves extra logs for next time.
	if err := e.put(ctx, snapshotKey(e.Device, seq), b); err != nil {
		return err
	}
	for s := range own {
		if s+uint64(keepLogs) <= seq {
			if err := e.Store.Delete(ctx, logKey(e.Device, s)); err != nil {
				return err
			}
		}
	}
	for s := range ownSnaps {
		if s < seq {
			if err := e.Store.Delete(ctx, snapshotKey(e.Device, s)); err != nil {
				return err
			}
		}
	}
	return nil
}

// GC syncs, then deletes chunks that no surviving version has used for gcAfter.
// A chunk is first noted as unused and only deleted on a later run, since storage
// gives no reliable object ages.
// Known limit: a device that re-uploads an unused chunk's exact content between this
// run's catch-up and its delete loses that chunk; the window is a few seconds once per run.
func (e *Engine) GC(ctx context.Context) (deleted int, err error) {
	if err := e.Sync(ctx); err != nil {
		return 0, err
	}
	unlock, err := lock(e.State + ".lock")
	if err != nil {
		return 0, err
	}
	defer unlock()
	var raw []byte
	if e.st, raw, err = loadState(e.State); err != nil {
		return 0, err
	}
	// Catch up again: a chunk is only unused if no device's newest entry uses it.
	logs, err := e.listSeqs(ctx, "logs/")
	if err != nil {
		return 0, err
	}
	snaps, err := e.listSeqs(ctx, "snapshots/")
	if err != nil {
		return 0, err
	}
	if err := e.loadSnapshots(ctx, logs, snaps); err != nil {
		return 0, err
	}
	if err := e.pull(ctx, logs); err != nil {
		return 0, err
	}
	for dev, seqs := range logs {
		for seq := range seqs {
			if seq > e.st.Applied[dev] {
				return 0, fmt.Errorf("can't read all of device %s's log yet, try again later", dev)
			}
		}
	}

	used := map[string]bool{}
	for _, set := range e.st.Global {
		for _, en := range set {
			for _, id := range en.Chunks {
				used[id] = true
			}
		}
	}
	keys, err := e.Store.List(ctx, "chunks/")
	if err != nil {
		return 0, err
	}
	now, unused := e.clock(), map[string]int64{}
	for _, k := range keys {
		id := pathpkg.Base(k)
		if used[id] {
			continue
		}
		since, ok := e.st.Unused[id]
		if !ok {
			since = now.Unix()
		}
		if now.Sub(time.Unix(since, 0)) < gcAfter {
			unused[id] = since
		} else if derr := e.Store.Delete(ctx, k); derr != nil {
			unused[id], err = since, derr
		} else {
			deleted++
		}
	}
	e.st.Unused = unused
	if serr := saveState(e.State, e.st, raw); err == nil {
		err = serr
	}
	return deleted, err
}

// purgeTrash deletes trash folders older than trashFor.
func (e *Engine) purgeTrash() {
	dir := filepath.Join(e.Dir, metaDir, "trash")
	ents, _ := os.ReadDir(dir)
	for _, d := range ents {
		t, err := time.ParseInLocation(stampFormat, d.Name(), time.Local)
		if err == nil && e.clock().Sub(t) > trashFor {
			if err := os.RemoveAll(filepath.Join(dir, d.Name())); err != nil {
				e.Warn("purging trash: %v", err)
			}
		}
	}
}

func (e *Engine) clock() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}
