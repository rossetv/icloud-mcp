// Package mime parses untrusted mail messages (RFC 5322, MIME and Apple's
// .emlx wrapper) into readable text and a list of attachments. Every limit is
// enforced while parsing; hitting one sets a flag and never panics.
package mime

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	stdmime "mime"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html/charset"

	"github.com/rossetv/icloud-mcp/internal/readlimit"
)

// Limits bound every resource a message can make the parser use. A zero field
// takes its default.
type Limits struct {
	MaxMessageBytes    int
	MaxParts           int
	MaxDepth           int
	MaxTextChars       int
	MaxHeaderBytes     int
	MaxAttachmentBytes int
	// TextOnly is a search's reading: it skips every part that is not text, so Parts stays
	// empty, and Text also holds the text of attached mails, which a search should find.
	TextOnly bool
}

// DefaultLimits returns the limits used for any field left zero.
func DefaultLimits() Limits {
	return Limits{
		MaxMessageBytes:    50 << 20,
		MaxParts:           200,
		MaxDepth:           10,
		MaxTextChars:       200_000,
		MaxHeaderBytes:     256 << 10,
		MaxAttachmentBytes: 30 << 20,
	}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxMessageBytes <= 0 {
		l.MaxMessageBytes = d.MaxMessageBytes
	}
	if l.MaxParts <= 0 {
		l.MaxParts = d.MaxParts
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = d.MaxDepth
	}
	if l.MaxTextChars <= 0 {
		l.MaxTextChars = d.MaxTextChars
	}
	if l.MaxHeaderBytes <= 0 {
		l.MaxHeaderBytes = d.MaxHeaderBytes
	}
	if l.MaxAttachmentBytes <= 0 {
		l.MaxAttachmentBytes = d.MaxAttachmentBytes
	}
	return l
}

// Errors returned by ParseEMLX and Attachment.
var (
	ErrBadEMLX   = errors.New("not a valid emlx file")
	ErrNoPart    = errors.New("no such part")
	ErrMissing   = errors.New("attachment content is not stored in this message")
	ErrTooLarge  = errors.New("attachment is too large")
	errNoMessage = errors.New("empty message")
)

// Address is one mailbox. When an address cannot be parsed, Address holds the
// raw header text and Name is empty.
type Address struct {
	Name    string
	Address string
}

func (a Address) String() string {
	switch {
	case a.Name == "":
		return a.Address
	case a.Address == "":
		return a.Name
	}
	return a.Name + " <" + a.Address + ">"
}

// Part is an attachment or other non-text part.
type Part struct {
	Index       string // dotted path, e.g. "1.2"
	Filename    string
	ContentType string
	Size        int // decoded bytes
	ContentID   string
	Missing     bool // body is not stored in the message (partial emlx)
	Stub        bool // an attached mail without its headers or content, as a partial emlx keeps it
	Cut         bool // the content does not decode to its end; set only where it was decoded
}

// Message is a parsed mail message.
type Message struct {
	Subject    string
	From       []Address
	To         []Address
	Cc         []Address
	Bcc        []Address
	ReplyTo    []Address
	Date       time.Time
	MessageID  string
	InReplyTo  string
	References []string

	Text       string // never holds the text of an attached mail, except under Limits.TextOnly
	Truncated  bool   // Text was cut at MaxTextChars
	Incomplete bool   // a size, part-count or depth limit left something out
	Parts      []Part
}

// Parse parses a raw RFC 5322 message.
func Parse(r io.Reader, lim Limits) (*Message, error) {
	lim = lim.withDefaults()
	data, err := readlimit.ReadUpTo(r, int64(lim.MaxMessageBytes), sizeHint(r))
	if err != nil {
		return nil, err
	}
	return parseBytes(data, lim)
}

// ParseBytes parses a raw message the caller already holds, without copying it.
func ParseBytes(data []byte, lim Limits) (*Message, error) {
	return parseBytes(data, lim.withDefaults())
}

