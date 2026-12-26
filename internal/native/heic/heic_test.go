package heic

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	colour "image/color" //nolint:misspell // the standard library path is spelled color
	"image/jpeg"
	"os"
	"slices"
	"testing"
)

// The fixture is 64x48 in Display P3 with orientation 6, a made-up camera and a
// made-up GPS position. Upright, its corners are sRGB red, green, blue and white.
func fixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/corners.heic")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func convert(t *testing.T, maxSide, maxBytes int) ([]byte, image.Image) {
	t.Helper()
	out, err := ToJPEG(context.Background(), fixture(t), maxSide, maxBytes)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	return out, img
}

func TestPhotoComesOutUprightInSRGB(t *testing.T) {
	_, img := convert(t, 0, 0)
	if img.Bounds().Dx() != 48 || img.Bounds().Dy() != 64 {
		t.Fatalf("size %v, want 48x64", img.Bounds())
	}
	for _, c := range []struct {
		x, y    int
		r, g, b int
	}{{6, 6, 255, 0, 0}, {41, 6, 0, 255, 0}, {6, 57, 0, 0, 255}, {41, 57, 255, 255, 255}} {
		r, g, b, _ := img.At(c.x, c.y).RGBA()
		got := [3]int{int(r >> 8), int(g >> 8), int(b >> 8)}
		for i, want := range [3]int{c.r, c.g, c.b} {
			// Unconverted P3 values are off by 20 and more.
			if d := got[i] - want; d < -12 || d > 12 {
				t.Errorf("corner at %d,%d is %v, want %d,%d,%d", c.x, c.y, got, c.r, c.g, c.b)
				break
			}
		}
	}
}

