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
	"math/rand"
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

// withChecksum replaces the checksum that ends a flateStream's data.
func withChecksum(stream, sum string) string {
	_, data, _ := strings.Cut(strings.TrimSuffix(stream, "\nendstream"), "\nstream\n")
	data = data[:len(data)-4] + sum
	return fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream", len(data), data)
}

func TestPDFWithWrongChecksumsReads(t *testing.T) {
	for sum, note := range map[string]string{
		"\x00\x00\x00\x00":     "",
		"\x00\x00\x00\x00\r\n": "", // a line end counted in /Length
		"\x00\x00\x00\x01":     doubtText,
	} {
		data := onePagePDF("<< /Font << /F1 5 0 R >> >>",
			withChecksum(flateStream("BT (Hello ) Tj /F1 12 Tf <01> Tj ET\n", " ", 0), sum),
			type0Font(6), withChecksum(bfcharBlocks("01", "0041", 0), sum))
		res, err := open(t, data, "a.pdf", DefaultLimits())
		if err != nil || res.Truncated || res.Note != note || !strings.Contains(res.Text, "Hello A") {
			t.Errorf("checksum %x: %+v %v", sum, res, err)
		}
	}
}

func TestTimedOutPDFStillSaysItIsDamaged(t *testing.T) {
	if n := pdfNote(false, true, true, true); !strings.Contains(n, timedOutText) || !strings.Contains(n, doubtText) {
		t.Error(n)
	}
}