// ParseAttachment parses data as ParseBytes does and also decodes the attachment
// at msg.Parts[n] in the same walk. The bytes are nil when the part has no body
// or n is out of range; ErrTooLarge, with the message, when they pass
// lim.MaxAttachmentBytes.
func ParseAttachment(data []byte, lim Limits, n int) (*Message, []byte, error) {
	lim = lim.withDefaults()
	msg, w, err := parse(data, lim, n)
	if err != nil {
		return nil, nil, err
	}
	if w.hit == nil || w.hit.part.Missing {
		return msg, nil, nil
	}
	out := w.hit.data
	if len(out) > lim.MaxAttachmentBytes {
		return msg, nil, ErrTooLarge
	}
	// A part is often a sub-slice of data; do not let a small one pin the whole message.
	if len(out) < len(data)/2 {
		out = bytes.Clone(out)
	}
	return msg, out, nil
}

func parseBytes(data []byte, lim Limits) (*Message, error) {
	msg, _, err := parse(data, lim, -1)
	return msg, err
}

// parse walks data; keep is the ordinal of the attachment whose bytes to decode, or -1.
func parse(data []byte, lim Limits, keep int) (*Message, *walker, error) {
	msg := &Message{}
	if len(data) > lim.MaxMessageBytes {
		data = data[:lim.MaxMessageBytes]
		msg.Incomplete = true
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil, errNoMessage
	}
	h, body, _ := splitEntity(data, lim.MaxHeaderBytes)
	fillHeaders(msg, h)
	w := &walker{lim: lim, msg: msg, keep: keep}
	w.entity(h, body, "1", 0)
	w.finish()
	return msg, w, nil
}

// EMLX returns the RFC 5322 bytes inside an Apple .emlx file: a first line
// holding the decimal byte count, that many bytes of message, then a plist
// that is ignored. A file shorter than its count yields what is there.
func EMLX(r io.Reader, lim Limits) ([]byte, error) {
	data, _, err := emlxInto(r, lim, nil)
	return data, err
}

// WholeEMLX is EMLX, and says whether data is the whole message: the file holds
// every byte its first line claims and the message is within the size limit.
func WholeEMLX(r io.Reader, lim Limits) (data []byte, whole bool, err error) {
	data, size, err := emlxInto(r, lim, nil)
	return data, err == nil && len(data) == size, err
}

// emlxInto is EMLX reading into buf's storage when it is large enough. size is
// the message's length as the file claims it; data is shorter when the file is
// cut off or size is over the limit.
func emlxInto(r io.Reader, lim Limits, buf []byte) (data []byte, size int, err error) {
	lim = lim.withDefaults()
	hint := sizeHint(r) // before the peek takes bytes off an in-memory reader
	br := bufio.NewReaderSize(r, 64)
	line, err := br.Peek(32)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return nil, 0, err
	}
	nl := bytes.IndexByte(line, '\n')
	if nl < 0 {
		return nil, 0, ErrBadEMLX
	}
	size, err = strconv.Atoi(strings.TrimSpace(string(line[:nl])))
	if err != nil || size < 0 {
		return nil, 0, ErrBadEMLX
	}
	_, _ = br.Discard(nl + 1)
	n := min(size, lim.MaxMessageBytes)
	// n is only what the file claims; the file's real size caps the buffer.
	if buf == nil {
		data, err = readlimit.ReadUpTo(br, int64(n)-1, min(int64(n), hint))
		return data, size, err
	}
	lr := io.LimitReader(br, int64(n))
	want := min(max(int(min(int64(n), hint)), 0)+1, n)
	if cap(buf) < want {
		buf = make([]byte, want)
	}
	got, err := io.ReadFull(lr, buf[:want])
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return buf[:got], size, nil
	}
	if err != nil {
		return buf[:got], size, err
	}
	rest, err := io.ReadAll(lr)
	return append(buf[:got], rest...), size, err
}

// ParseEMLX parses an Apple .emlx or .partial.emlx file. Parts whose body is
// absent (partial files keep attachments elsewhere) are marked Missing.
func ParseEMLX(r io.Reader, lim Limits) (*Message, error) {
	lim = lim.withDefaults()
	data, size, err := emlxInto(r, lim, nil)
	if err != nil {
		return nil, err
	}
	return parseEMLX(data, size > lim.MaxMessageBytes, lim)
}

func parseEMLX(data []byte, cut bool, lim Limits) (*Message, error) {
	msg, err := parseBytes(data, lim)
	if err != nil {
		return nil, err
	}
	msg.Incomplete = msg.Incomplete || cut
	return msg, nil
}

