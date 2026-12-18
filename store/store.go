// Package store is the pluggable storage engine: a flat namespace of write-once objects.
package store

import (
	"context"
	"fmt"
	"io"
	"strings"
)

// Store is everything sync needs from a storage backend.
type Store interface {
	// Put stores r under key atomically: the object is fully visible or absent.
	Put(ctx context.Context, key string, r io.Reader) error
	// Get returns an error wrapping fs.ErrNotExist when key is missing.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// List returns all keys starting with prefix, sorted.
	List(ctx context.Context, prefix string) ([]string, error)
	// Delete removes key; deleting a missing key is not an error.
	Delete(ctx context.Context, key string) error
}

// Open returns the store for url: s3:// or s3+http:// is a bucket,
// a plain path or file:// URL is a local directory.
func Open(url string) (Store, error) {
	if p, ok := strings.CutPrefix(url, "file://"); ok {
		return NewLocal(p)
	}
	if strings.HasPrefix(url, "s3://") || strings.HasPrefix(url, "s3+http://") {
		return NewS3(url)
	}
	if strings.Contains(url, "://") {
		return nil, fmt.Errorf("unsupported store %q", url)
	}
	return NewLocal(url)
}
