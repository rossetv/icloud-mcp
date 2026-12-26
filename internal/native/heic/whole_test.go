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
	"strings"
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
		"as written":               data,
		"mdat to the end":          open,
		"a few zeros after":        append(slices.Clip(data), 0, 0, 0),
		"another box after":        append(slices.Clip(data), "\x00\x00\x00\x0cfreeabcd"...),
		"junk that is not a box":   append(slices.Clip(data), "junk"...),
		"a trailer":                append(slices.Clip(data), "MotionPhoto_Data and more of it"...),
		"a box longer than it has": append(slices.Clip(data), "\x00\x00\x10\x00freeabcd"...),
		"a huge 64-bit size":       append(slices.Clip(data), "\x00\x00\x00\x01free\xff\xff\xff\xff\xff\xff\xff\xff"...),
	} {
		if _, err := ToJPEG(context.Background(), whole, 64, 0); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	for name, cut := range map[string][]byte{
		"after 3000 bytes":        data[:3000],
		"to a third":              data[:len(data)/3],
		"to a half":               data[:len(data)/2],
		"by a tenth":              data[:len(data)*9/10],
		"by 2000 bytes":           data[:len(data)-2000],
		"by one byte":             data[:len(data)-1],
		"before the picture":      data[:mdat],
		"mdat to the end, halved": open[:len(open)/2],
		"mdat to the end, by one": open[:len(open)-1],
	} {
		if out, err := ToJPEG(context.Background(), cut, 64, 0); !errors.Is(err, errRead) || out != nil {
			t.Errorf("%s: %d bytes, %v; want %v", name, len(out), err, errRead)
		}
	}
}

// Segments of a made-up JPEG: a table, a scan's header and the scan's data,
// with a stuffed byte, a restart marker and a fill byte in it.
const (
	soi   = "\xff\xd8"
	app   = "\xff\xe1\x00\x08\xff\xd8ab\xff\xd9" // holds a thumbnail with an end of its own
	table = "\xff\xdb\x00\x04ab"
	sos   = "\xff\xda\x00\x04ab"
	scan  = "12\xff\x0034\xff\xd056\xff"
	eoi   = "\xff\xd9"
)

var jpegs = map[string]struct {
	file string
	want bool
}{
	"one scan":                  {soi + app + table + sos + scan + eoi, true},
	"several scans":             {soi + table + sos + scan + table + sos + scan + eoi, true},
	"data after the end":        {soi + sos + scan + eoi + "a phone's own" + soi, true},
	"padding between segments":  {soi + table + "\x00\x00\xff\xff" + sos + scan + eoi, true},
	"only the thumbnail ends":   {soi + app + sos + scan, false},
	"cut in the scan":           {soi + sos + "12\xff\x0034", false},
	"cut between two scans":     {soi + sos + scan + table, false},
	"cut, then a whole one":     {soi + table + sos + "12" + soi + table + sos + scan + eoi, false},
	"cut in a later segment":    {soi + sos + scan + "\xff\xdb\x00\x40ab" + eoi, false},
	"cut in a length":           {soi + sos + scan + "\xff\xdb\x00", false},
	"a length that cannot be":   {soi + "\xff\xdb\x00\x01" + sos + scan + eoi, false},
	"ends before any scan":      {soi + table + eoi, false},
	"only the start":            {soi + "\xff", false},
	"no start":                  {sos + scan + eoi, false},
	"nothing":                   {"", false},
	"the end inside the header": {soi + "\xff\xda\x00\x04\xff\xd9", false},
}

func TestOnlyAJPEGThatReachesItsEndIsWhole(t *testing.T) {
	for name, c := range jpegs {
		if got := wholeJPEG([]byte(c.file)); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func FuzzWholeJPEG(f *testing.F) {
	for _, c := range jpegs {
		f.Add([]byte(c.file))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if wholeJPEG(data) && !bytes.Contains(data, []byte(eoi)) {
			t.Errorf("whole without an end: %x", data)
		}
	})
}

func box(kind string, body ...string) string {
	b := strings.Join(body, "")
	return string(binary.BigEndian.AppendUint32(nil, uint32(8+len(b)))) + kind + b
}

func TestWithoutItemLocationsEveryBoxHasToBeWhole(t *testing.T) {
	// One item of one extent: version 0, 4-byte offset and length.
	iloc := func(length byte) string {
		return box("meta", "\x00\x00\x00\x00", box("iloc", "\x00\x00\x00\x00\x44\x00\x00\x01\x00\x01\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00", string(length)))
	}
	cut := "\x00\x00\x10\x00mdatabcd"
	for name, c := range map[string]struct {
		file string
		want bool
	}{
		"whole, no meta":            {box("moov", "abcd"), true},
		"cut, no meta":              {cut, false},
		"cut, meta without iloc":    {box("meta", "\x00\x00\x00\x00") + cut, false},
		"cut, iloc of no version":   {box("meta", "\x00\x00\x00\x00", box("iloc", "\x09\x00\x00\x00")) + cut, false},
		"cut, iloc that stops":      {box("meta", "\x00\x00\x00\x00", box("iloc", "\x00\x00\x00\x00\x44\x00\x00\x01")) + cut, false},
		"cut, extent of any length": {iloc(0) + cut, false},
		"cut after what is located": {iloc(8) + cut, true},
	} {
		if got := whole([]byte(c.file)); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
