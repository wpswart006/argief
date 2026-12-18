package engine

import (
	"slices"
	"testing"
)

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		a, b Version
		want order
	}{
		{Version{}, nil, equal},
		{Version{"A": 1}, Version{"A": 1}, equal},
		{Version{"A": 2}, Version{"A": 1}, newer},
		{Version{"A": 1}, Version{"A": 1, "B": 1}, older},
		{Version{"A": 2}, Version{"A": 1, "B": 1}, concurrent},
	} {
		if got := c.a.compare(c.b); got != c.want {
			t.Errorf("%v vs %v = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestAddIsOrderIndependent(t *testing.T) {
	entries := []Entry{
		{Device: "A", Version: Version{"A": 1}},
		{Device: "A", Version: Version{"A": 2}},                 // supersedes A:1
		{Device: "B", Version: Version{"A": 1, "B": 1}},         // concurrent with A:2
		{Device: "C", Version: Version{"A": 1, "B": 1, "C": 1}}, // supersedes B's
	}
	var want []string
	for _, perm := range permutations(len(entries)) {
		var set []Entry
		for _, i := range perm {
			set = add(set, entries[i])
		}
		var got []string
		for _, e := range set {
			got = append(got, e.Device)
		}
		slices.Sort(got)
		if want == nil {
			want = got
		}
		if !slices.Equal(got, want) {
			t.Fatalf("order %v gave %v, other orders %v", perm, got, want)
		}
	}
	if !slices.Equal(want, []string{"A", "C"}) {
		t.Fatalf("survivors %v, want [A C]", want)
	}
}

func TestWinner(t *testing.T) {
	edit := Entry{Device: "A", MTime: 1}
	del := Entry{Device: "B", MTime: 9, Deleted: true}
	later := Entry{Device: "A", MTime: 2}
	sameTimeHigherDevice := Entry{Device: "B", MTime: 2}
	for _, c := range []struct {
		set  []Entry
		want Entry
	}{
		{[]Entry{del, edit}, edit},
		{[]Entry{edit, later}, later},
		{[]Entry{sameTimeHigherDevice, later}, sameTimeHigherDevice},
	} {
		for _, set := range [][]Entry{c.set, {c.set[1], c.set[0]}} {
			if got := winner(set); got.Device != c.want.Device || got.MTime != c.want.MTime {
				t.Errorf("winner(%v) = %v, want %v", set, got, c.want)
			}
		}
	}
}

func TestBumpAfterLostState(t *testing.T) {
	// The device already logged A:3 but lost its index, so base is older.
	set := []Entry{{Version: Version{"A": 3, "B": 1}}}
	v := bump(Version{"A": 1}, set, "A")
	if v["A"] != 4 {
		t.Fatalf("bump = %v, want A:4", v)
	}
	if v.compare(set[0].Version) != concurrent {
		t.Fatalf("bump must not claim to have seen B's change: %v", v)
	}
}

func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			out = append(out, slices.Insert(slices.Clone(p), i, n-1))
		}
	}
	return out
}
