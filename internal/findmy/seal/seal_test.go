package seal

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"slices"
	"testing"
	"time"
)

var sealedAt = time.Date(2026, 1, 1, 12, 0, 0, 123, time.UTC)

const canary = `{"token":"canary-value"}`

func newKey(t *testing.T) *ecdh.PrivateKey {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestSealedLoginOpensWithItsTimeAndHidesTheLogin(t *testing.T) {
	key := newKey(t)
	public := PublicKey(key)
	if len(public) != 43 {
		t.Fatalf("public key of %d characters", len(public))
	}
	sealed, err := To(public, []byte(canary), sealedAt)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("canary")) {
		t.Fatal("the login is readable in the sealed bytes")
	}
	login, at, err := Open(key, sealed)
	if err != nil || string(login) != canary || !at.Equal(sealedAt) {
		t.Fatalf("got %q at %v, %v", login, at, err)
	}
}

func TestSealedLoginThatIsNotTheSameIsRefused(t *testing.T) {
	key := newKey(t)
	sealed, err := To(PublicKey(key), []byte(canary), sealedAt)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(name string, private *ecdh.PrivateKey, b []byte) {
		t.Helper()
		if login, at, err := Open(private, b); err == nil || login != nil || !at.IsZero() {
			t.Errorf("%s: opened", name)
		}
	}
	refused("another key", newKey(t), sealed)
	for i := range sealed {
		changed := slices.Clone(sealed)
		changed[i] ^= 1
		refused("a changed byte", key, changed)
	}
	refused("another version", key, slices.Concat([]byte{version + 1}, sealed[1:]))
	for _, n := range []int{0, 1, 20, 33, len(sealed) - 1} {
		refused("a cut end", key, sealed[:n])
	}
}

func TestPublicKeyThatIsNoneIsRefused(t *testing.T) {
	good := PublicKey(newKey(t))
	raw, _ := base64.RawURLEncoding.DecodeString(good)
	for name, key := range map[string]string{
		"empty":    "",
		"short":    base64.RawURLEncoding.EncodeToString(raw[:31]),
		"long":     base64.RawURLEncoding.EncodeToString(append(slices.Clone(raw), 1)),
		"no point": base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
		"padded":   base64.URLEncoding.EncodeToString(raw),
		"spaced":   good + " ",
	} {
		if _, err := To(key, []byte(canary), sealedAt); err == nil {
			t.Errorf("%s key accepted", name)
		}
	}
}
