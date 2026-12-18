// Command argief syncs a folder through end-to-end encrypted storage.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"argief/engine"
	"argief/store"
	"argief/vault"
)

const usage = `usage:
  argief init <store>          create a vault in <store>
  argief join <store> <dir>    sync <dir> on this device with the vault in <store>
  argief sync                  run one sync round
  argief run [-every 1m]       sync every minute, or -every (10s or more), until stopped (for a service)
  argief status                show the last sync, file count and conflict copies
  argief gc                    delete chunks unused for 7 days (run does this daily)

<store> is a directory path, a file:// URL, or s3://host/bucket[/prefix]
(s3+http:// for a server without TLS). S3 credentials come from
AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY, ~/.aws/credentials, or
MINIO_ROOT_USER/MINIO_ROOT_PASSWORD, never the URL.

The passphrase is read from the terminal, or from the first line of stdin
when it is not one.`

// minPassphrase guards vault.json, which anyone with storage access can brute-force offline.
const minPassphrase = 12

type config struct {
	Store    string `json:"store"`
	Dir      string `json:"dir"`
	DeviceID string `json:"device_id"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.SetFlags(0)
	log.SetPrefix("argief: ")
	var err error
	switch {
	case len(os.Args) >= 2 && os.Args[1] == "run":
		var every time.Duration
		if every, err = runInterval(os.Args[2:]); err == nil {
			err = cmdRun(ctx, every)
		}
	case len(os.Args) == 2 && os.Args[1] == "gc":
		err = cmdGC(ctx)
	case len(os.Args) == 2 && os.Args[1] == "status":
		err = cmdStatus(os.Stdout)
	case len(os.Args) == 3 && os.Args[1] == "init":
		var pass string
		if pass, err = readPassphrase(true); err == nil {
			err = cmdInit(ctx, os.Args[2], pass)
		}
	case len(os.Args) == 2 && os.Args[1] == "sync":
		err = cmdSync(ctx)
	case len(os.Args) == 4 && os.Args[1] == "join":
		var pass string
		if pass, err = readPassphrase(false); err == nil {
			err = cmdJoin(ctx, os.Args[2], os.Args[3], pass)
		}
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func cmdInit(ctx context.Context, url, pass string) error {
	if len(pass) < minPassphrase {
		return fmt.Errorf("passphrase must be at least %d characters", minPassphrase)
	}
	s, err := store.Open(url)
	if err != nil {
		return err
	}
	// Overwriting vault.json would make everything already in the store unreadable.
	rc, err := s.Get(ctx, vault.File)
	if err == nil {
		rc.Close()
		return fmt.Errorf("%s already holds a vault", url)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, data, err := vault.Create(pass)
	if err != nil {
		return err
	}
	return s.Put(ctx, vault.File, bytes.NewReader(data))
}

func cmdJoin(ctx context.Context, url, dir, pass string) error {
	cfgDir, err := configDir()
	if err != nil {
		return err
	}
	cfgPath := filepath.Join(cfgDir, "config.json")
	if _, err := os.Stat(cfgPath); err == nil {
		return fmt.Errorf("this device already joined a vault; remove %s to join again", cfgPath)
	}
	if !strings.Contains(url, "://") {
		// The daemon won't run from the directory join ran in.
		if url, err = filepath.Abs(url); err != nil {
			return err
		}
	}
	s, err := store.Open(url)
	if err != nil {
		return err
	}
	rc, err := s.Get(ctx, vault.File)
	if err != nil {
		return fmt.Errorf("read vault: %w", err)
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return err
	}
	master, err := vault.Unlock(data, pass)
	if err != nil {
		return err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return err
	}
	// shortcut: master key sits in a 0600 file, upgrade to the OS keychain when Windows lands.
	if err := os.WriteFile(filepath.Join(cfgDir, "key"), master, 0o600); err != nil {
		return err
	}
	cfg, err := json.MarshalIndent(config{url, dir, rand.Text()}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(cfgPath, cfg, 0o600)
}

// minSyncEvery caps storage requests: each round lists every device's log.
const minSyncEvery = 10 * time.Second

// runInterval parses run's -every flag: how often it syncs, so also how long others' changes take to arrive.
func runInterval(args []string) (time.Duration, error) {
	f := flag.NewFlagSet("run", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	every := f.Duration("every", time.Minute, "")
	if err := f.Parse(args); err != nil {
		return 0, err
	}
	if f.NArg() > 0 {
		return 0, fmt.Errorf("run: unexpected argument %q", f.Arg(0))
	}
	if *every < minSyncEvery {
		return 0, fmt.Errorf("run: -every must be at least %v", minSyncEvery)
	}
	return *every, nil
}

// gcEvery is how often run also deletes unused chunks; the first time is at start.
const gcEvery = 24 * time.Hour

func cmdGC(ctx context.Context) error {
	e, err := openEngine()
	if err != nil {
		return err
	}
	n, err := e.GC(ctx)
	if err == nil {
		fmt.Printf("deleted %d unused chunks\n", n)
	}
	return err
}

func cmdSync(ctx context.Context) error {
	e, err := openEngine()
	if err != nil {
		return err
	}
	return e.Sync(ctx)
}

func cmdRun(ctx context.Context, syncEvery time.Duration) error {
	e, err := openEngine()
	if err != nil {
		return err
	}
	log.SetFlags(log.LstdFlags)
	log.Printf("syncing %s every %v", e.Dir, syncEvery)
	var lastGC time.Time
	for {
		// A failed round leaves nothing half-done that the next round can't redo.
		var err error
		if time.Since(lastGC) >= gcEvery {
			var n int
			if n, err = e.GC(ctx); err == nil {
				lastGC = time.Now()
				log.Printf("deleted %d unused chunks", n)
			}
		} else {
			err = e.Sync(ctx)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("sync failed, retrying in %v: %v", syncEvery, err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(syncEvery):
		}
	}
}

func cmdStatus(w io.Writer) error {
	cfg, cfgDir, err := loadConfig()
	if err != nil {
		return err
	}
	s, err := engine.ReadStatus(filepath.Join(cfgDir, "index.json"))
	if err != nil {
		return err
	}
	last := "never"
	if !s.LastSync.IsZero() {
		last = fmt.Sprintf("%s (%v ago)", s.LastSync.Local().Format(time.DateTime), time.Since(s.LastSync).Round(time.Second))
	}
	fmt.Fprintf(w, "folder:    %s\nstore:     %s\ndevice:    %s\nlast sync: %s\nfiles:     %d (%.1f MB)\ndevices:   %d\n",
		cfg.Dir, cfg.Store, cfg.DeviceID, last, s.Files, float64(s.Bytes)/1e6, s.Devices)
	if len(s.Conflicts) > 0 {
		fmt.Fprintln(w, "conflict copies to review:")
		for _, c := range s.Conflicts {
			fmt.Fprintln(w, "  "+c)
		}
	}
	return nil
}

func loadConfig() (cfg config, cfgDir string, err error) {
	if cfgDir, err = configDir(); err != nil {
		return cfg, "", err
	}
	b, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, "", errors.New("this device hasn't joined a vault; run argief join first")
	}
	if err != nil {
		return cfg, "", err
	}
	return cfg, cfgDir, json.Unmarshal(b, &cfg)
}

func openEngine() (*engine.Engine, error) {
	cfg, cfgDir, err := loadConfig()
	if err != nil {
		return nil, err
	}
	master, err := os.ReadFile(filepath.Join(cfgDir, "key"))
	if err != nil {
		return nil, err
	}
	keys, err := vault.New(master)
	if err != nil {
		return nil, err
	}
	s, err := store.Open(cfg.Store)
	if err != nil {
		return nil, err
	}
	fold, err := engine.FoldsCase(cfg.Dir)
	if err != nil {
		return nil, err
	}
	return &engine.Engine{Store: s, Keys: keys, Dir: cfg.Dir, Device: cfg.DeviceID,
		State: filepath.Join(cfgDir, "index.json"), FoldCase: fold, Warn: log.Printf}, nil
}

func configDir() (string, error) {
	d, err := os.UserConfigDir()
	return filepath.Join(d, "argief"), err
}

func readPassphrase(confirm bool) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if line == "" && err != nil {
			return "", fmt.Errorf("read passphrase: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	ask := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		p, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(p), err
	}
	p, err := ask("Passphrase: ")
	if err != nil || !confirm {
		return p, err
	}
	// A typo here locks everyone out of the vault for good.
	again, err := ask("Repeat passphrase: ")
	if err == nil && again != p {
		err = errors.New("passphrases don't match")
	}
	return p, err
}