// ParseEMLXReuse is ParseEMLX reading the file into *buf, which it grows when
// the file needs more. The Message holds copies, so *buf may be reused at once.
func ParseEMLXReuse(r io.Reader, lim Limits, buf *[]byte) (*Message, error) {
	lim = lim.withDefaults()
	if *buf == nil {
		*buf = make([]byte, 0, 1)
	}
	data, size, err := emlxInto(r, lim, *buf)
	if cap(data) > cap(*buf) {
		*buf = data[:0]
	}
	if err != nil {
		return nil, err
	}
	return parseEMLX(data, size > lim.MaxMessageBytes, lim)
}

// Attachment returns the decoded bytes of the part at indexPath of the raw
// message src, never more than lim.MaxAttachmentBytes.
func Attachment(src []byte, indexPath string, lim Limits) ([]byte, Part, error) {
	lim = lim.withDefaults()
	if len(src) > lim.MaxMessageBytes {
		src = src[:lim.MaxMessageBytes]
	}
	h, body, _ := splitEntity(src, lim.MaxHeaderBytes)
	w := &walker{lim: lim, msg: &Message{}, target: indexPath, keep: -1}
	w.entity(h, body, "1", 0)
	if w.hit == nil {
		return nil, Part{}, ErrNoPart
	}
	if w.hit.part.Missing {
		return nil, w.hit.part, ErrMissing
	}
	data := w.hit.data
	if len(data) > lim.MaxAttachmentBytes {
		return nil, w.hit.part, ErrTooLarge
	}
	// A part is often a sub-slice of src; do not let a small one pin the whole message.
	if len(data) < len(src)/2 {
		data = bytes.Clone(data)
	}
	return data, w.hit.part, nil
}

type hit struct {
	part Part
	data []byte
}

// bodyText is the text collected for one mail: the message itself or one attached to it.
type bodyText struct {
	plain []string
	html  []string
	// plainBytes and htmlBytes count the text kept; past MaxTextChars*4 more adds nothing join would keep.
	plainBytes, htmlBytes int
	// plainLost and htmlLost say that some of that text could not be decoded.
	plainLost, htmlLost bool
}

type walker struct {
	lim   Limits
	msg   *Message
	count int
	bodyText
	attachedTexts []string // the texts of attached mails, kept only under TextOnly
	attachedChars int      // characters in attachedTexts
	target        string
	keep          int // ordinal of the part list entry whose bytes to keep; -1 none
	hit           *hit
	// shown, when set, is given every HTML part a mail program shows as the body,
	// and nothing else is collected.
	shown    func(params map[string]string, cte string, body []byte)
	attached int // attached mails that shown was not given
}

func (w *walker) done() bool { return w.target != "" && w.hit != nil }

func (w *walker) entity(h textproto.MIMEHeader, body []byte, path string, depth int) {
	if w.done() {
		return
	}
	if w.target != "" && !strings.HasPrefix(w.target+".", path+".") {
		return
	}
	w.count++
	if w.count > w.lim.MaxParts || depth > w.lim.MaxDepth {
		w.msg.Incomplete = true
		return
	}
	ct, params := parseType(h.Get("Content-Type"))
	switch {
	case strings.HasPrefix(ct, "multipart/") && params["boundary"] != "":
		partType := ""
		if ct == "multipart/digest" {
			partType = "message/rfc822" // what an untyped part of a digest is (RFC 2046, 5.1.5)
		}
		w.multipart(params["boundary"], body, path, depth, partType)
	case ct == "message/rfc822":
		if w.shown != nil {
			w.attached++ // an attached mail is not this mail's body
			return
		}
		data, whole := decodeWhole(body, h.Get("Content-Transfer-Encoding"))
		if !w.lim.TextOnly || w.target != "" {
			p := w.partInfo(ct, h, path)
			p.Size, p.Cut = len(data), !whole
			p.Stub = isStub(data)
			w.record(p, data, false)
		}
		ih, ib, _ := splitEntity(data, w.lim.MaxHeaderBytes)
		// What a stranger wrote in an attached mail must not pass as the sender's words.
		own := w.bodyText
		w.bodyText = bodyText{}
		w.entity(ih, ib, path+".1", depth+1)
		if w.lim.TextOnly && w.target == "" {
			text, cut := w.join(w.lim.MaxTextChars)
			// finish keeps no more than the limit, so no more is held.
			if w.attachedChars < w.lim.MaxTextChars {
				w.attachedTexts = append(w.attachedTexts, text)
				w.attachedChars += utf8.RuneCountInString(text)
			} else {
				cut = cut || text != ""
			}
			w.msg.Truncated = w.msg.Truncated || cut
		}
		w.bodyText = own
	default:
		if strings.HasPrefix(ct, "multipart/") {
			ct = "text/plain"
			// Without a boundary an inspection cannot find the parts.
			w.msg.Incomplete = w.msg.Incomplete || w.shown != nil && len(bytes.TrimSpace(body)) > 0
		}
		w.leaf(ct, params, h, body, path)
	}
}

