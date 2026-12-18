package store

import (
	"crypto/rand"
	"os"
	"testing"
)

func TestS3URL(t *testing.T) {
	for u, want := range map[string][2]string{
		"s3://host/bucket":                   {"bucket", ""},
		"s3://host/bucket/":                  {"bucket", ""},
		"s3+http://host:9000/bucket/team/a/": {"bucket", "team/a/"},
	} {
		s, err := NewS3(u)
		if err != nil {
			t.Fatalf("NewS3 %q: %v", u, err)
		}
		if s.bucket != want[0] || s.prefix != want[1] {
			t.Errorf("NewS3 %q: bucket %q prefix %q, want %q", u, s.bucket, s.prefix, want)
		}
	}
	for _, u := range []string{"s3://host", "s3:///bucket", "s3://key:secret@host/bucket", "s3://host/bucket?x=1", "http://host/bucket"} {
		if _, err := NewS3(u); err == nil {
			t.Errorf("NewS3 %q succeeded", u)
		}
	}
}

// Integration test against a real S3 server, e.g. Garage:
//
//	ARGIEF_S3_TEST_URL=s3+http://127.0.0.1:3900/test AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=... go test ./store
//
// memory/s3-test-server.md has the steps for a throwaway Garage server in Docker.
func TestS3Contract(t *testing.T) {
	base := os.Getenv("ARGIEF_S3_TEST_URL")
	if base == "" {
		t.Skip("ARGIEF_S3_TEST_URL not set")
	}
	s, err := NewS3(base + "/run-" + rand.Text()) // own prefix, so runs don't collide
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		keys, _ := s.List(ctx, "")
		for _, k := range keys {
			s.Delete(ctx, k)
		}
	})
	testContract(t, s)
}