// sideways is a 64x48 JPEG, red on the left and blue on the right, that says it
// is to be turned a quarter clockwise: upright, red is on top.
func sideways(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 64, 48))
	for y := range 48 {
		for x := range 64 {
			img.Set(x, y, colour.NRGBA{R: 255, A: 255})
			if x >= 32 {
				img.Set(x, y, colour.NRGBA{B: 255, A: 255})
			}
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	// An APP1 with one Exif tag: orientation (0x0112), a short, 6.
	exif := "\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"
	return slices.Concat(b.Bytes()[:2], []byte(exif), b.Bytes()[2:])
}

func TestASidewaysJPEGComesOutUpright(t *testing.T) {
	// As the helper does it; a test binary has none.
	out, err := run(context.Background(), sideways(t), 32, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	top, _, _, _ := img.At(12, 4).RGBA()
	_, _, bottom, _ := img.At(12, 27).RGBA()
	if img.Bounds().Dx() != 24 || img.Bounds().Dy() != 32 || top>>8 < 200 || bottom>>8 < 200 {
		t.Errorf("size %v, red at the top %d, blue at the bottom %d", img.Bounds(), top>>8, bottom>>8)
	}
}

func TestOnlyTheHelperOpensAJPEGAndOnlyAWholeOne(t *testing.T) {
	jpg := sideways(t)
	if _, err := ToJPEG(context.Background(), jpg, 0, 0); !errors.Is(err, errRead) {
		t.Errorf("helper off: %v", err)
	}
	UseHelper(true)
	defer UseHelper(false)
	// There is no helper here, so reaching for it is the sign the photo was taken.
	if _, err := ToJPEG(context.Background(), jpg, 0, 0); !errors.Is(err, errNoHelper) {
		t.Errorf("whole: %v", err)
	}
	if _, err := ToJPEG(context.Background(), jpg[:len(jpg)-1], 0, 0); !errors.Is(err, errRead) {
		t.Errorf("cut: %v", err)
	}
}

func TestMetadataStaysBehind(t *testing.T) {
	if !bytes.Contains(fixture(t), []byte("MadeUpCam")) {
		t.Fatal("the fixture has no metadata to lose")
	}
	out, _ := convert(t, 0, 0)
	// 0x8825 points at the GPS block, 0x0112 is the orientation, in either byte order.
	for _, bad := range []string{"MadeUpCam", "\x88\x25\x00\x04", "\x25\x88\x04\x00", "\x01\x12\x00\x03", "\x12\x01\x03\x00", "ns.adobe.com/xap"} {
		if bytes.Contains(out, []byte(bad)) {
			t.Errorf("output holds %q", bad)
		}
	}
}

func TestMaxSideBoundsTheLongerSide(t *testing.T) {
	_, img := convert(t, 32, 0)
	if img.Bounds().Dx() != 24 || img.Bounds().Dy() != 32 {
		t.Fatalf("size %v, want 24x32", img.Bounds())
	}
}

func TestMaxBytesIsKept(t *testing.T) {
	full, _ := convert(t, 0, 0)
	limit := len(full) * 2 / 5
	out, img := convert(t, 0, limit)
	if len(out) > limit {
		t.Fatalf("%d bytes, over %d", len(out), limit)
	}
	if img.Bounds().Dy() >= 64 {
		t.Errorf("size %v: the limit was meant to need a smaller picture", img.Bounds())
	}
	if _, err := ToJPEG(context.Background(), fixture(t), 0, 100); !errors.Is(err, errBytes) {
		t.Errorf("impossible limit: %v", err)
	}
}

func TestWhatCannotBeReadIsRefused(t *testing.T) {
	data := fixture(t)
	jpg, _ := convert(t, 0, 0)
	huge := bytes.Clone(data)
	// Every ispe box states a size; make each claim 20000x20000.
	for i := 0; i+16 <= len(huge); i++ {
		if string(huge[i:i+4]) == "ispe" {
			binary.BigEndian.PutUint32(huge[i+8:], 20000)
			binary.BigEndian.PutUint32(huge[i+12:], 20000)
		}
	}
	for name, c := range map[string]struct {
		data []byte
		want error
	}{
		"cut short":       {data[:len(data)/3], errRead},
		"only the header": {data[:32], errRead},
		"empty":           {nil, errRead},
		"not a HEIC":      {jpg, errRead},
		"too many pixels": {huge, errPixels},
	} {
		if out, err := ToJPEG(context.Background(), c.data, 0, 0); !errors.Is(err, c.want) || out != nil {
			t.Errorf("%s: %d bytes, %v; want %v", name, len(out), err, c.want)
		}
	}
}

func TestACancelledCallerDoesNotWaitForItsTurn(t *testing.T) {
	slot <- struct{}{}
	defer func() { <-slot }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ToJPEG(ctx, fixture(t), 0, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestOnlyAJPEGOfBoundedSizeIsTakenFromTheHelper(t *testing.T) {
	big := make([]byte, maxAnswer+1)
	copy(big, "\xff\xd8\xff")
	if out, err := answered(big[:maxAnswer]); err != nil || len(out) != maxAnswer {
		t.Errorf("at the bound: %d bytes, %v", len(out), err)
	}
	for name, data := range map[string][]byte{"over the bound": big, "no JPEG": []byte("<html>"), "cut short": big[:2]} {
		if out, err := answered(data); !errors.Is(err, errWrite) || out != nil {
			t.Errorf("%s: %d bytes, %v", name, len(out), err)
		}
	}
}

func TestHEICIsToldByItsContent(t *testing.T) {
	jpg, _ := convert(t, 0, 0)
	for name, c := range map[string]struct {
		data string
		want bool
	}{
		"photo":            {string(fixture(t)), true},
		"HEIF":             {"\x00\x00\x00\x18ftypmif1\x00\x00\x00\x00mif1heic", true},
		"AVIF behind mif1": {"\x00\x00\x00\x18ftypmif1\x00\x00\x00\x00mif1avif", false},
		"MP4":              {"\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2", false},
		"JPEG":             {string(jpg), false},
		"short":            {"ftyp", false},
	} {
		if got := Is([]byte(c.data)); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestJPEGName(t *testing.T) {
	for name, want := range map[string]string{
		"IMG_1.HEIC":      "IMG_1.jpg",
		"scan.heif":       "scan.jpg",
		"IMG.JPEG":        "IMG.jpg",
		"photo 24.12":     "photo 24.12.jpg",
		"really-heic.jpg": "really-heic.jpg",
	} {
		if got := JPEGName(name); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
}