// multipart walks the parts of body; partType is the type of one that names none, "" for text.
func (w *walker) multipart(boundary string, body []byte, path string, depth int, partType string) {
	n := 0
	dash := []byte("--" + boundary)
	_, pos, closing, ok := findDelimiter(body, dash, 0)
	for ok && !closing && !w.done() {
		start, next, closing2, found := findDelimiter(body, dash, pos)
		end := len(body)
		if found {
			end = start
			// The line break before a delimiter belongs to the delimiter.
		}
		// The line break before a delimiter belongs to the delimiter; a part
		// that runs to the end of the body loses its last one too.
		if end > pos && body[end-1] == '\n' {
			end--
			if end > pos && body[end-1] == '\r' {
				end--
			}
		}
		if !found && pos >= len(body) {
			// A last delimiter with nothing after it opens no part.
			break
		}
		h, data, complete := w.split(body[pos:end:end], partType)
		if !complete && !found {
			// Cut off inside its headers: there is no part to show. A part a
			// delimiter ends is header-only, not cut off.
			break
		}
		n++
		w.entity(h, data, path+"."+strconv.Itoa(n), depth+1)
		if w.msg.Incomplete && w.count > w.lim.MaxParts {
			break
		}
		ok, closing, pos = found, closing2, next
	}
	if n == 0 && w.target == "" {
		// Broken boundaries: keep the content readable rather than lose it.
		w.msg.Incomplete = w.msg.Incomplete || w.shown != nil && len(bytes.TrimSpace(body)) > 0
		w.leaf("text/plain", nil, textproto.MIMEHeader{}, body, path)
	}
}

// findDelimiter finds the first line at or after from that is dash, or dash
// followed by "--" (the closing delimiter). It returns the line's start and
// the start of the line after it. Parts are sub-slices of the body, never copies.
func findDelimiter(body, dash []byte, from int) (start, next int, closing, found bool) {
	for i := from; i <= len(body); {
		j := bytes.Index(body[i:], dash)
		if j < 0 {
			return 0, 0, false, false
		}
		j += i
		i = j + len(dash)
		if j > 0 && body[j-1] != '\n' {
			continue
		}
		line, next := body[i:], len(body)
		if eol := bytes.IndexByte(line, '\n'); eol >= 0 {
			line, next = line[:eol], i+eol+1
		}
		switch string(bytes.TrimRight(line, " \t\r")) {
		case "":
			return j, next, false, true
		case "--":
			return j, next, true, true
		}
	}
	return 0, 0, false, false
}

func (w *walker) partInfo(ct string, h textproto.MIMEHeader, path string) Part {
	return Part{
		Index:       path,
		ContentType: clean(ct),
		Filename:    filename(h),
		ContentID:   strings.Trim(clean(h.Get("Content-Id")), "<>"),
	}
}

func (w *walker) leaf(ct string, params map[string]string, h textproto.MIMEHeader, body []byte, path string) {
	p := w.partInfo(ct, h, path)
	disp, _ := parseType(h.Get("Content-Disposition"))
	isText := (ct == "text/plain" || ct == "text/html") && disp != "attachment" && p.Filename == ""
	cte := h.Get("Content-Transfer-Encoding")
	if w.shown != nil {
		// A mail program shows an HTML part as the body even when it has a name.
		if ct == "text/html" && disp != "attachment" {
			w.shown(params, cte, body)
		}
		// The internationalised form of an attached mail, read as a plain part.
		if ct == "message/global" {
			w.attached++
		}
		return
	}
	if !isText && w.target == "" {
		// Only the size is wanted, so count the decoded bytes without keeping them.
		if w.lim.TextOnly {
			return
		}
		if len(w.msg.Parts) != w.keep {
			p.Size = decodedSize(body, cte)
			p.Missing = len(body) == 0
			w.msg.Parts = append(w.msg.Parts, p)
			return
		}
	}
	if isText && w.target == "" {
		kept := &w.plainBytes
		if ct == "text/html" {
			kept = &w.htmlBytes
		}
		if *kept >= w.lim.MaxTextChars*4 {
			return
		}
		data, whole := decodeText(body, cte, w.lim.MaxTextChars*4-*kept)
		text := toUTF8(data, params["charset"], w.lim.MaxTextChars*4-*kept)
		*kept += len(text)
		if ct == "text/html" {
			w.html = append(w.html, text)
			w.htmlLost = w.htmlLost || !whole
		} else {
			w.plain = append(w.plain, text)
			w.plainLost = w.plainLost || !whole
		}
		return
	}
	data, whole := decodeWhole(body, cte)
	p.Size, p.Cut = len(data), !whole
	if !isText && len(body) == 0 {
		p.Missing = true
	}
	w.record(p, data, isText)
}

