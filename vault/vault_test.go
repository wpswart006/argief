package vault

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func TestCreateUnlock(t *testing.T) {
	master, data, err := Create("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Unlock(data, "correct horse")
	if err != nil || !bytes.Equal(got, master) {
		t.Fatalf("Unlock = %x, %v; want %x", got, err, master)
	}
	if _, err := Unlock(data, "wrong horse"); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
}

func TestUnlockRejectsTamperedVault(t *testing.T) {
	_, data, _ := Create("pw")
	for name, mutate := range map[string]func(*vaultFile){
		"weaker kdf":  func(v *vaultFile) { v.Argon2id.Time = 1 },
		"huge memory": func(v *vaultFile) { v.Argon2id.MemoryKiB = 1 << 31 },
		"zero time":   func(v *vaultFile) { v.Argon2id.Time = 0 },
		"version":     func(v *vaultFile) { v.Version = 2 },
		"short key":   func(v *vaultFile) { v.WrappedKey = v.WrappedKey[:10] },
		"flipped key": func(v *vaultFile) { v.WrappedKey[30] ^= 1 },
	} {
		var v vaultFile
		json.Unmarshal(data, &v)
		mutate(&v)
		bad, _ := json.Marshal(v)
		if _, err := Unlock(bad, "pw"); err == nil {
			t.Errorf("%s: Unlock succeeded", name)
		}
	}
	if _, err := Unlock([]byte("not json"), "pw"); err == nil {
		t.Error("garbage: Unlock succeeded")
	}
}

func TestSealOpen(t *testing.T) {
	k, _ := New(bytes.Repeat([]byte{1}, 32))
	blob := k.Seal("chunks/ab/abcd", []byte("hello"))
	pt, err := k.Open("chunks/ab/abcd", blob)
	if err != nil || string(pt) != "hello" {
		t.Fatalf("Open = %q, %v", pt, err)
	}
	if bytes.Contains(blob, []byte("hello")) {
		t.Fatal("plaintext visible in blob")
	}
	if bytes.Equal(blob, k.Seal("chunks/ab/abcd", []byte("hello"))) {
		t.Fatal("nonce reused")
	}

	other, _ := New(bytes.Repeat([]byte{2}, 32))
	if id := k.ChunkID([]byte("hello")); id != k.ChunkID([]byte("hello")) || id == other.ChunkID([]byte("hello")) || len(id) != 64 {
		t.Fatalf("ChunkID not deterministic per vault: %s", id)
	}
	flipped := bytes.Clone(blob)
	flipped[len(flipped)-1] ^= 1
	for name, open := range map[string]func() ([]byte, error){
		"swapped key":  func() ([]byte, error) { return k.Open("chunks/ab/other", blob) },
		"wrong master": func() ([]byte, error) { return other.Open("chunks/ab/abcd", blob) },
		"flipped bit":  func() ([]byte, error) { return k.Open("chunks/ab/abcd", flipped) },
		"truncated":    func() ([]byte, error) { return k.Open("chunks/ab/abcd", blob[:10]) },
		"empty":        func() ([]byte, error) { return k.Open("chunks/ab/abcd", nil) },
	} {
		if _, err := open(); err == nil {
			t.Errorf("%s: Open succeeded", name)
		}
	}
}
