package attach

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"strings"
	"testing"
)

func open(t *testing.T, data []byte, name string, lim Limits) (Result, error) {
	t.Helper()
	return Open(context.Background(), data, name, "", lim)
}

func pngBytes(t testing.TB, w, h int, alpha bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if alpha && x%2 == 0 {
				a = 100
			}
			copy(img.Pix[img.PixOffset(x, y):], []uint8{uint8(x * 7), uint8(y * 5), 90, a})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpegBytes(t testing.TB, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * 31)
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A 1x1 GIF.
var gifData = []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")

func decodeSize(t *testing.T, b []byte) (image.Point, string) {
	t.Helper()
	img, format, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return img.Bounds().Size(), format
}

func TestPixelBombRefusedBeforeDecode(t *testing.T) {
	b := pngBytes(t, 1, 1, false)
	// Claim 60000x60000 in the header and fix its checksum.
	binary.BigEndian.PutUint32(b[16:], 60000)
	binary.BigEndian.PutUint32(b[20:], 60000)
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
	if _, err := open(t, b, "a.png", DefaultLimits()); err == nil {
		t.Fatal("expected refusal")
	}
}

func TestImagesShrinkToLongSide(t *testing.T) {
	lim := DefaultLimits()
	lim.MaxImageSide = 100
	for name, data := range map[string][]byte{
		"png": pngBytes(t, 400, 200, false), "jpeg": jpegBytes(t, 400, 200),
	} {
		res, err := open(t, data, "x", lim)
		if err != nil || res.Kind != Image {
			t.Fatalf("%s: %v %v", name, res.Kind, err)
		}
		if sz, format := decodeSize(t, res.Bytes); sz != image.Pt(100, 50) || format != "jpeg" {
			t.Errorf("%s: got %v %s", name, sz, format)
		}
	}
}

func TestSmallImageNotEnlarged(t *testing.T) {
	res, err := open(t, gifData, "a.gif", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if sz, _ := decodeSize(t, res.Bytes); sz != image.Pt(1, 1) {
		t.Errorf("got %v", sz)
	}
}

func TestAlphaPNGStaysPNG(t *testing.T) {
	res, err := open(t, pngBytes(t, 20, 20, true), "a.png", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if _, format := decodeSize(t, res.Bytes); format != "png" || res.MIME != "image/png" {
		t.Errorf("got %s %s", format, res.MIME)
	}
}

func TestImageBytesCapStepsDown(t *testing.T) {
	lim := DefaultLimits()
	lim.MaxImageBytes = 4000
	res, err := open(t, jpegBytes(t, 300, 300), "a.jpg", lim)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Bytes) > lim.MaxImageBytes {
		t.Errorf("%d bytes over cap", len(res.Bytes))
	}
}

func TestPDFText(t *testing.T) {
	data, err := os.ReadFile("testdata/hello.pdf")
	if err != nil {
		t.Fatal(err)
	}
	res, err := open(t, data, "hello.pdf", DefaultLimits())
	if err != nil || res.Kind != Text || !strings.Contains(res.Text, "Hello attachment") {
		t.Fatalf("%+v %v", res, err)
	}
	lim := DefaultLimits()
	lim.MaxTextChars = 5
	res, _ = open(t, data, "hello.pdf", lim)
	if len([]rune(res.Text)) != 5 || !res.Truncated {
		t.Errorf("cap not applied: %q %v", res.Text, res.Truncated)
	}
}

func TestMalformedPDFHasNoTextAndNoPanic(t *testing.T) {
	data, _ := os.ReadFile("testdata/hello.pdf")
	for _, bad := range [][]byte{
		[]byte("%PDF-1.4\n garbage"),
		data[:len(data)/2],
		bytes.Replace(data, []byte("/Kids[3 0 R]"), []byte("/Kids[9 0 R]"), 1),
	} {
		res, err := open(t, bad, "bad.pdf", DefaultLimits())
		if err != nil || res.Kind != Text || res.Note == "" && res.Text == "" {
			t.Errorf("%+v %v", res, err)
		}
	}
}

func TestPDFOverByteCapNotParsed(t *testing.T) {
	data, _ := os.ReadFile("testdata/hello.pdf")
	lim := DefaultLimits()
	lim.MaxPDFBytes = len(data) - 1
	res, err := open(t, data, "hello.pdf", lim)
	if err != nil || res.Kind != Other || res.Text != "" {
		t.Errorf("%+v %v", res, err)
	}
}

func TestTextCapAndLatin1(t *testing.T) {
	lim := DefaultLimits()
	lim.MaxTextChars = 4
	res, _ := open(t, []byte("héllo wörld"), "a.txt", lim)
	if res.Kind != Text || res.Text != "héll" || !res.Truncated {
		t.Errorf("%+v", res)
	}
	res, _ = open(t, []byte("caf\xe9 au lait"), "a.txt", DefaultLimits())
	if res.Text != "café au lait" || res.Truncated {
		t.Errorf("%+v", res)
	}
}

func TestFakeJPEGIsText(t *testing.T) {
	res, err := Open(context.Background(), []byte("just words"), "photo.jpg", "image/jpeg", DefaultLimits())
	if err != nil || res.Kind != Text || res.Text != "just words" {
		t.Errorf("%+v %v", res, err)
	}
}

func TestFakeImageThatIsBrokenErrors(t *testing.T) {
	b := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 20)...)
	if _, err := open(t, b, "a.png", DefaultLimits()); err == nil {
		t.Error("expected error")
	}
}

func TestHEICIsOther(t *testing.T) {
	b := append([]byte("\x00\x00\x00\x18ftypheic"), make([]byte, 20)...)
	res, err := open(t, b, "IMG.heic", DefaultLimits())
	if err != nil || res.Kind != Other || res.Note == "" || res.Name != "IMG.heic" || res.Size != len(b) {
		t.Errorf("%+v %v", res, err)
	}
}

func TestBinaryIsOther(t *testing.T) {
	res, _ := open(t, []byte("PK\x03\x04\x00\x00\x00"), "a.zip", DefaultLimits())
	if res.Kind != Other {
		t.Errorf("%+v", res)
	}
}

func TestNonPositiveLimitsRejected(t *testing.T) {
	lim := DefaultLimits()
	lim.MaxPixels = 0
	if _, err := open(t, []byte("x"), "a", lim); err == nil {
		t.Error("expected error")
	}
}

func FuzzOpen(f *testing.F) {
	pdf, _ := os.ReadFile("testdata/hello.pdf")
	f.Add(pdf)
	f.Add(pngBytes(f, 4, 4, true))
	f.Add(jpegBytes(f, 4, 4))
	f.Add(gifData)
	f.Add([]byte("text"))
	f.Add([]byte("\x00\x00\x00\x18ftypheic"))
	lim := DefaultLimits()
	lim.DecodeTimeout = 2e9
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = Open(context.Background(), data, "f", "", lim)
	})
}

func TestPDFRefusedWhileAllParseSlotsBusy(t *testing.T) {
	data, _ := os.ReadFile("testdata/hello.pdf")
	pdfSlots <- struct{}{}
	pdfSlots <- struct{}{}
	res, err := open(t, data, "hello.pdf", DefaultLimits())
	<-pdfSlots
	<-pdfSlots
	if err != nil || res.Kind != Other || res.Note == "" {
		t.Fatalf("%+v %v", res, err)
	}
	res, _ = open(t, data, "hello.pdf", DefaultLimits())
	if res.Kind != Text {
		t.Fatalf("slot not released: %+v", res)
	}
}