// record notes the part: as the target, or in the part list when it is not a body.
func (w *walker) record(p Part, data []byte, isText bool) {
	if w.target != "" {
		if p.Index == w.target {
			w.hit = &hit{part: p, data: data}
		}
		return
	}
	if !isText {
		if len(w.msg.Parts) == w.keep {
			w.hit = &hit{part: p, data: data}
		}
		w.msg.Parts = append(w.msg.Parts, p)
	}
}

// isStub reports whether an attached mail is stored as bare boundary lines and part headers.
func isStub(data []byte) bool {
	line, _, _ := bytes.Cut(bytes.TrimLeft(data, "\r\n"), []byte("\n"))
	return len(line) == 0 || bytes.HasPrefix(line, []byte("--"))
}

// join makes one text of what was collected, of at most max characters.
func (t *bodyText) join(max int) (text string, cut bool) {
	text = strings.Join(t.plain, "\n\n")
	if strings.TrimSpace(text) == "" && len(t.html) > 0 {
		text, cut = htmlToText(strings.NewReader(strings.Join(t.html, "\n")), max)
		cut = cut || t.htmlBytes >= max*4 || t.htmlLost // leaf keeps no more of the source
	} else {
		text, cut = cleanText(text), t.plainLost
	}
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > max {
		text, cut = cutRunes(text, max), true
	}
	return text, cut
}

func (w *walker) finish() {
	text, cut := w.join(w.lim.MaxTextChars)
	if len(w.attachedTexts) > 0 {
		text = strings.TrimSpace(strings.Join(append([]string{text}, w.attachedTexts...), "\n\n"))
		if utf8.RuneCountInString(text) > w.lim.MaxTextChars {
			text, cut = cutRunes(text, w.lim.MaxTextChars), true
		}
	}
	w.msg.Text, w.msg.Truncated = text, w.msg.Truncated || cut
}

// AttachedMails counts the mails attached to the message itself, given its parts as
// listed: one inside another goes along with it.
func AttachedMails(parts []Part) int {
	var found []string // their part indexes; a mail's parts follow it
	for _, p := range parts {
		inside := slices.ContainsFunc(found, func(i string) bool { return strings.HasPrefix(p.Index, i+".") })
		attached := p.ContentType == "message/rfc822" || p.ContentType == "message/global" ||
			strings.HasSuffix(strings.ToLower(p.Filename), ".eml")
		if !inside && attached {
			found = append(found, p.Index)
		}
	}
	return len(found)
}

func cutRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// headerBlock cuts data at its first empty line into the header lines, without
// the last one's line break, and the body.
// complete is false when the data ends inside a header line.
func headerBlock(data []byte) (hdr, body []byte, complete bool) {
	complete = true
	switch {
	case bytes.HasPrefix(data, []byte("\r\n")):
		body = data[2:]
	case bytes.HasPrefix(data, []byte("\n")):
		body = data[1:]
	default:
		end, sep := len(data), 0
		for _, s := range []string{"\r\n\r\n", "\n\n"} {
			if i := bytes.Index(data, []byte(s)); i >= 0 && i < end {
				end, sep = i, len(s)
			}
		}
		hdr = data[:end]
		if end < len(data) {
			body = data[end+sep:]
		} else {
			// A part whose body is empty ends at its last header's line break.
			complete = len(data) == 0 || bytes.HasSuffix(data, []byte("\n"))
		}
	}
	return hdr, body, complete
}

