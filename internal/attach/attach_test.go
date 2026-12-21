package attach

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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

// flateStream is a FlateDecode stream object whose data is head followed by
// chunk repeated until at least rawLen bytes, small on disk once compressed.
func flateStream(head, chunk string, rawLen int) string {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write([]byte(head))
	c := []byte(chunk)
	for n := len(head); n < rawLen; n += len(c) {
		_, _ = zw.Write(c)
	}
	_ = zw.Close()
	return fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream", z.Len(), z.Bytes())
}

// onePagePDF builds a one-page PDF with the given resources dictionary. objs
// are numbered from 4, and the first is the page's content stream.
func onePagePDF(resources string, objs ...string) []byte {
	var out bytes.Buffer
	var offs []int
	obj := func(body string) {
		offs = append(offs, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", len(offs), body)
	}
	out.WriteString("%PDF-1.4\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources " + resources + " >>")
	for _, o := range objs {
		obj(o)
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&out, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, xref)
	return out.Bytes()
}

// bombPDF builds a one-page PDF whose content stream is rawLen bytes of text
// operators once expanded, but small on disk.
func bombPDF(rawLen int) []byte {
	return onePagePDF("<< >>", flateStream("", strings.Repeat("BT (aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa) Tj ET\n", 1000), rawLen))
}

// fontMapPDF builds a one-page PDF that shows text in each of fonts fonts,
// each with its own ToUnicode map of rawLen bytes once expanded.
func fontMapPDF(fonts, rawLen int) []byte {
	var res, content strings.Builder
	objs := []string{""}
	for i := range fonts {
		fmt.Fprintf(&res, "/F%d %d 0 R ", i, 5+2*i)
		fmt.Fprintf(&content, "BT /F%d 12 Tf <0001> Tj ET\n", i)
		objs = append(objs,
			fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /Made /Encoding /Identity-H /ToUnicode %d 0 R >>", 6+2*i),
			flateStream("1 begincodespacerange <0000> <ffff> endcodespacerange\n",
				"100 beginbfchar\n"+strings.Repeat("<0001> <0041>\n", 100)+"endbfchar\n", rawLen))
	}
	objs[0] = flateStream(content.String(), " ", 0)
	return onePagePDF("<< /Font << "+res.String()+">> >>", objs...)
}

// bounded opens data and fails unless the page was skipped as too big
// without allocating much on the way.
func bounded(t *testing.T, data []byte) {
	t.Helper()
	if len(data) > 2<<20 {
		t.Fatalf("test PDF is not small: %d", len(data))
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	lim := DefaultLimits()
	lim.DecodeTimeout = time.Minute
	res, err := open(t, data, "bomb.pdf", lim)
	runtime.ReadMemStats(&after)
	if err != nil || !res.Truncated || res.Text != "" {
		t.Fatalf("%+v %v", res, err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
		t.Fatalf("allocated %d MiB", got>>20)
	}
}

func TestCompressedPDFBombStaysBounded(t *testing.T) {
	bounded(t, bombPDF(128<<20))
}

func TestFontMapBombStaysBounded(t *testing.T) {
	bounded(t, fontMapPDF(1, 100<<20))
}

func TestFontMapsShareOnePageBudget(t *testing.T) {
	bounded(t, fontMapPDF(3, maxPageStream*2/3))
}

func TestPDFFontMapDecodesText(t *testing.T) {
	res, err := open(t, fontMapPDF(2, 1000), "a.pdf", DefaultLimits())
	if err != nil || res.Truncated || strings.Count(res.Text, "A") != 2 {
		t.Fatalf("%+v %v", res, err)
	}
}

// The page budget leaves out XObjects because text extraction never follows
// Do; if it starts to, their streams must join the budget.
func TestPDFFormXObjectsAreNotRead(t *testing.T) {
	data := onePagePDF("<< /XObject << /X0 5 0 R >> >>",
		flateStream("q /X0 Do Q\n", " ", 0),
		strings.Replace(flateStream("BT (hidden) Tj ET\n", " ", 0), "<<", "<< /Type /XObject /Subtype /Form /BBox [0 0 100 100]", 1))
	res, err := open(t, data, "a.pdf", DefaultLimits())
	if err != nil || strings.Contains(res.Text, "hidden") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPDFTextCutByBytesNotRunes(t *testing.T) {
	data := bombPDF(200 << 10)
	lim := DefaultLimits()
	lim.MaxTextChars = 50
	res, err := open(t, data, "a.pdf", lim)
	if err != nil || !res.Truncated || utf8.RuneCountInString(res.Text) != 50 {
		t.Fatalf("%d %v %v", utf8.RuneCountInString(res.Text), res.Truncated, err)
	}
}

func TestImageDecodeWaitsForASlotAndGivesUpWithItsContext(t *testing.T) {
	imageSlots <- struct{}{}
	imageSlots <- struct{}{}
	defer func() { <-imageSlots; <-imageSlots }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := Open(ctx, pngBytes(t, 4, 4, false), "a.png", "", DefaultLimits())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}
