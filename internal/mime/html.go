package mime

import (
	"io"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

var (
	hiddenStyle = regexp.MustCompile(`(?:^|;)(?:display:none|visibility:(?:hidden|collapse)|opacity:0(?:\.0+)?)(?:!important)?(?:;|$)`)
	zeroSize    = regexp.MustCompile(`(?:^|;)(?:width|height|max-width|max-height):0(?:px|pt|em|rem|%)?(?:!important)?(?:;|$)`)
	fontSize    = regexp.MustCompile(`(?:^|;)font-size:([^;]*)`)
	zeroLength  = regexp.MustCompile(`^(?:0+(?:\.0*)?|\.0+)(?:px|pt|em|rem|%)?(?:!important)?$`)
)

var alwaysDropped = map[string]bool{
	"script": true, "style": true, "head": true, "template": true,
	"noscript": true, "svg": true, "math": true, "iframe": true, "object": true,
}

var blockTags = map[string]int{
	"p": 2, "h1": 2, "h2": 2, "h3": 2, "h4": 2, "h5": 2, "h6": 2,
	"ul": 2, "ol": 2, "table": 2, "blockquote": 2, "pre": 2,
	"div": 1, "br": 1, "li": 1, "tr": 1, "hr": 1, "section": 1, "article": 1,
	"header": 1, "footer": 1, "nav": 1, "aside": 1, "dd": 1, "dt": 1, "dl": 1,
	"form": 1, "fieldset": 1, "main": 1, "address": 1, "figure": 1, "figcaption": 1,
}

var voidTags = map[string]bool{
	"br": true, "hr": true, "img": true, "input": true, "meta": true,
	"link": true, "area": true, "base": true, "col": true, "embed": true,
	"source": true, "track": true, "wbr": true,
}

const (
	maxOpenLinks    = 32
	maxLinkCheckLen = 4 << 10
	maxOpenSizes    = 256
)

// HTMLToText returns the visible text of an HTML document, at most max
// characters. Content a reader would not see (scripts, hidden elements) is
// dropped; links read "text (url)".
func HTMLToText(r io.Reader, max int) string {
	s, _ := htmlToText(r, max)
	return s
}

func compactStyle(attrs []html.Attribute) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, attr(attrs, "style"))
}

// zeroFont reports whether the element sets its font size, and whether it sets it to zero.
func zeroFont(attrs []html.Attribute) (set, zero bool) {
	m := fontSize.FindAllStringSubmatch(compactStyle(attrs), -1)
	if len(m) == 0 {
		return false, false
	}
	return true, zeroLength.MatchString(m[len(m)-1][1])
}

func isHidden(attrs []html.Attribute) bool {
	for _, a := range attrs {
		switch a.Key {
		case "hidden":
			return true
		case "aria-hidden":
			if strings.EqualFold(strings.TrimSpace(a.Val), "true") {
				return true
			}
		case "style":
			st := compactStyle([]html.Attribute{a})
			if hiddenStyle.MatchString(st) {
				return true
			}
			if strings.Contains(st, "overflow:hidden") && zeroSize.MatchString(st) {
				return true
			}
		}
	}
	return false
}

func attr(attrs []html.Attribute, key string) string {
	for _, a := range attrs {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

type textWriter struct {
	b            strings.Builder
	pendingNL    int
	pendingSpace bool
	max          int
}

func (t *textWriter) full() bool { return t.b.Len() >= t.max*4 }

func (t *textWriter) newlines(n int) {
	if n > t.pendingNL {
		t.pendingNL = n
	}
}

func (t *textWriter) text(s string) {
	for _, r := range s {
		if invisible(r) {
			continue
		}
		if unicode.IsSpace(r) || r == '\u00A0' {
			t.pendingSpace = true
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if t.b.Len() > 0 {
			switch {
			case t.pendingNL > 0:
				t.b.WriteString(strings.Repeat("\n", t.pendingNL))
			case t.pendingSpace:
				t.b.WriteByte(' ')
			}
		}
		t.pendingNL, t.pendingSpace = 0, false
		t.b.WriteRune(r)
	}
}

type openSize struct {
	name string
	zero bool
}

// closesSibling holds the elements a start tag of the same name closes when left open.
var closesSibling = map[string]bool{"p": true, "li": true, "td": true, "th": true, "tr": true, "dt": true, "dd": true, "option": true}

func htmlToText(r io.Reader, max int) (string, bool) {
	tz := html.NewTokenizer(r)
	t := &textWriter{max: max}
	var (
		skipTag   string
		skipDepth int
		links     []string // href of each open <a>, "" when none worth showing
		linkStart []int
		overflow  int // open <a> beyond maxOpenLinks, not tracked
		// Font size inherits, and layouts zero it on a container whose children set their own,
		// so it hides text only where no closer element sets a size.
		sizes []openSize
	)
	zeroed := func() bool { return len(sizes) > 0 && sizes[len(sizes)-1].zero }
loop:
	for !t.full() {
		switch tz.Next() {
		case html.ErrorToken:
			break loop
		case html.TextToken:
			if skipDepth == 0 && !zeroed() {
				t.text(string(tz.Text()))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := tz.Token()
			name := tok.Data
			selfClosing := tok.Type == html.SelfClosingTagToken || voidTags[name]
			if skipDepth > 0 {
				if name == skipTag && !selfClosing {
					skipDepth++
				}
				continue
			}
			if alwaysDropped[name] || isHidden(tok.Attr) {
				if !selfClosing {
					skipTag, skipDepth = name, 1
				}
				continue
			}
			if n := blockTags[name]; n > 0 {
				t.newlines(n)
			}
			if !selfClosing {
				if len(sizes) > 0 && sizes[len(sizes)-1].name == name && closesSibling[name] {
					sizes = sizes[:len(sizes)-1]
				}
				if len(sizes) < maxOpenSizes {
					set, zero := zeroFont(tok.Attr)
					if !set {
						zero = zeroed()
					}
					sizes = append(sizes, openSize{name, zero})
				}
			}
			if name == "a" && !selfClosing {
				if len(links) >= maxOpenLinks {
					overflow++
				} else {
					links = append(links, linkTarget(attr(tok.Attr, "href")))
					linkStart = append(linkStart, t.b.Len())
				}
			}
		case html.EndTagToken:
			name := tz.Token().Data
			if skipDepth > 0 {
				if name == skipTag {
					skipDepth--
				}
				continue
			}
			for i := len(sizes) - 1; i >= 0; i-- {
				if sizes[i].name == name {
					sizes = sizes[:i]
					break
				}
			}
			if n := blockTags[name]; n > 0 {
				t.newlines(n)
			}
			if name == "a" && overflow > 0 {
				overflow--
			} else if name == "a" && len(links) > 0 {
				href, start := links[len(links)-1], linkStart[len(linkStart)-1]
				links, linkStart = links[:len(links)-1], linkStart[:len(linkStart)-1]
				shown := t.b.String()[start:]
				if href != "" && len(shown) <= maxLinkCheckLen && strings.TrimSpace(shown) != "" && !strings.Contains(shown, href) {
					t.pendingSpace = true
					t.text("(" + href + ")")
				}
			}
		}
	}
	out := strings.TrimSpace(t.b.String())
	if utf8.RuneCountInString(out) > max {
		return cutRunes(out, max), true
	}
	return out, t.full()
}

// linkTarget returns the href when it is a web or mail link, else "".
func linkTarget(href string) string {
	href = strings.TrimSpace(href)
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "mailto":
		return href
	}
	return ""
}