// splitEntity splits an entity into header and body, reading at most
// maxHeader bytes of header.
// complete is false when the data ends inside a header line.
func splitEntity(data []byte, maxHeader int) (h textproto.MIMEHeader, body []byte, complete bool) {
	hdr, body, complete := headerBlock(data)
	if len(hdr) > maxHeader {
		hdr = hdr[:maxHeader]
	}
	return readFields(hdr), body, complete
}

// readFields reads every header line of hdr. It passes over a line that is no
// header rather than stop there, or a junk line would hide the type that follows.
func readFields(hdr []byte) textproto.MIMEHeader {
	h := textproto.MIMEHeader{}
	for len(hdr) > 0 {
		var name, value string
		name, value, hdr = nextLine(hdr)
		if name != "" {
			h.Add(strings.TrimRight(name, " \t"), strings.Trim(value, " \t\r\n"))
		}
	}
	return h
}

// defaultType gives a part that names no type the one its container implies.
func defaultType(h textproto.MIMEHeader, t string) {
	if t != "" && h.Get("Content-Type") == "" {
		h.Set("Content-Type", t)
	}
}

func parseType(v string) (string, map[string]string) {
	if strings.TrimSpace(v) == "" {
		return "text/plain", nil
	}
	t, params, err := stdmime.ParseMediaType(v)
	if t == "" {
		// Malformed parameters: keep the bare type.
		t = strings.ToLower(strings.TrimSpace(strings.SplitN(v, ";", 2)[0]))
		if err != nil && !strings.Contains(t, "/") {
			t = "text/plain"
		}
		// A comment after the type does not stop it naming an attached mail.
		if strings.HasPrefix(t, "message/") {
			t, _, _ = strings.Cut(t, "(")
			t = strings.TrimSpace(t)
		}
	}
	return t, params
}

func filename(h textproto.MIMEHeader) string {
	_, dp := parseType(h.Get("Content-Disposition"))
	name := dp["filename"]
	if name == "" {
		_, tp := parseType(h.Get("Content-Type"))
		name = tp["name"]
	}
	name = decodeWords(name)
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return name
}

var wordDecoder = &stdmime.WordDecoder{
	CharsetReader: func(label string, r io.Reader) (io.Reader, error) {
		return charset.NewReaderLabel(label, r)
	},
}

func decodeWords(s string) string {
	out, err := wordDecoder.DecodeHeader(s)
	if err != nil {
		out = s
	}
	return clean(out)
}

// clean makes a header value one line of valid UTF-8 without control characters.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

func fillHeaders(m *Message, h textproto.MIMEHeader) {
	m.Subject = decodeWords(h.Get("Subject"))
	m.From = addresses(h, "From")
	m.To = addresses(h, "To")
	m.Cc = addresses(h, "Cc")
	m.Bcc = addresses(h, "Bcc")
	m.ReplyTo = addresses(h, "Reply-To")
	if d, err := mail.ParseDate(strings.TrimSpace(h.Get("Date"))); err == nil {
		m.Date = d
	}
	m.MessageID = clean(h.Get("Message-Id"))
	m.InReplyTo = clean(h.Get("In-Reply-To"))
	m.References = strings.Fields(clean(strings.Join(h.Values("References"), " ")))
}

func addresses(h textproto.MIMEHeader, key string) []Address {
	raw := strings.Join(h.Values(key), ",")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	p := mail.AddressParser{WordDecoder: wordDecoder}
	list, err := p.ParseList(raw)
	if err != nil {
		return []Address{{Address: clean(raw)}}
	}
	out := make([]Address, 0, len(list))
	for _, a := range list {
		out = append(out, Address{Name: clean(a.Name), Address: clean(a.Address)})
	}
	return out
}

// decode undoes the content transfer encoding, leniently.
func decode(body []byte, cte string) []byte {
	data, _ := decodeWhole(body, cte)
	return data
}

// decodeWhole is decode, and says whether it got to the end of body.
func decodeWhole(body []byte, cte string) (data []byte, whole bool) {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		end := bytes.IndexByte(body, '=')
		return decodeBase64(body), end < 0 || !goesOn(body[end:])
	case "quoted-printable":
		out, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(body)))
		if err != nil {
			// A last "=" continues a line onto nothing, which loses nothing.
			last := bytes.TrimSuffix(bytes.TrimRight(body, " \t\r\n"), []byte("="))
			_, rerr := io.Copy(io.Discard, quotedprintable.NewReader(bytes.NewReader(last)))
			return out, rerr == nil
		}
		return out, true
	}
	return body, true
}

