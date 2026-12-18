package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"argief/vault"
)

const pass = "correct horse battery"

func setup(t *testing.T) (storeDir, cfgDir string) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfgDir, err := configDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(t.TempDir(), "store"), cfgDir
}

func TestInitJoin(t *testing.T) {
	storeDir, cfgDir := setup(t)
	ctx := context.Background()
	if err := cmdInit(ctx, "short", pass[:minPassphrase-1]); err == nil {
		t.Fatal("init accepted a short passphrase")
	}
	if err := cmdInit(ctx, storeDir, pass); err != nil {
		t.Fatal(err)
	}
	vaultJSON, _ := os.ReadFile(filepath.Join(storeDir, vault.File))
	if err := cmdInit(ctx, storeDir, pass+"x"); err == nil {
		t.Fatal("second init succeeded")
	}
	if again, _ := os.ReadFile(filepath.Join(storeDir, vault.File)); !bytes.Equal(again, vaultJSON) {
		t.Fatal("second init changed vault.json")
	}

	syncDir := filepath.Join(t.TempDir(), "Team")
	if err := cmdJoin(ctx, storeDir, syncDir, "wrong passphrase"); !errors.Is(err, vault.ErrBadPassphrase) {
		t.Fatalf("join with wrong passphrase: %v", err)
	}
	if _, err := os.Stat(cfgDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed join wrote config")
	}
	if err := cmdJoin(ctx, storeDir, syncDir, pass); err != nil {
		t.Fatal(err)
	}

	key, _ := os.ReadFile(filepath.Join(cfgDir, "key"))
	if master, _ := vault.Unlock(vaultJSON, pass); !bytes.Equal(key, master) {
		t.Fatal("cached key isn't the master key")
	}
	if fi, _ := os.Stat(filepath.Join(cfgDir, "key")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", fi.Mode())
	}
	var cfg config
	b, _ := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Store != storeDir || cfg.Dir != syncDir || cfg.DeviceID == "" {
		t.Fatalf("config %+v", cfg)
	}
	if fi, err := os.Stat(syncDir); err != nil || !fi.IsDir() {
		t.Fatal("sync dir not created")
	}
	if err := cmdJoin(ctx, storeDir, syncDir, pass); err == nil {
		t.Fatal("second join succeeded")
	}

	os.WriteFile(filepath.Join(syncDir, "a.txt"), []byte("a"), 0o644)
	if err := cmdSync(ctx); err != nil {
		t.Fatal(err)
	}
	if logs, _ := filepath.Glob(filepath.Join(storeDir, "logs", cfg.DeviceID, "*")); len(logs) != 1 {
		t.Fatalf("sync wrote %d log segments, want 1", len(logs))
	}
	var out bytes.Buffer
	if err := cmdStatus(&out); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "files:     1 ") || strings.Contains(s, "never") {
		t.Fatalf("status:\n%s", s)
	}
}

func TestSyncBeforeJoin(t *testing.T) {
	setup(t)
	if err := cmdSync(context.Background()); err == nil {
		t.Fatal("sync without join succeeded")
	}
}

func TestRunInterval(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want time.Duration // 0 means an error
	}{
		{nil, time.Minute},
		{[]string{"-every", "30s"}, 30 * time.Second},
		{[]string{"-every=10s"}, 10 * time.Second},
		{[]string{"-every", "9s"}, 0},
		{[]string{"-every", "-1m"}, 0},
		{[]string{"-every", "5x"}, 0},
		{[]string{"-every"}, 0},
		{[]string{"extra"}, 0},
	} {
		got, err := runInterval(tc.args)
		if (err != nil) != (tc.want == 0) || got != tc.want {
			t.Errorf("runInterval(%q) = %v, %v; want %v", tc.args, got, err, tc.want)
		}
	}
}
