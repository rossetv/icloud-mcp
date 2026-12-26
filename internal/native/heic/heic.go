// Package heic turns HEIC and HEIF photos into JPEGs through ImageIO, in this
// process or in the photo helper inside the app bundle. The helper also makes a
// JPEG smaller.
package heic

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// maxTries bounds the encodes spent getting under a byte limit.
const maxTries = 8

var (
	errRead   = errors.New("the photo cannot be read")
	errPixels = errors.New("the photo has too many pixels to convert")
	errWrite  = errors.New("the photo could not be turned into a JPEG")
	errBytes  = errors.New("the photo cannot be made small enough to send")

	errNoHelper = errors.New("the photo was not converted: the photo helper could not be started")
	errStopped  = errors.New("the photo was not converted: the photo helper stopped while reading it")
	errSlow     = errors.New("the photo was not converted: the photo helper took too long")
)

// slot holds a token during a conversion: one decoded photo at a time.
var slot = make(chan struct{}, 1)

var useHelper atomic.Bool

// UseHelper says where photos are converted from now on: in the photo helper,
// or, as at the start, in this process. A photo the helper cannot convert is an
// error; it is never converted here instead.
func UseHelper(on bool) { useHelper.Store(on) }

// HelperOn reports whether photos are converted in the photo helper.
func HelperOn() bool { return useHelper.Load() }

// sample is a small photo for CheckHelper.
//
//go:embed testdata/corners.heic
var sample []byte

// CheckHelper converts a small photo in the helper and says why if that fails.
func CheckHelper(ctx context.Context) error {
	_, err := run(ctx, sample, 0, 0, true)
	return err
}

// maxAnswer bounds a JPEG from the helper. The longer side asked for is 4096 unless the settings
// say otherwise, and at that side the bare pixels take no more than this even at 4 bytes each.
const maxAnswer = 64 << 20

// answered copies what the helper answered with, once it can pass for a JPEG.
func answered(data []byte) ([]byte, error) {
	if len(data) > maxAnswer || !bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}) {
		return nil, errWrite
	}
	return bytes.Clone(data), nil
}

// converter is one photo being turned into JPEGs: a picture here, or a remote
// one in the helper.
type converter interface {
	encode(quality float64) ([]byte, error)
	side() int // the longer side, known once encoded
	shrink(maxSide int) error
	release()
}

// Is reports whether data is a HEIC or HEIF picture, going by its content.
func Is(data []byte) bool {
	if len(data) < 12 || string(data[4:8]) != "ftyp" {
		return false
	}
	switch string(data[8:12]) {
	case "heic", "heix", "heim", "heis", "hevc", "hevx", "hevm", "hevs":
		return true
	case "mif1", "msf1":
		// AVIF files may lead with these too; their compatible brands tell.
		end := min(int(binary.BigEndian.Uint32(data)), len(data))
		for i := 16; i+4 <= end; i += 4 {
			if b := string(data[i : i+4]); b == "avif" || b == "avis" {
				return false
			}
		}
		return true
	}
	return false
}

// JPEGName is the file name for the JPEG made from the photo called name.
func JPEGName(name string) string {
	switch ext := filepath.Ext(name); strings.ToLower(ext) {
	case ".heic", ".heif", ".hif", ".jpg", ".jpeg":
		name = strings.TrimSuffix(name, ext)
	}
	return name + ".jpg"
}

// ToJPEG turns a HEIC photo, or with the helper on a JPEG, into an upright sRGB
// JPEG that carries none of the photo's metadata. maxSide bounds the longer side
// in pixels and maxBytes the size of the JPEG; 0 means no bound. Its errors can
// be shown to the person, except the context's own.
func ToJPEG(ctx context.Context, data []byte, maxSide, maxBytes int) ([]byte, error) {
	helper := useHelper.Load()
	// A stranger's JPEG is opened by the helper only.
	takes := Is(data) && whole(data) || helper && wholeJPEG(data)
	if !takes {
		return nil, errRead
	}
	return run(ctx, data, maxSide, maxBytes, helper)
}

// run converts a whole photo, one at a time.
func run(ctx context.Context, data []byte, maxSide, maxBytes int, helper bool) ([]byte, error) {
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var img converter
	if helper {
		img = newRemote(ctx, data, maxSide)
	} else {
		local, err := decode(data, maxSide)
		if err != nil {
			return nil, err
		}
		img = local
	}
	defer img.release()
	quality := 0.85
	for try := 1; ; try++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out, err := img.encode(quality)
		if err != nil {
			return nil, err
		}
		if maxBytes <= 0 || len(out) <= maxBytes {
			return out, nil
		}
		if try == maxTries {
			return nil, errBytes
		}
		// Lower quality first, then size.
		if quality > 0.6 {
			quality -= 0.15
			continue
		}
		if err := img.shrink(max(1, img.side()*3/4)); err != nil {
			return nil, err
		}
	}
}