// goesOn says that what follows base64 padding is more base64 and not, say, a
// list's footer or a stray byte.
func goesOn(rest []byte) bool {
	more := false
	for _, c := range rest {
		switch {
		case base64Alphabet[c]:
			more = true
		case !strings.ContainsRune("= \t\r\n", rune(c)):
			return false
		}
	}
	return more
}

// decodeText is decode for a body's text: where decode stops short it reads on,
// as a mail program does. It returns at most limit bytes, and reads no more of
// body than they can need, or a hostile one would take seconds.
func decodeText(body []byte, cte string, limit int) (data []byte, whole bool) {
	// The longest form, "=XX" with soft line breaks, takes under four bytes for one.
	cut := len(body)/4 > limit
	if cut {
		body = body[:limit*4]
	}
	if data, whole = decodeWhole(body, cte); !whole {
		data, whole = decodeShown(body, strings.ToLower(strings.TrimSpace(cte)))
	}
	if len(data) > limit {
		data, cut = data[:limit], true
	}
	return data, whole && !cut
}

// decodedSize is len(decode(body, cte)) without building the result.
func decodedSize(body []byte, cte string) int {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		n := 0
		for _, c := range body {
			if base64Alphabet[c] {
				n++
			} else if c == '=' {
				break
			}
		}
		if n%4 == 1 {
			n--
		}
		return n * 3 / 4
	case "quoted-printable":
		n, _ := io.Copy(io.Discard, quotedprintable.NewReader(bytes.NewReader(body)))
		return int(n)
	}
	return len(body)
}

var base64Alphabet = func() (ok [256]bool) {
	for _, c := range []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/") {
		ok[c] = true
	}
	return
}()

func decodeBase64(body []byte) []byte {
	buf := make([]byte, 0, len(body))
	for _, c := range body {
		if base64Alphabet[c] {
			buf = append(buf, c)
		} else if c == '=' {
			break
		}
	}
	if len(buf)%4 == 1 {
		buf = buf[:len(buf)-1]
	}
	// The output is shorter than the input, so it can overwrite it.
	n, _ := base64.RawStdEncoding.Decode(buf, buf)
	return buf[:n]
}

// toUTF8 converts body from the named charset to UTF-8, reading at most max bytes.
func toUTF8(data []byte, label string, max int) string {
	// Valid UTF-8 needs no reader and no growing buffer. A named charset keeps the
	// decoder for invalid bytes, which it repairs one replacement per byte.
	if l := strings.ToLower(strings.TrimSpace(label)); l == "" || l == "utf-8" || l == "utf8" {
		d := data[:min(len(data), max)]
		if utf8.Valid(d) {
			return string(d)
		}
		if l == "" {
			return string(bytes.ToValidUTF8(d, []byte("\uFFFD")))
		}
	}
	var r io.Reader = bytes.NewReader(data)
	if label != "" {
		if cr, err := charset.NewReaderLabel(label, r); err == nil {
			r = cr
		}
	}
	out, _ := io.ReadAll(io.LimitReader(r, int64(max)))
	return strings.ToValidUTF8(string(out), "\uFFFD")
}

// cleanText normalises line ends and drops control and invisible characters.
func cleanText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range s {
		switch {
		case r == '\r':
			b.WriteByte('\n')
		case r == '\n':
			if i == 0 || s[i-1] != '\r' {
				b.WriteByte('\n')
			}
		case r == '\t':
			b.WriteByte('\t')
		case unicode.IsControl(r), invisible(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func invisible(r rune) bool {
	switch r {
	case '\u200B', '\u200C', '\u200D', '\u2060', '\uFEFF', '\u00AD':
		return true
	}
	return false
}

// sizeHint is how many bytes r holds, where it says so: a file or an
// in-memory reader. Zero means unknown.
func sizeHint(r io.Reader) int64 {
	switch v := r.(type) {
	case interface{ Len() int }:
		return int64(v.Len())
	case interface{ Stat() (os.FileInfo, error) }:
		if fi, err := v.Stat(); err == nil && fi.Mode().IsRegular() {
			return fi.Size()
		}
	}
	return 0
}
