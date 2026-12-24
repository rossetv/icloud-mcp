// Package heic turns HEIC and HEIF photos into JPEGs through ImageIO.
package heic

import (
	"context"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
)

// maxPixels refuses a picture whose header asks for more memory than any
// phone's camera needs; 48 megapixel photos are well inside it.
const maxPixels = 100_000_000

// maxTries bounds the encodes spent getting under a byte limit.
const maxTries = 8

var (
	errRead   = errors.New("the HEIC photo cannot be read")
	errPixels = errors.New("the HEIC photo has too many pixels to convert")
	errWrite  = errors.New("the HEIC photo could not be turned into a JPEG")
	errBytes  = errors.New("the HEIC photo cannot be made small enough to send")
)

// slot holds a token during a conversion: one decoded photo at a time.
var slot = make(chan struct{}, 1)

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

// ToJPEG turns a HEIC photo into an upright sRGB JPEG that carries none of the
// photo's metadata. maxSide bounds the longer side in pixels and maxBytes the
// size of the JPEG; 0 means no bound. Its errors can be shown to the person,
// except the context's own.
func ToJPEG(ctx context.Context, data []byte, maxSide, maxBytes int) ([]byte, error) {
	if !Is(data) || !whole(data) {
		return nil, errRead
	}
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	img, err := decode(data, maxSide)
	if err != nil {
		return nil, err
	}
	defer func() { img.release() }()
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
		side := max(1, img.side()*3/4)
		img.release()
		if img, err = decode(data, side); err != nil {
			return nil, err
		}
	}
}
