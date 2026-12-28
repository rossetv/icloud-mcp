package history

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"time"
)

// blobVersion starts every sealed blob, and its additional data repeats it.
const blobVersion = 1

const checkSentence = "icloud-mcp find my history"

// A ref is the hex of the first refBytes of a device's tag.
const refBytes = 6

const pointBytes = 18

type box struct {
	aead cipher.AEAD
	key  [32]byte
}

func newBox(key [32]byte) (box, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return box{}, errors.New("the history key cannot be used")
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return box{}, errors.New("the history key cannot be used")
	}
	return box{aead: aead, key: key}, nil
}

// bound is what ties a blob to the row it belongs in.
func bound(kind string, device, day int64) []byte {
	return fmt.Appendf(nil, "%d %s %d %d", blobVersion, kind, device, day)
}

func (b box) seal(plain []byte, kind string, device, day int64) []byte {
	return b.aead.Seal([]byte{blobVersion}, nil, plain, bound(kind, device, day))
}

func (b box) open(blob []byte, kind string, device, day int64) ([]byte, error) {
	switch {
	case len(blob) == 0:
		return nil, ErrDamaged
	case blob[0] > blobVersion:
		return nil, ErrNewer
	case blob[0] != blobVersion:
		return nil, ErrDamaged
	}
	plain, err := b.aead.Open(nil, nil, blob[1:], bound(kind, device, day))
	if err != nil {
		return nil, ErrDamaged
	}
	return plain, nil
}

func (b box) tag(appleID string) []byte {
	m := hmac.New(sha256.New, b.key[:])
	m.Write([]byte(appleID))
	return m.Sum(nil)
}

func refOf(tag []byte) string { return hex.EncodeToString(tag[:min(len(tag), refBytes)]) }

// Ref is the id a device is known by outside: ours, never Apple's.
func Ref(key [32]byte, appleID string) string { return refOf(box{key: key}.tag(appleID)) }

// dayOf is the UTC day number.
func dayOf(t time.Time) int64 {
	const day = 24 * 60 * 60
	s := t.Unix()
	d := s / day
	if s%day < 0 {
		d--
	}
	return d
}

// usable refuses a location that could not be stored as it is.
func usable(p Point) bool {
	return math.Abs(p.Latitude) <= 90 && math.Abs(p.Longitude) <= 180 && p.Accuracy >= 0
}

// encodePoint is time in ms, latitude and longitude in 1e-7 degrees, accuracy in metres.
func encodePoint(p Point) []byte {
	b := make([]byte, 0, pointBytes)
	b = binary.BigEndian.AppendUint64(b, uint64(p.At.UnixMilli()))
	b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(p.Latitude*1e7))))
	b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(p.Longitude*1e7))))
	return binary.BigEndian.AppendUint16(b, uint16(math.Round(min(p.Accuracy, math.MaxUint16))))
}

func decodePoint(b []byte) (Point, error) {
	if len(b) != pointBytes {
		return Point{}, ErrDamaged
	}
	return Point{
		At:        time.UnixMilli(int64(binary.BigEndian.Uint64(b))).UTC(),
		Latitude:  float64(int32(binary.BigEndian.Uint32(b[8:]))) / 1e7,
		Longitude: float64(int32(binary.BigEndian.Uint32(b[12:]))) / 1e7,
		Accuracy:  float64(binary.BigEndian.Uint16(b[16:])),
	}, nil
}
