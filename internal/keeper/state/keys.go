package state

import (
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/rossetv/icloud-mcp/internal/atomicfile"
)

const (
	keyFile = "keys"
	// The file is the secret the two sealing keys come from, then the X25519 key.
	secretLen, handoverLen = 32, 32
)

// Keys are what the keeper seals with and what a login is sealed to.
type Keys struct {
	State, History [32]byte
	Handover       *ecdh.PrivateKey
}

const redacted = "[redacted]"

func (Keys) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte(redacted)) }
func (Keys) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (Keys) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// OpenKeys reads the keys in dir, making them when there is no key file. A file
// that is there is never replaced: what it sealed would be lost with it.
func OpenKeys(dir string) (Keys, error) {
	if err := checkDir(dir); err != nil {
		return Keys{}, err
	}
	release, err := writeLock(dir)
	if err != nil {
		return Keys{}, fmt.Errorf("the Find My keys: %w", err)
	}
	defer release()
	path := filepath.Join(dir, keyFile)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		if err := makeKeys(path); err != nil {
			return Keys{}, fmt.Errorf("making the Find My keys: %w", err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Keys{}, fmt.Errorf("the Find My keys: %w", err)
	}
	if len(raw) != secretLen+handoverLen {
		return Keys{}, errors.New("the Find My key file is damaged")
	}
	var keys Keys
	for info, key := range map[string]*[32]byte{"icloud-mcp find-my state": &keys.State, "icloud-mcp find-my history": &keys.History} {
		derived, err := hkdf.Key(sha256.New, raw[:secretLen], nil, info, len(key))
		if err != nil {
			return Keys{}, fmt.Errorf("the Find My keys: %w", err)
		}
		copy(key[:], derived)
	}
	if keys.Handover, err = ecdh.X25519().NewPrivateKey(raw[secretLen:]); err != nil {
		return Keys{}, errors.New("the Find My key file is damaged")
	}
	return keys, nil
}

func makeKeys(path string) error {
	secret := make([]byte, secretLen)
	_, _ = rand.Read(secret)
	handover, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(secret, handover.Bytes()...))
}
