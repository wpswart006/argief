package store

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

var ctx = context.Background()

// testContract checks the behaviour sync relies on; every backend must pass it.
func testContract(t *testing.T, s Store) {
	put(t, s, "logs/dev1/0001", "a")
	put(t, s, "logs/dev1/0001", "b")
	if got := get(t, s, "logs/dev1/0001"); got != "b" {
		t.Fatalf("got %q", got)
	}
	if _, err := s.Get(ctx, "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing key: %v", err)
	}
	if err := s.Delete(ctx, "logs/dev1/0001"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "logs/dev1/0001"); err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := s.Get(ctx, "logs/dev1/0001"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("deleted key: %v", err)
	}

	for _, k := range []string{"a/b", "a-c", "a/d/e", "b", "vault.json"} {
		put(t, s, k, k)
	}
	for prefix, want := range map[string][]string{
		"":     {"a-c", "a/b", "a/d/e", "b", "vault.json"},
		"a":    {"a-c", "a/b", "a/d/e"},
		"a/":   {"a/b", "a/d/e"},
		"a/d":  {"a/d/e"},
		"x/y/": nil,
	} {
		got, err := s.List(ctx, prefix)
		if err != nil {
			t.Fatalf("List %q: %v", prefix, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("List %q = %q, want %q", prefix, got, want)
		}
	}
}

func put(t *testing.T, s Store, key, val string) {
	t.Helper()
	if err := s.Put(ctx, key, strings.NewReader(val)); err != nil {
		t.Fatalf("Put %q: %v", key, err)
	}
}

func get(t *testing.T, s Store, key string) string {
	t.Helper()
	rc, err := s.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get %q: %v", key, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	for _, u := range []string{dir, "file://" + dir, "s3://host/bucket", "s3+http://127.0.0.1:9000/bucket/team"} {
		if _, err := Open(u); err != nil {
			t.Errorf("Open %q: %v", u, err)
		}
	}
	if _, err := Open("ftp://host/x"); err == nil {
		t.Error("Open ftp:// succeeded")
	}
}
