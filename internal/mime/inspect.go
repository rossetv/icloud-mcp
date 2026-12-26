package mime

import (
	"bufio"
	"bytes"
	"fmt"
	"mime/quotedprintable"
	"net/textproto"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// The caps of an Inspection keep a normal message far below them and the worst
// one small enough to be read in a conversation.
const (
	maxHeaders     = 500
	maxHeadersSize = 128 << 10
	maxHeaderValue = 16 << 10
	maxFieldName   = 998 // the longest line RFC 5322 allows

	maxLinks     = 500
	maxLinksSize = 128 << 10
	maxLinkText  = 300 // characters

	maxImages     = 200
	maxImagesSize = 64 << 10

	maxAddress   = 8 << 10
	maxHTMLBytes = 8 << 20 // decoded, over all parts

	// shortenedMark ends an address cut short where no field can say so.
	shortenedMark = "… [shortened]"
)

// HeaderLine is one header line of a message, as written.
type HeaderLine struct {
	Name, Value string
	Cut         bool // Value is only its start
}

// Link is an address the HTML of a message offers to follow.
type Link struct {
	Text, URL string
	Cut       bool // URL is only its start
}

// Inspection is what a message says about where it came from and where it leads.
type Inspection struct {
	Headers    []HeaderLine
	HeadersCut bool
	Base       string // the address of the first <base href>, "" when none
	Links      []Link
	LinksCut   bool
	Images     []string // remote images, each once
	ImagesCut  bool
	Attached   int // mails attached to the message, which are not looked into
}

// Inspect reads every header line of the raw message data, in order, and the
// links and remote images of the HTML shown as its body. It only reads data:
// no address is resolved or opened.
func Inspect(data []byte) Inspection {
	lim := DefaultLimits()
	over := len(data) > lim.MaxMessageBytes
	if over {
		data = data[:lim.MaxMessageBytes]
	}
	var in Inspection
	hdr, _, _ := headerBlock(data)
	in.readHeaders(hdr)

	s := &scanner{in: &in, left: maxHTMLBytes, seen: map[string]bool{}}
	w := &walker{lim: lim, msg: &Message{}, keep: -1, shown: s.part}
	h, body, _ := w.split(data)
	w.entity(h, body, "1", 0)
	in.Attached = w.attached
	missed := over || w.msg.Incomplete
	in.LinksCut = in.LinksCut || missed
	in.ImagesCut = in.ImagesCut || missed
	s.finish()
	return in
}

// LinksNotShown counts the different addresses among the listed links that text
// does not hold. A shortened address cannot be looked for, so it counts.
func (in Inspection) LinksNotShown(text string) int {
	seen := map[string]bool{}
	n := 0
	for _, l := range in.Links {
		url := strings.TrimSpace(l.URL)
		if seen[url] {
			continue
		}
		seen[url] = true
		if l.Cut || !strings.Contains(text, url) {
			n++
		}
	}
	return n
}

var unfold = strings.NewReplacer("\r\n", "", "\n", "")

// nextLine takes the first header line off hdr, its folding undone, and splits
// it at its colon. A line that is no header is all value.
func nextLine(hdr []byte) (name, value string, rest []byte) {
	lineEnd := func(from int) int {
		if i := bytes.IndexByte(hdr[from:], '\n'); i >= 0 {
			return from + i + 1
		}
		return len(hdr)
	}
	end := lineEnd(0)
	for end < len(hdr) && (hdr[end] == ' ' || hdr[end] == '\t') {
		end = lineEnd(end)
	}
	line := unfold.Replace(string(hdr[:end]))
	if n, v, ok := strings.Cut(line, ":"); ok && isFieldName(n) {
		return n, v, hdr[end:]
	}
	return "", line, hdr[end:]
}

var (
	// headerName is stricter than the standard, so that a line of HTML or text
	// with a colon in it is not taken for a header.
	headerName = regexp.MustCompile(`^([A-Za-z0-9._-]+)[ \t]*:`)
	// markup is a line that may hold a link or an image.
	markup = regexp.MustCompile(`(?i)^\s*<|<(?:a|area|img|form|button|input|base|source|video|image|style)(?:[\s/>]|$)|url\(|\b(?:href|src|action|background)\s*=`)
)

// bodyStart looks in a header block for a body that began without an empty
// line, and returns where, or -1 when the block is read as it was cut. ended
// says that an empty line follows the block. skipped says that a line read past
// as junk may hold a link.
func bodyStart(hdr []byte, ended bool) (start int, skipped bool) {
	start = -1
	var name string // of the header a folded line would continue
	// Of the junk since start: whether a line is markup, whether it may hold a
	// link, and whether only headers follow its first line.
	var ends, linked, base64 bool
	onlyHeaders := true
	for off := 0; off < len(hdr); {
		end := len(hdr)
		if i := bytes.IndexByte(hdr[off:], '\n'); i >= 0 {
			end = off + i + 1
		}
		line := strings.TrimRight(string(hdr[off:end]), "\r\n")
		m := headerName.FindStringSubmatch(line)
		// The headers the reading leans on never fold onto a tag.
		folded := line != "" && (line[0] == ' ' || line[0] == '\t') && name != "" &&
			(!strings.HasPrefix(name, "content-") || name == "content-id" || !strings.HasPrefix(strings.TrimSpace(line), "<"))
		switch {
		case m != nil:
			name = strings.ToLower(m[1])
			// Junk with real MIME headers after it is read past.
			if name == "content-type" || name == "content-transfer-encoding" || name == "content-disposition" {
				skipped = skipped || linked
				start, ends, linked, onlyHeaders = -1, false, false, true
			}
		case !folded:
			// An empty line of another kind ends the headers as surely as markup.
			isMarkup := markup.MatchString(line)
			ends = ends || isMarkup || line == ""
			linked = linked || isMarkup
			if start < 0 {
				start = off
			} else {
				onlyHeaders = false
			}
			name = ""
		}
		if name == "content-transfer-encoding" {
			base64 = base64 || strings.Contains(strings.ToLower(line), "base64")
		}
		off = end
	}
	// Junk that is no markup is read past too where headers alone follow it, or
	// before an encoded body, which starting at the junk would spoil.
	if start >= 0 && ended && !ends && (base64 || onlyHeaders) {
		return -1, skipped
	}
	// Decoding from a guessed start may spoil an encoded body.
	return start, skipped || start >= 0 && base64
}

// split is splitEntity, or for an inspection a reading that no malformed header
// line stops and that finds a body with no empty line before it: mail programs
// show the HTML of both.
func (w *walker) split(data []byte) (textproto.MIMEHeader, []byte, bool) {
	if w.shown == nil {
		return splitEntity(data, w.lim.MaxHeaderBytes)
	}
	hdr, body, complete := headerBlock(data)
	start, skipped := bodyStart(hdr, body != nil)
	if start >= 0 {
		hdr, body, complete = hdr[:start], data[start:], true
	}
	w.msg.Incomplete = w.msg.Incomplete || skipped
	if len(hdr) > w.lim.MaxHeaderBytes {
		// What is left out may say where the HTML is.
		hdr, w.msg.Incomplete = hdr[:w.lim.MaxHeaderBytes], true
	}
	h := textproto.MIMEHeader{}
	for len(hdr) > 0 {
		var name, value string
		name, value, hdr = nextLine(hdr)
		if name != "" {
			h.Add(strings.TrimRight(name, " \t"), strings.Trim(value, " \t\r\n"))
		}
	}
	w.settleHTML(h)
	if isMailFile(h) {
		w.attached++
	}
	// A body whose type is not one that is scanned would be passed over unsaid.
	if ct, _ := parseType(h.Get("Content-Type")); start >= 0 && ct != "text/html" &&
		!strings.HasPrefix(ct, "multipart/") && markup.Match(body) {
		w.msg.Incomplete = true
	}
	return h, body, complete
}

// isMailFile says that a part is a mail attached as a file of another type, and
// one neither counted by its type nor read as the body or for its parts.
func isMailFile(h textproto.MIMEHeader) bool {
	if !strings.HasSuffix(strings.ToLower(filename(h)), ".eml") {
		return false
	}
	ct, _ := parseType(h.Get("Content-Type"))
	disp, _ := parseType(h.Get("Content-Disposition"))
	return ct != "message/rfc822" && ct != "message/global" && !strings.HasPrefix(ct, "multipart/") &&
		(ct != "text/html" || disp == "attachment")
}

// settleHTML marks headers a mail program might read otherwise than here, where
// HTML or parts are at stake, and has what one of them calls HTML scanned.
func (w *walker) settleHTML(h textproto.MIMEHeader) {
	htmlType, atStake := "", false
	for _, v := range h.Values("Content-Type") {
		t, _ := parseType(v)
		if strings.HasPrefix(t, "text/html") {
			htmlType, atStake = v, true
		}
		atStake = atStake || strings.HasPrefix(t, "multipart/")
	}
	if !atStake {
		return
	}
	if differ(h.Values("Content-Type"), func(v string) string {
		t, p := parseType(v)
		return t + "\n" + strings.ToLower(p["charset"]) + "\n" + p["boundary"]
	}) || differ(h.Values("Content-Transfer-Encoding"), func(v string) string {
		switch e := strings.ToLower(encodingName(v)); e {
		case "7bit", "8bit", "binary":
			return "" // all leave the bytes as they are
		default:
			return e
		}
	}) || differ(h.Values("Content-Disposition"), func(v string) string {
		t, _ := parseType(v)
		return t
	}) {
		w.msg.Incomplete = true
	}
	if first, _ := parseType(h.Get("Content-Type")); htmlType != "" && first != "text/html" && !strings.HasPrefix(first, "multipart/") {
		if t, _ := parseType(htmlType); t != "text/html" {
			htmlType, w.msg.Incomplete = "text/html", true
		}
		h.Set("Content-Type", htmlType)
	}
}

// differ says that not every value reads as the first does.
func differ(values []string, read func(string) string) bool {
	if len(values) < 2 {
		return false
	}
	first := read(values[0])
	for _, v := range values[1:] {
		if read(v) != first {
			return true
		}
	}
	return false
}

// encodingName is the first word of a Content-Transfer-Encoding, which alone
// names the encoding.
func encodingName(cte string) string {
	if f := strings.FieldsFunc(cte, func(r rune) bool { return r == ';' || unicode.IsSpace(r) }); len(f) > 0 {
		return f[0]
	}
	return cte
}

func (in *Inspection) readHeaders(hdr []byte) {
	size := 0
	for len(hdr) > 0 {
		var l HeaderLine
		l.Name, l.Value, hdr = nextLine(hdr)
		if l.Name == "" && strings.Trim(l.Value, " \t\r") == "" {
			continue
		}
		l.Name = strings.ToValidUTF8(l.Name, "\uFFFD")
		l.Value = strings.ToValidUTF8(strings.Trim(l.Value, " \t\r\n"), "\uFFFD")
		if len(l.Value) > maxHeaderValue {
			l.Value, l.Cut, in.HeadersCut = cutBytes(l.Value, maxHeaderValue), true, true
		}
		size += len(l.Name) + len(l.Value)
		if len(in.Headers) == maxHeaders || size > maxHeadersSize {
			in.HeadersCut = true
			return
		}
		in.Headers = append(in.Headers, l)
	}
}

// isFieldName tells a header's name from the text before a colon in a line that
// is no header, such as the time in an mbox "From " line.
func isFieldName(s string) bool {
	s = strings.TrimRight(s, " \t")
	return s != "" && len(s) <= maxFieldName && !strings.ContainsAny(s, " \t")
}

// cutBytes is the start of the valid UTF-8 string s, at most n bytes long.
func cutBytes(s string, n int) string {
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

type image struct {
	url      string
	relative bool // remote only when the HTML has a base address
}

// scanner gathers the links and images of the HTML parts of one message.
type scanner struct {
	in      *Inspection
	left    int // decoded HTML bytes still to be read
	hasBase bool
	images  []image
	seen    map[string]bool
	a       *openLink
	button  *openLink
	sizes   []openSize // the open elements of the document, for the font size each inherits
}

// openLink is a link whose text is still being read.
type openLink struct {
	at            int // index in Links
	words, images textWriter
	skipTag       string // the hidden element inside the link that is being left out
	skipDepth     int
}

func (s *scanner) part(params map[string]string, cte string, body []byte) {
	cte = encodingName(cte) // an unknown one is none
	var text string
	unread := false
	if s.left > 0 {
		data, whole := decodeShown(body, cte)
		label := params["charset"]
		// What a charset nobody here decodes spells in ASCII is still read.
		if undecodable(label) {
			label, whole = "", false
		}
		text = toUTF8(data, label, s.left+1)
		unread = !whole
	}
	switch strings.ToLower(cte) {
	case "", "7bit", "8bit", "binary", "base64", "quoted-printable":
	default:
		// With no tag in it, an unknown encoding was one after all.
		unread = unread || strings.TrimSpace(text) != "" && !strings.Contains(text, "<")
	}
	// A tag torn by NUL bytes is a two-byte charset that was not named or not read.
	if unread || strings.Contains(text, "<\x00") {
		s.in.LinksCut, s.in.ImagesCut = true, true
	}
	if s.left <= 0 || len(text) > s.left {
		s.in.LinksCut, s.in.ImagesCut = true, true
		if s.left <= 0 {
			return
		}
		text = cutBytes(text, s.left)
		s.left = 0
	} else {
		s.left -= len(text)
	}
	s.scan(text)
}

// rawControl is the bytes quoted-printable may only hold encoded.
var rawControl = regexp.MustCompile(`[\x00-\x08\x0B\x0C\x0E-\x1F\x7F]`)

// decodeShown is decode for the HTML of an inspection: it reads on where the
// strict decoders stop, as mail programs do, and says when something was lost.
func decodeShown(body []byte, cte string) (data []byte, whole bool) {
	switch strings.ToLower(cte) {
	case "base64":
		// Pieces encoded one by one each end in their own padding.
		for len(body) > 0 {
			var piece []byte
			piece, body, _ = bytes.Cut(body, []byte("="))
			data = append(data, decodeBase64(piece)...)
		}
		return data, true
	case "quoted-printable":
		// A last "=" continues a line onto nothing.
		body = bytes.TrimSuffix(bytes.TrimRight(body, " \t\r\n"), []byte("="))
		body = rawControl.ReplaceAllFunc(body, func(c []byte) []byte { return fmt.Appendf(nil, "=%02X", c[0]) })
		// No line is too long for a buffer that holds them all. After a bad
		// line, a new reader goes on with the next.
		br := bufio.NewReaderSize(bytes.NewReader(body), max(len(body)+1, 4096))
		var out bytes.Buffer
		whole = true
		for {
			if _, err := out.ReadFrom(quotedprintable.NewReader(br)); err == nil {
				return out.Bytes(), whole
			}
			whole = false
		}
	}
	return decode(body, cte), true
}

// undecodable says that a charset's text cannot be decoded here.
func undecodable(label string) bool {
	_, name := charset.Lookup(label)
	return name == "replacement" || strings.Contains(strings.ReplaceAll(strings.ToLower(label), "-", ""), "utf7")
}

// leavesForeign is the elements an HTML parser puts outside an open svg or math.
var leavesForeign = func() map[string]bool {
	m := map[string]bool{}
	for _, name := range strings.Fields("b big blockquote body br center code dd div dl dt em embed " + //nolint:misspell // an HTML element
		"h1 h2 h3 h4 h5 h6 head hr i img li listing menu meta nobr ol p pre ruby s small span strong " +
		"strike sub sup table tt u ul var") {
		m[name] = true
	}
	return m
}()

// rawInHTML is the elements whose content HTML reads as text, and svg and math
// as markup.
var rawInHTML = map[string]bool{
	"iframe": true, "noembed": true, "noframes": true, "plaintext": true, "script": true,
	"style": true, "textarea": true, "title": true, "xmp": true,
}

// plainContent is content with no tag in it, up to and with the name of the end
// tag that follows.
var plainContent = regexp.MustCompile(`^(?:[^<]|<!--[^<]*-->|<!\[CDATA\[[^<]*\]\]>)*</([A-Za-z]+)[\t\n\f\r />]`)

// readsBothWays says that what follows the tag of a rawInHTML element reads the
// same as text and as markup: it closes with no tag in between, or no tag is left.
func readsBothWays(name, rest string) bool {
	// Nothing closes plaintext in HTML.
	if m := plainContent.FindStringSubmatchIndex(rest); m != nil && name != "plaintext" && strings.EqualFold(rest[m[2]:m[3]], name) {
		return true
	}
	return !strings.Contains(rest, "<")
}

// cdataReadsBothWays says the same of a comment that starts a CDATA section,
// which HTML ends at its first ">" and svg and math at "]]>". rest follows the
// comment. It looks no further than the next "<", so all looks stay linear.
func cdataReadsBothWays(comment []byte, rest string) bool {
	i := strings.IndexByte(rest, '<')
	return bytes.HasSuffix(comment, []byte("]]>")) || i < 0 || strings.Contains(rest[:i], "]]>")
}

// scan reads the tokens of one HTML document. It builds no tree, so it stays
// linear however the elements are nested.
//
// Without a tree it cannot tell for sure whether a place is inside svg or math.
// After one has started, it marks both lists as cut wherever the two readings
// could differ.
func (s *scanner) scan(doc string) {
	z := html.NewTokenizer(strings.NewReader(doc))
	inStyle := false
	foreign := 0 // svg and math elements open, inside which no element's text is raw
	s.sizes = s.sizes[:0]
	var sheet strings.Builder // what the open style element has held so far
	pos := 0                  // the end of the token in doc
	drawn := false            // an svg or math element has started
	unsure := func() { s.in.LinksCut, s.in.ImagesCut = true, true }
	looking := func() bool { return drawn && (!s.in.LinksCut || !s.in.ImagesCut) }
	for {
		tt := z.Next()
		pos += len(z.Raw())
		style := inStyle
		inStyle = false
		if style && tt != html.TextToken && tt != html.CommentToken {
			s.styleSheet(sheet.String())
			sheet.Reset()
		}
		switch tt {
		case html.ErrorToken:
			s.close(&s.a)
			s.close(&s.button)
			return
		case html.TextToken:
			text := string(z.Text())
			if style {
				sheet.WriteString(text)
				inStyle = true
			}
			for _, l := range []*openLink{s.a, s.button} {
				if l != nil && l.skipDepth == 0 && !s.zeroed() && !l.words.full() {
					l.words.text(text)
				}
			}
		case html.CommentToken:
			// In an svg style a CDATA section reads as a comment up to its first ">".
			// Letting the tokenizer read it whole would swallow HTML that follows.
			raw := z.Raw()
			cdata := bytes.HasPrefix(raw, []byte("<![CDATA["))
			if cdata && looking() && !cdataReadsBothWays(raw, doc[pos:]) {
				unsure()
			}
			if style {
				if cdata {
					sheet.Write(raw)
				}
				inStyle = true
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			switch {
			case tok.Data == "svg" || tok.Data == "math":
				if tt == html.StartTagToken {
					foreign++
					drawn = true
				}
			case rawInHTML[tok.Data]:
				if looking() && !readsBothWays(tok.Data, doc[pos:]) {
					unsure()
				}
			case leavesForeign[tok.Data]:
				foreign = 0
			}
			// Mail programs run no scripts and show what is in noscript.
			if tok.Data == "noscript" || foreign > 0 {
				z.NextIsNotRawText()
			}
			inStyle = tok.Data == "style"
			if tt == html.StartTagToken && !voidTags[tok.Data] {
				s.pushSize(tok)
			}
			s.start(tok)
		case html.EndTagToken:
			name, _ := z.TagName()
			if (string(name) == "svg" || string(name) == "math") && foreign > 0 {
				foreign--
			}
			s.popSize(string(name))
			s.end(string(name))
		}
	}
}

// zeroed, pushSize and popSize follow the font size as htmlToText does.
func (s *scanner) zeroed() bool { return len(s.sizes) > 0 && s.sizes[len(s.sizes)-1].zero }

func (s *scanner) pushSize(tok html.Token) {
	if n := len(s.sizes); n > 0 && s.sizes[n-1].name == tok.Data && closesSibling[tok.Data] {
		s.sizes = s.sizes[:n-1]
	}
	if len(s.sizes) < maxOpenSizes {
		set, zero := zeroFont(tok.Attr)
		if !set {
			zero = s.zeroed()
		}
		s.sizes = append(s.sizes, openSize{tok.Data, zero})
	}
}

func (s *scanner) popSize(name string) {
	for i := len(s.sizes) - 1; i >= 0; i-- {
		if s.sizes[i].name == name {
			s.sizes = s.sizes[:i]
			return
		}
	}
}

func (s *scanner) start(tok html.Token) {
	name := tok.Data
	s.readImages(name, tok.Attr)
	switch name {
	case "a":
		s.close(&s.a)
	case "button":
		s.close(&s.button)
	}
	void := voidTags[name] || tok.Type == html.SelfClosingTagToken
	for _, l := range []*openLink{s.a, s.button} {
		switch {
		case l == nil:
		case l.skipDepth > 0:
			if name == l.skipTag && !void {
				l.skipDepth++
			}
		case alwaysDropped[name] || isHidden(tok.Attr):
			if !void {
				l.skipTag, l.skipDepth = name, 1
			}
		default:
			if blockTags[name] > 0 {
				l.words.pendingSpace = true
			}
			if name == "img" && !l.images.full() {
				l.images.pendingSpace = true
				l.images.text(placeholder(attr(tok.Attr, "alt")))
			}
		}
	}
	switch name {
	case "a", "area":
		url, ok := lookup(tok.Attr, "href")
		if !ok {
			url, ok = lookup(tok.Attr, "xlink:href")
		}
		if !ok {
			return
		}
		if name == "area" {
			s.add(placeholder(attr(tok.Attr, "alt")), url)
		} else {
			s.a = s.open(url)
		}
	case "form":
		if url, ok := lookup(tok.Attr, "action"); ok {
			s.add("[form]", url)
		}
	case "button":
		if url, ok := lookup(tok.Attr, "formaction"); ok {
			s.button = s.open(url)
		}
	case "input":
		if url, ok := lookup(tok.Attr, "formaction"); ok {
			s.add(attr(tok.Attr, "value"), url)
		}
	case "base":
		if url, ok := lookup(tok.Attr, "href"); ok && !s.hasBase {
			s.hasBase = true
			if len(url) > maxAddress {
				url = cutBytes(url, maxAddress) + shortenedMark
			}
			s.in.Base = url
		}
	}
}

func (s *scanner) end(name string) {
	switch name {
	case "a":
		s.close(&s.a)
	case "button":
		s.close(&s.button)
	}
	for _, l := range []*openLink{s.a, s.button} {
		switch {
		case l == nil:
		case l.skipDepth > 0:
			if name == l.skipTag {
				l.skipDepth--
			}
		case blockTags[name] > 0:
			l.words.pendingSpace = true
		}
	}
}

// add lists a link and returns its index, or -1 when the list is full.
func (s *scanner) add(text, url string) int {
	if len(s.in.Links) == maxLinks {
		s.in.LinksCut = true
		return -1
	}
	l := Link{URL: url}
	if len(url) > maxAddress {
		l.URL, l.Cut, s.in.LinksCut = cutBytes(url, maxAddress), true, true
	}
	l.Text = linkText(fold(text))
	s.in.Links = append(s.in.Links, l)
	return len(s.in.Links) - 1
}

func (s *scanner) open(url string) *openLink {
	at := s.add("", url)
	if at < 0 {
		return nil
	}
	l := &openLink{at: at}
	l.words.max, l.images.max = maxLinkText+1, maxLinkText+1
	return l
}

func (s *scanner) close(slot **openLink) {
	l := *slot
	if l == nil {
		return
	}
	*slot = nil
	text := l.words.b.String()
	if text == "" {
		text = l.images.b.String()
	}
	s.in.Links[l.at].Text = linkText(text)
}

func linkText(text string) string {
	if utf8.RuneCountInString(text) <= maxLinkText {
		return text
	}
	return cutRunes(text, maxLinkText) + "…"
}

// fold makes an attribute's value read as text does: one line, nothing invisible.
func fold(v string) string {
	t := textWriter{}
	t.text(v)
	return t.b.String()
}

func placeholder(alt string) string {
	if alt = fold(alt); alt == "" {
		return "[image]"
	}
	return "[image: " + alt + "]"
}

func lookup(attrs []html.Attribute, key string) (string, bool) {
	for _, a := range attrs {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

func (s *scanner) readImages(name string, attrs []html.Attribute) {
	for _, a := range attrs {
		switch {
		case a.Key == "style":
			s.css(a.Val)
		case a.Key == "background",
			a.Key == "src" && (name == "img" || name == "source" || name == "image"),
			a.Key == "src" && name == "input" && strings.EqualFold(strings.TrimSpace(attr(attrs, "type")), "image"),
			a.Key == "poster" && name == "video",
			(a.Key == "href" || a.Key == "xlink:href") && name == "image":
			s.image(a.Val)
		case a.Key == "srcset" && (name == "img" || name == "source"):
			for _, u := range srcset(a.Val) {
				s.image(u)
			}
		}
	}
}

// srcset returns the addresses of a srcset value, leaving out their sizes.
func srcset(v string) []string {
	const space = " \t\n\f\r"
	var out []string
	for {
		v = strings.TrimLeft(v, space+",")
		if v == "" {
			return out
		}
		end := strings.IndexAny(v, space)
		if end < 0 {
			end = len(v)
		}
		url := v[:end]
		v = v[end:]
		if bare := strings.TrimRight(url, ","); bare != url {
			out = append(out, bare)
			continue
		}
		out = append(out, url)
		depth, i := 0, 0
		for ; i < len(v) && (v[i] != ',' || depth > 0); i++ {
			switch v[i] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		v = v[i:]
	}
}

var (
	// Every branch ends where the text does, so an unclosed one is consumed rather
	// than scanned again from each later position.
	// The first group is what is kept as it stands: strings, escapes and unquoted
	// addresses, in which nothing starts a comment or a rule.
	notImages = regexp.MustCompile(`(?is)("(?:\\.|[^"\\\n])*"?|'(?:\\.|[^'\\\n])*'?|\\.|url\(\s*(?:[^"'\s)][^)]*)?)` +
		`|/\*.*?(?:\*/|$)|@import\s*(?:url\([^)]*(?:\)|$)|"[^"]*"|'[^']*')?[^;{}]*;?|@font-face\s*\{[^}]*\}?`)
	cssURL    = regexp.MustCompile(`(?i)url\(\s*(?:"([^"]*)"|'([^']*)'|([^)"'\s]*))\s*\)`)
	urlScheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]*:`)
)

// styleSheet is css for the text of a style element, whose comments, imports and
// fonts hold no images.
func (s *scanner) styleSheet(text string) {
	s.css(notImages.ReplaceAllString(text, "$1"))
}

func (s *scanner) css(style string) {
	for _, m := range cssURL.FindAllStringSubmatch(style, -1) {
		s.image(m[1] + m[2] + m[3])
	}
}

// image notes the address when fetching it would reach another machine, or
// could once a base address completes it.
func (s *scanner) image(url string) {
	if url == "" || s.seen[url] {
		return
	}
	s.seen[url] = true
	plain := strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, url))
	switch {
	case strings.HasPrefix(plain, "http:"), strings.HasPrefix(plain, "https:"), strings.HasPrefix(plain, "//"):
		s.images = append(s.images, image{url: url})
	case plain != "" && !urlScheme.MatchString(plain):
		s.images = append(s.images, image{url: url, relative: true})
	}
}

// finish applies the caps on the lists' total size.
func (s *scanner) finish() {
	size := 0
	for i, l := range s.in.Links {
		if size += len(l.Text) + len(l.URL); size > maxLinksSize {
			s.in.Links, s.in.LinksCut = s.in.Links[:i], true
			break
		}
	}
	size = 0
	for _, img := range s.images {
		if img.relative && !s.hasBase {
			continue
		}
		url := img.url
		long := len(url) > maxAddress
		if long {
			url = cutBytes(url, maxAddress) + shortenedMark
		}
		if size += len(url); len(s.in.Images) == maxImages || size > maxImagesSize {
			s.in.ImagesCut = true
			return
		}
		s.in.Images = append(s.in.Images, url)
		s.in.ImagesCut = s.in.ImagesCut || long
	}
}