func TestPDFNoteTellsUnreadTextFromNoText(t *testing.T) {
	page := "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 5 0 R >>"
	file := func(pages, content string) []byte {
		return pdfFile("<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages "+pages+" >>", page, page, content)
	}
	const twoPages = "/Kids [3 0 R 4 0 R] /Count 2"
	drawing := flateStream("0 0 m 1 1 l S\n", " ", 0)
	text := flateStream("BT (Hello) Tj ET\n", " ", 0)
	cut := strings.TrimSuffix(flateStream("", "BT (Hello) Tj ET\n", 1<<10), "\nendstream")
	cut = strings.Replace(cut, "/Length ", "/Length 20 /Whole ", 1) + "\nendstream"
	for name, c := range map[string]struct {
		data      []byte
		maxPages  int
		note      string
		truncated bool
	}{
		"no text":                  {file(twoPages, drawing), 2, noText, false},
		"no text, pages left":      {file(twoPages, drawing), 1, noText, true},
		"not a compressed stream":  {file(twoPages, "<< /Length 4 /Filter /FlateDecode >>\nstream\njunk\nendstream"), 2, unreadText, true},
		"compressed stream cut":    {file(twoPages, cut), 2, unreadText, true},
		"pages that are not there": {file("/Kids [8 0 R 9 0 R] /Count 2", text), 2, unreadText, true},
		"damaged, no text":         {file(twoPages, withChecksum(drawing, "\x00\x00\x00\x01")), 2, unreadText, false},
		"no page count":            {file("/Kids [3 0 R 4 0 R]", text), 2, unreadText, true},
		"damaged file":             {[]byte("%PDF-1.4\n garbage"), 2, unreadText, true},
	} {
		lim := DefaultLimits()
		lim.MaxPDFPages = c.maxPages
		res, err := open(t, c.data, "a.pdf", lim)
		if err != nil || res.Text != "" || res.Note != c.note || res.Truncated != c.truncated {
			t.Errorf("%s: %+v %v", name, res, err)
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

// pdfFile builds a PDF of objs, numbered from 1; the first is the catalog.
func pdfFile(objs ...string) []byte {
	var out bytes.Buffer
	offs := make([]int, len(objs))
	out.WriteString("%PDF-1.4\n")
	for i, o := range objs {
		offs[i] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&out, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, xref)
	return out.Bytes()
}

// onePagePDF builds a one-page PDF with the given resources dictionary. objs
// are numbered from 4, and the first is the page's content stream.
func onePagePDF(resources string, objs ...string) []byte {
	return pdfFile(append([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources " + resources + " >>",
	}, objs...)...)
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
	if err != nil || !res.Truncated || res.Text != "" || res.Note != unreadText {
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
	defer func() { <-imageSlots }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := Open(ctx, pngBytes(t, 4, 4, false), "a.png", "", DefaultLimits())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

// packed is an object stored in an object stream: head, then fill bytes of
// 'a', then tail, so a huge object costs the test no memory to describe.
type packed struct {
	head string
	fill int
	tail string
}

// packedPDF builds a PDF 1.5 file with a cross-reference stream. direct
// objects are numbered from 1; the packed ones follow them, stored in one
// compressed object stream.
func packedPDF(direct []string, objs []packed) []byte {
	var out bytes.Buffer
	type entry struct{ kind, a, b int }
	entries := []entry{{0, 0, 0xffff}}
	obj := func(body string) {
		entries = append(entries, entry{1, out.Len(), 0})
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", len(entries)-1, body)
	}
	out.WriteString("%PDF-1.5\n")
	for _, d := range direct {
		obj(d)
	}
	stm := len(direct) + len(objs) + 1
	var head strings.Builder
	off := 0
	for i, o := range objs {
		fmt.Fprintf(&head, "%d %d ", len(direct)+1+i, off)
		off += len(o.head) + o.fill + len(o.tail) + 1
	}
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write([]byte(head.String()))
	fill := bytes.Repeat([]byte("a"), 1<<16)
	for _, o := range objs {
		_, _ = zw.Write([]byte(o.head))
		for n := o.fill; n > 0; n -= len(fill) {
			_, _ = zw.Write(fill[:min(n, len(fill))])
		}
		_, _ = zw.Write([]byte(o.tail + "\n"))
	}
	_ = zw.Close()
	for i := range objs {
		entries = append(entries, entry{2, stm, i})
	}
	obj(fmt.Sprintf("<< /Type /ObjStm /N %d /First %d /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream",
		len(objs), head.Len(), z.Len(), z.Bytes()))
	xref := out.Len()
	entries = append(entries, entry{1, xref, 0})
	var rows bytes.Buffer
	for _, e := range entries {
		rows.Write([]byte{byte(e.kind), byte(e.a >> 24), byte(e.a >> 16), byte(e.a >> 8), byte(e.a), byte(e.b >> 8), byte(e.b)})
	}
	fmt.Fprintf(&out, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n%s\nendstream\nendobj\n",
		len(entries)-1, len(entries), rows.Len(), rows.Bytes())
	fmt.Fprintf(&out, "startxref\n%d\n%%%%EOF\n", xref)
	return out.Bytes()
}

// The page dictionary itself is the bomb here, so it expands while the page
// is being looked up, before any page check can run.
func TestPackedPageBombStaysBounded(t *testing.T) {
	data := packedPDF(
		[]string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"},
		[]packed{{head: "<< /Type /Page /Parent 2 0 R /Junk (", fill: 64 << 20, tail: ") >>"}})
	bounded(t, data)
}

// A packed object of a few MB parses into millions of values, each taking
// far more memory than the two bytes that wrote it.
func TestPackedArrayBombStaysBounded(t *testing.T) {
	data := packedPDF(
		[]string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"},
		[]packed{{head: "<< /Type /Page /Parent 2 0 R /Junk [" + strings.Repeat("[0 0 0 0] ", 1<<20) + "] >>"}})
	bounded(t, data)
}

// An xref stream of a few KB can describe millions of entries.
func TestXrefStreamBombStaysBounded(t *testing.T) {
	const n = 4 << 20
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	entry := []byte{1, 9, 0}
	for range n {
		_, _ = zw.Write(entry)
	}
	_ = zw.Close()
	var out bytes.Buffer
	out.WriteString("%PDF-1.5\n1 0 obj\n<< /Type /Catalog >>\nendobj\n")
	xref := out.Len()
	fmt.Fprintf(&out, "2 0 obj\n<< /Type /XRef /Size %d /Index [1000000000 %d] /W [1 1 1] /Root 1 0 R /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream\nendobj\n",
		1000000000+n, n, z.Len(), z.Bytes())
	fmt.Fprintf(&out, "startxref\n%d\n%%%%EOF\n", xref)
	bounded(t, out.Bytes())
}

// Looking up an object packed in an object stream expands the stream again,
// so a long document packed the way most writers pack it expands far more than
// its size. Fifty pages over a large object stream must still read in full.
func TestLongPackedPDFReadsInFull(t *testing.T) {
	const pages, pads = 50, 300
	direct := []string{"<< /Type /Catalog /Pages 2 0 R >>", ""}
	var kids strings.Builder
	for i := range pages {
		direct = append(direct, flateStream(fmt.Sprintf("BT /F1 12 Tf (Page %d.) Tj ET\n", i+1), " ", 0))
	}
	first := len(direct) + 1
	var objs []packed
	for range pads {
		objs = append(objs, packed{head: "<< /Pad (", fill: 400, tail: ") >>"})
	}
	font := first + pads + pages
	for i := range pages {
		fmt.Fprintf(&kids, "%d 0 R ", first+pads+i)
		objs = append(objs, packed{head: fmt.Sprintf(
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R >> >> >>", 3+i, font)})
	}
	objs = append(objs, packed{head: "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>"})
	direct[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), pages)
	res, err := open(t, packedPDF(direct, objs), "long.pdf", DefaultLimits())
	if err != nil || res.Truncated {
		t.Fatalf("%v %v %q", err, res.Truncated, res.Note)
	}
	for i := range pages {
		if !strings.Contains(res.Text, fmt.Sprintf("Page %d.", i+1)) {
			t.Fatalf("page %d missing from %q", i+1, res.Text)
		}
	}
}

// type0Font is a font object whose codes are mapped to text by the ToUnicode
// stream object toUnicode.
func type0Font(toUnicode int) string {
	return fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /Made /Encoding /Identity-H /ToUnicode %d 0 R >>", toUnicode)
}

// bfcharBlocks is a ToUnicode map over one-byte codes whose blocks of 100
// entries map code to uni, repeated until the map is at least rawLen bytes;
// there is always one block.
func bfcharBlocks(code, uni string, rawLen int) string {
	const head = "1 begincodespacerange <00> <ff> endcodespacerange\n"
	return flateStream(head, "100 beginbfchar\n"+strings.Repeat("<"+code+"> <"+uni+">\n", 100)+"endbfchar\n", max(rawLen, len(head)+1))
}

// Flate expands to whitespace that ASCII85 drops: the page's output is
// empty, but the bytes passed between the filters must still count.
func TestFilterChainWhitespaceBombStaysBounded(t *testing.T) {
	strm := flateStream("", strings.Repeat(" ", 1<<16), 16<<20)
	strm = strings.Replace(strm, "/Filter /FlateDecode", "/Filter [/FlateDecode /ASCII85Decode]", 1)
	bounded(t, onePagePDF("<< >>", strm))
}

func TestOperandStackBombStaysBounded(t *testing.T) {
	bounded(t, onePagePDF("<< >>", flateStream("", "0 ", 3900<<10)))
}

// Every operator is looked up in each dictionary begun, so their number must
// stay small.
func TestDictionaryStackBombStaysBounded(t *testing.T) {
	const n = 20000
	head := strings.Repeat("0 dict begin\n", n)
	bounded(t, onePagePDF("<< >>", flateStream(head, "x\n", len(head)+2*n)))
}

// Each stream a page's contents name is opened as it is reached, not all at
// once, and opening one costs something even when it is empty.
func TestContentsArrayBombStaysBounded(t *testing.T) {
	bounded(t, onePagePDF("<< >>", "["+strings.Repeat("5 0 R ", 20000)+"]", flateStream(" ", " ", 0)))
}

// One code mapped to a long string, shown many times, must not expand the
// page's text without bound.
func TestFontMapTextAmplificationStaysBounded(t *testing.T) {
	cmap := flateStream("1 begincodespacerange <00> <ff> endcodespacerange\n1 beginbfchar\n<01> <"+strings.Repeat("0041", 32<<10)+">\nendbfchar\n", " ", 0)
	content := flateStream("BT /F0 12 Tf <"+strings.Repeat("01", 1000)+"> Tj ET\n", " ", 0)
	bounded(t, onePagePDF("<< /Font << /F0 5 0 R >> >>", content, type0Font(6), cmap))
}

// A parse that outlives its call must stop soon after, so that it gives back
// its slot. Each code here is checked against every entry of a large map.
func TestTimedOutPDFGivesBackItsSlot(t *testing.T) {
	content := flateStream("BT /F0 12 Tf ("+strings.Repeat("\x01", 500<<10)+") Tj ET\n", " ", 0)
	data := onePagePDF("<< /Font << /F0 5 0 R >> >>", content, type0Font(6), bfcharBlocks("02", "0041", 2400<<10))
	lim := DefaultLimits()
	lim.DecodeTimeout = 100 * time.Millisecond
	res, err := open(t, data, "slow.pdf", lim)
	if err != nil || !res.Truncated {
		t.Fatalf("%+v %v", res, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(pdfSlots) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("the parse still holds its slot")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// longPDF builds a PDF of pages pages, each drawing fill bytes of lines and
// showing a code in font F1, whose map is shared, and its number in F2.
func longPDF(pages, fill, mapLen int) []byte {
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", ""}
	font := 3 + 2*pages
	var kids strings.Builder
	for i := range pages {
		fmt.Fprintf(&kids, "%d 0 R ", 3+2*i)
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R /F2 %d 0 R >> >> >>", 4+2*i, font, font+2),
			flateStream(fmt.Sprintf("BT /F1 12 Tf <01> Tj /F2 12 Tf (Page %d.) Tj ET\n", i+1), "0 0 m 1 1 l S\n", fill))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), pages)
	return pdfFile(append(objs, type0Font(font+1), bfcharBlocks("01", "0041", mapLen),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")...)
}

// A long document whose pages each carry a few hundred KB of streams reads in
// full: no page's streams are charged twice, and a map shared by every page
// is read once.
func TestLongPDFWithSharedFontMapReadsInFull(t *testing.T) {
	const pages = 50
	res, err := open(t, longPDF(pages, 250<<10, 100<<10), "long.pdf", DefaultLimits())
	if err != nil || res.Truncated {
		t.Fatalf("%v %v %q", err, res.Truncated, res.Note)
	}
	for i := range pages {
		if !strings.Contains(res.Text, fmt.Sprintf("Page %d.", i+1)) {
			t.Fatalf("page %d missing", i+1)
		}
	}
	if n := strings.Count(res.Text, "A"); n != pages {
		t.Fatalf("%d codes decoded, want %d", n, pages)
	}
}

// A map every page uses is read, and charged, once for the document.
func TestFontMapSharedByEveryPageIsReadOnce(t *testing.T) {
	const pages = 50
	res, err := open(t, longPDF(pages, 0, 700<<10), "long.pdf", DefaultLimits())
	if err != nil || res.Truncated || strings.Count(res.Text, "A") != pages {
		t.Fatalf("%v %v %q", err, res.Truncated, res.Note)
	}
}

// Font names belong to a page: /F1 on one page and /F1 on the next can be
// different fonts with different maps.
func TestSameFontNameOnTwoPagesKeepsEachMap(t *testing.T) {
	page := "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 5 0 R /Resources << /Font << /F1 %d 0 R >> >> >>"
	data := pdfFile(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		fmt.Sprintf(page, 6), fmt.Sprintf(page, 8),
		flateStream("BT /F1 12 Tf <01> Tj ET\n", " ", 0),
		type0Font(7), bfcharBlocks("01", "0041", 0),
		type0Font(9), bfcharBlocks("01", "0042", 0))
	res, err := open(t, data, "a.pdf", DefaultLimits())
	if err != nil || !strings.Contains(res.Text, "A") || !strings.Contains(res.Text, "B") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestOneImageDecodeAtATime(t *testing.T) {
	if cap(imageSlots) != 1 {
		t.Fatalf("slots: %d", cap(imageSlots))
	}
}

func TestImageDecodeStopsAtItsTimeout(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1500, 1500))
	rng := rand.New(rand.NewSource(1))
	for i := range img.Pix {
		img.Pix[i] = uint8(rng.Intn(256))
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	lim := DefaultLimits()
	lim.DecodeTimeout = time.Millisecond
	_, err := open(t, b.Bytes(), "noise.png", lim)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestSixteenBitImageOverTheWeightedBudgetIsRefusedBeforeDecode(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA64(image.Rect(0, 0, 1500, 1500))); err != nil {
		t.Fatal(err)
	}
	lim := DefaultLimits()
	lim.MaxPixels = 3_000_000 // 2.25 MP fits as pixels, but at 8 bytes it is over 4*MaxPixels bytes
	// A busy slot would make a decode wait for its timeout: a refusal does not.
	imageSlots <- struct{}{}
	defer func() { <-imageSlots }()
	_, err := open(t, b.Bytes(), "deep.png", lim)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

// jpegHeader is a JPEG cut off at its first scan: enough for DecodeConfig.
func jpegHeader(sof byte, w, h int, sampling ...byte) []byte {
	b := []byte{0xff, 0xd8, 0xff, sof, 0, byte(8 + 3*len(sampling)), 8, byte(h >> 8), byte(h), byte(w >> 8), byte(w), byte(len(sampling))}
	for i, s := range sampling {
		b = append(b, byte(i+1), s, 0)
	}
	return append(b, 0xff, 0xda, 0, 2)
}

func TestProgressiveJPEGIsWeighedByItsCoefficientBuffers(t *testing.T) {
	lim := DefaultLimits() // 160 MB budget
	lim.DecodeTimeout = 50 * time.Millisecond
	// A busy slot makes an admitted decode wait out its timeout; a refusal does not.
	imageSlots <- struct{}{}
	defer func() { <-imageSlots }()
	cases := []struct {
		name    string
		data    []byte
		refused bool
	}{
		{"progressive 4:4:4 at 20 MP", jpegHeader(0xc2, 5000, 4000, 0x11, 0x11, 0x11), true},
		{"baseline 4:4:4 at 20 MP", jpegHeader(0xc0, 5000, 4000, 0x11, 0x11, 0x11), false},
		{"progressive 4:2:0 at 28 MP", jpegHeader(0xc2, 7000, 4000, 0x22, 0x11, 0x11), true},
		{"progressive 4:2:0 at 24 MP", jpegHeader(0xc2, 6000, 4000, 0x22, 0x11, 0x11), false},
		{"progressive CMYK at 12 MP", jpegHeader(0xc2, 4000, 3000, 0x11, 0x11, 0x11, 0x11), true},
	}
	for _, c := range cases {
		_, err := open(t, c.data, "p.jpg", lim)
		if c.refused == errors.Is(err, context.DeadlineExceeded) || err == nil {
			t.Errorf("%s: refused=%v, got %v", c.name, c.refused, err)
		}
	}
}
