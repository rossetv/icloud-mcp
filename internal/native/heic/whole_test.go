package heic

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/png"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// photo is a HEIC large and noisy enough that cutting it leaves the header
// whole and ImageIO willing to draw what is left.
func photo(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 1024, 768))
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range img.Pix {
		img.Pix[i] = byte(i/4096 + rng.IntN(24))
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.png"), filepath.Join(dir, "out.heic")
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if msg, err := exec.Command("sips", "-s", "format", "heic", in, "--out", out).CombinedOutput(); err != nil {
		t.Fatalf("sips: %v: %s", err, msg)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestOnlyAWholePhotoIsConverted(t *testing.T) {
	data := photo(t)
	mdat := bytes.Index(data, []byte("mdat")) - 4
	if mdat < 0 || len(data) < 100_000 {
		t.Fatalf("unexpected fixture: %d bytes, mdat at %d", len(data), mdat)
	}
	// An mdat of size 0 runs to the end of the file, so only the item
	// locations can tell that some of it is missing.
	open := bytes.Clone(data)
	binary.BigEndian.PutUint32(open[mdat:], 0)

	for name, whole := range map[string][]byte{
		"as written":        data,
		"mdat to the end":   open,
		"a few zeros after": append(slices.Clip(data), 0, 0, 0),
		"a block of zeros":  append(slices.Clip(data), make([]byte, 512)...),
		"another box after": append(slices.Clip(data), "\x00\x00\x00\x0cfreeabcd"...),
	} {
		if _, err := ToJPEG(context.Background(), whole, 64, 0); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	for name, cut := range map[string][]byte{
		"after 3000 bytes":         data[:3000],
		"to a third":               data[:len(data)/3],
		"to a half":                data[:len(data)/2],
		"by a tenth":               data[:len(data)*9/10],
		"by 2000 bytes":            data[:len(data)-2000],
		"by one byte":              data[:len(data)-1],
		"before the picture":       data[:mdat],
		"mdat to the end, halved":  open[:len(open)/2],
		"mdat to the end, by one":  open[:len(open)-1],
		"junk that is not a box":   append(slices.Clip(data), "junk"...),
		"a box longer than it has": append(slices.Clip(data), "\x00\x00\x10\x00freeabcd"...),
		"a huge 64-bit size":       append(slices.Clip(data), "\x00\x00\x00\x01free\xff\xff\xff\xff\xff\xff\xff\xff"...),
		"a size under its header":  append(slices.Clip(data), "\x00\x00\x00\x04free"...),
	} {
		if out, err := ToJPEG(context.Background(), cut, 64, 0); !errors.Is(err, errRead) || out != nil {
			t.Errorf("%s: %d bytes, %v; want %v", name, len(out), err, errRead)
		}
	}
}
