package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalContract(t *testing.T) {
	s, _ := NewLocal(t.TempDir())
	testContract(t, s)
}

func TestLocalHidesInFlightPuts(t *testing.T) {
	root := t.TempDir()
	s, _ := NewLocal(root)
	put(t, s, "a", "a")
	os.WriteFile(filepath.Join(root, tmpDir, "partial"), nil, 0o666)
	if got, _ := s.List(ctx, ""); len(got) != 1 {
		t.Fatalf("List = %q", got)
	}
}

func TestLocalRejectsEscapingKeys(t *testing.T) {
	s, _ := NewLocal(t.TempDir())
	for _, k := range []string{"", ".", "../x", "/etc/passwd", "a//b", "a/../../b", ".tmp", ".tmp/x"} {
		if err := s.Put(ctx, k, strings.NewReader("x")); err == nil {
			t.Errorf("Put %q succeeded", k)
		}
	}
	if _, err := s.List(ctx, "../"); err == nil {
		t.Error("List ../ succeeded")
	}
}
