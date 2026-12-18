package engine

import (
	"cmp"
	"maps"
	"slices"
)

// Version is a version vector: per device, how many changes to a path it has seen.
type Version map[string]uint64

type order int

const (
	equal order = iota
	newer
	older
	concurrent
)

// compare says how a relates to b.
func (a Version) compare(b Version) order {
	aMore, bMore := false, false
	for d, n := range a {
		if n > b[d] {
			aMore = true
		}
	}
	for d, n := range b {
		if n > a[d] {
			bMore = true
		}
	}
	switch {
	case aMore && bMore:
		return concurrent
	case aMore:
		return newer
	case bMore:
		return older
	}
	return equal
}

// Entry is one version of one file, as written to a device's log.
type Entry struct {
	Path    string   `json:"path"` // NFC, '/'-separated, relative to the synced folder
	Deleted bool     `json:"deleted,omitempty"`
	Size    int64    `json:"size"`
	MTime   int64    `json:"mtime"` // unix nanoseconds
	Exec    bool     `json:"exec,omitempty"`
	Chunks  []string `json:"chunks,omitempty"`
	Version Version  `json:"version"`
	Device  string   `json:"device"` // author; taken from the log's key, never from the entry
}

func (e Entry) sameContent(o Entry) bool {
	return e.Deleted == o.Deleted && (e.Deleted || e.Exec == o.Exec && slices.Equal(e.Chunks, o.Chunks))
}

// add puts e into the set of versions no other version supersedes.
// The result depends only on which entries were added, not their order,
// so every device converges on the same set.
func add(set []Entry, e Entry) []Entry {
	var out []Entry
	for _, x := range set {
		switch x.Version.compare(e.Version) {
		case newer, equal:
			return set
		case concurrent:
			out = append(out, x)
		}
	}
	return append(out, e)
}

// winner picks the version every device shows at the path:
// edits beat deletes, then the latest mtime, then the highest device ID.
func winner(set []Entry) Entry {
	return slices.MaxFunc(set, func(a, b Entry) int {
		switch {
		case a.Deleted != b.Deleted:
			if a.Deleted {
				return -1
			}
			return 1
		case a.MTime != b.MTime:
			return cmp.Compare(a.MTime, b.MTime)
		}
		return cmp.Compare(a.Device, b.Device)
	})
}

// join is the version that supersedes every version in set.
func join(set []Entry) Version {
	v := Version{}
	for _, e := range set {
		for d, n := range e.Version {
			v[d] = max(v[d], n)
		}
	}
	return v
}

// bump returns a version for a local change based on base that is newer than
// anything this device wrote to the path before, even if local state was lost.
func bump(base Version, set []Entry, device string) Version {
	v := maps.Clone(base)
	if v == nil {
		v = Version{}
	}
	for _, e := range set {
		v[device] = max(v[device], e.Version[device])
	}
	v[device]++
	return v
}
