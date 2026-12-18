// Package vault holds the shared key material and encrypts every object written to storage.
package vault

import (
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

// File is the store key of the passphrase-wrapped master key.
const File = "vault.json"

var ErrBadPassphrase = errors.New("wrong passphrase")

type kdfParams struct {
	Salt      []byte `json:"salt"`
	Time      uint32 `json:"time"`
	MemoryKiB uint32 `json:"memory_kib"`
	Threads   uint8  `json:"threads"`
}

type vaultFile struct {
	Version    int       `json:"version"`
	Argon2id   kdfParams `json:"argon2id"`
	WrappedKey []byte    `json:"wrapped_key"`
}

var wrapAD = []byte("argief vault v1")

// Create makes a random master key and returns it with the vault.json that wraps it.
func Create(passphrase string) (master, data []byte, err error) {
	// RFC 9106's second recommended Argon2id setting.
	p := kdfParams{Salt: make([]byte, 16), Time: 3, MemoryKiB: 64 * 1024, Threads: 4}
	rand.Read(p.Salt)
	master = make([]byte, 32)
	rand.Read(master)
	aead, err := chacha20poly1305.NewX(p.key(passphrase))
	if err != nil {
		return nil, nil, err
	}
	data, err = json.MarshalIndent(vaultFile{1, p, seal(aead, master, wrapAD)}, "", "  ")
	return master, data, err
}

// Unlock returns the master key wrapped in vault.json data read from untrusted storage.
func Unlock(data []byte, passphrase string) ([]byte, error) {
	var v vaultFile
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("parse vault: %w", err)
	}
	p := v.Argon2id
	// Bounds stop hostile storage from making Argon2 panic or eat all memory.
	if v.Version != 1 || len(p.Salt) != 16 || p.Time < 1 || p.Time > 16 ||
		p.MemoryKiB < 8*1024 || p.MemoryKiB > 1024*1024 || p.Threads < 1 || p.Threads > 64 {
		return nil, errors.New("unsupported or corrupt vault")
	}
	aead, err := chacha20poly1305.NewX(p.key(passphrase))
	if err != nil {
		return nil, err
	}
	master, err := open(aead, v.WrappedKey, wrapAD)
	if err != nil {
		return nil, ErrBadPassphrase
	}
	return master, nil
}

func (p kdfParams) key(passphrase string) []byte {
	return argon2.IDKey([]byte(passphrase), p.Salt, p.Time, p.MemoryKiB, p.Threads, chacha20poly1305.KeySize)
}

// Keys encrypts and decrypts objects; holding the master key grants full access.
type Keys struct {
	obj   cipher.AEAD
	chunk []byte
	zw    *zstd.Encoder
	zr    *zstd.Decoder
}

// maxPlaintext caps decompressed objects so a bad peer can't exhaust memory; far above any snapshot.
var maxPlaintext uint64 = 1 << 30

func New(master []byte) (*Keys, error) {
	k, err := hkdf.Key(sha256.New, master, nil, "argief object encryption v1", chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(k)
	if err != nil {
		return nil, err
	}
	chunk, err := hkdf.Key(sha256.New, master, nil, "argief chunk id v1", 32)
	if err != nil {
		return nil, err
	}
	zw, err := zstd.NewWriter(nil)
	if err != nil {
		return nil, err
	}
	zr, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxPlaintext))
	if err != nil {
		return nil, err
	}
	return &Keys{aead, chunk, zw, zr}, nil
}

// ChunkID names content without letting storage confirm it holds a known file.
func (k *Keys) ChunkID(plaintext []byte) string {
	m := hmac.New(sha256.New, k.chunk)
	m.Write(plaintext)
	return hex.EncodeToString(m.Sum(nil))
}

// Object versions: the first byte of every stored object.
const (
	rawObject  = 1
	zstdObject = 2 // plaintext was zstd-compressed before sealing
)

// Seal compresses and encrypts plaintext for storage under key; the key is authenticated so objects can't be swapped.
// Data that doesn't shrink, like media, is stored raw.
func (k *Keys) Seal(key string, plaintext []byte) []byte {
	v, pt := byte(rawObject), plaintext
	if z := k.zw.EncodeAll(plaintext, nil); len(z) < len(plaintext) {
		v, pt = zstdObject, z
	}
	return append([]byte{v}, seal(k.obj, pt, objectAD(v, key))...)
}

// Open decrypts a blob read from storage under key.
func (k *Keys) Open(key string, blob []byte) ([]byte, error) {
	if len(blob) == 0 || blob[0] != rawObject && blob[0] != zstdObject {
		return nil, fmt.Errorf("object %q: unknown format", key)
	}
	pt, err := open(k.obj, blob[1:], objectAD(blob[0], key))
	if err != nil {
		return nil, fmt.Errorf("object %q: %w", key, err)
	}
	if blob[0] == zstdObject {
		if pt, err = k.zr.DecodeAll(pt, nil); err != nil {
			return nil, fmt.Errorf("object %q: decompress: %w", key, err)
		}
	}
	return pt, nil
}

// objectAD authenticates the version byte too, so storage can't make us decompress raw data or vice versa.
func objectAD(version byte, key string) []byte { return append([]byte{version}, key...) }

func seal(aead cipher.AEAD, plaintext, ad []byte) []byte {
	nonce := make([]byte, aead.NonceSize(), aead.NonceSize()+len(plaintext)+aead.Overhead())
	rand.Read(nonce)
	return aead.Seal(nonce, nonce, plaintext, ad)
}

func open(aead cipher.AEAD, blob, ad []byte) ([]byte, error) {
	if len(blob) < aead.NonceSize() {
		return nil, errors.New("ciphertext too short")
	}
	n := aead.NonceSize()
	return aead.Open(nil, blob[:n], blob[n:], ad)
}
