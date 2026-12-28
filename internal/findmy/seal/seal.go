// Package seal closes a login on the laptop to the keeper's public key, so that
// whatever carries it there can neither read nor change it.
package seal

import (
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"slices"
	"time"
)

// A sealed login is the version byte, the encapsulated key and the ciphertext,
// which holds the time of sealing and then the login.
const version = 1

var (
	errKey  = errors.New("that is not a Find My public key")
	errOpen = errors.New("the sealed login cannot be read with this key")

	encoding = base64.RawURLEncoding.Strict()
)

// PublicKey is the form of the key that is copied to the laptop.
func PublicKey(private *ecdh.PrivateKey) string {
	return encoding.EncodeToString(private.PublicKey().Bytes())
}

// info ties a sealed login to this use, this version and the one key.
func info(public []byte) []byte {
	return append([]byte("icloud-mcp find-my handover"+string(rune(version))), public...)
}

// To seals a login to the public key, with now as the time of sealing.
func To(publicKey string, login []byte, now time.Time) ([]byte, error) {
	raw, err := encoding.DecodeString(publicKey)
	if err != nil {
		return nil, errKey
	}
	public, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, errKey
	}
	recipient, err := hpke.NewDHKEMPublicKey(public)
	if err != nil {
		return nil, errKey
	}
	plain := binary.BigEndian.AppendUint64(nil, uint64(now.UnixNano()))
	sealed, err := hpke.Seal(recipient, hpke.HKDFSHA256(), hpke.AES256GCM(), info(raw), append(plain, login...))
	if err != nil {
		return nil, errKey // a point of low order is refused only here
	}
	return slices.Concat([]byte{version}, sealed), nil
}

// Open gives the login and the time it was sealed at.
func Open(private *ecdh.PrivateKey, sealed []byte) (login []byte, at time.Time, err error) {
	if len(sealed) == 0 || sealed[0] != version {
		return nil, time.Time{}, errOpen
	}
	key, err := hpke.NewDHKEMPrivateKey(private)
	if err != nil {
		return nil, time.Time{}, errOpen
	}
	plain, err := hpke.Open(key, hpke.HKDFSHA256(), hpke.AES256GCM(), info(private.PublicKey().Bytes()), sealed[1:])
	if err != nil || len(plain) < 8 {
		return nil, time.Time{}, errOpen
	}
	return plain[8:], time.Unix(0, int64(binary.BigEndian.Uint64(plain))).UTC(), nil
}
