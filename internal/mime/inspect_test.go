package mime

import (
	"encoding/base64"
	"fmt"
	"mime/quotedprintable"
	"slices"
	"strings"
	"testing"
	"time"
)

func htmlMail(html string) []byte {
	return []byte("Subject: x\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + html)
}

func quoted(s string) string {
	var b strings.Builder
	w := quotedprintable.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}

func TestInspectListsEveryHeaderLineInOrder(t *testing.T) {
	raw := "From sender@example.com Tue Mar 10 12:00:00 2026\r\n" +
		"Return-Path: <bounce@example.net>\r\n" +
		"Received: from a.example.net (203.0.113.5)\r\n\tby mx.example.com; Tue, 10 Mar 2026 12:00:00 +0000\r\n" +
		"Subject: =?utf-8?q?Caf=C3=A9?=\r\n" +
		"Received: from b.example.org (198.51.100.7) by a.example.net\r\n" +
		"X-Raw: \xff\r\n" +
		"Empty:\r\n" +
		"\r\nReceived: this is the body\r\n"
	got := Inspect([]byte(raw))
	want := []HeaderLine{
		{Value: "From sender@example.com Tue Mar 10 12:00:00 2026"},
		{Name: "Return-Path", Value: "<bounce@example.net>"},
		{Name: "Received", Value: "from a.example.net (203.0.113.5)\tby mx.example.com; Tue, 10 Mar 2026 12:00:00 +0000"},
		{Name: "Subject", Value: "=?utf-8?q?Caf=C3=A9?="},
		{Name: "Received", Value: "from b.example.org (198.51.100.7) by a.example.net"},
		{Name: "X-Raw", Value: "\uFFFD"},
		{Name: "Empty"},
	}
	if !slices.Equal(got.Headers, want) || got.HeadersCut {
		t.Errorf("headers = %+v, cut %v", got.Headers, got.HeadersCut)
	}
}

func TestInspectFindsTheHiddenButtonOfTheHTMLPart(t *testing.T) {
	html := `<p>Hello</p><a href="https://example.net/r?c=1001&amp;u=2"><span>Verify</span>
	<div>now</div><span style="display:none">junk</span></a>
	<div style="display:none"><a href="https://example.net/unseen">Unseen</a></div>
	<a href="">Empty</a><a name="here">no address</a>
	<!--[if mso]><a href="https://example.net/outlook">x</a><![endif]-->`
	raw := "Content-Type: multipart/alternative; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nNothing to see.\r\n" +
		"--b\r\nContent-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\nContent-Disposition: inline; filename=body.html\r\n\r\n" +
		quoted(html) + "\r\n--b--\r\n"
	got := Inspect([]byte(raw))
	want := []Link{
		{Text: "Verify now", URL: "https://example.net/r?c=1001&u=2"},
		{Text: "Unseen", URL: "https://example.net/unseen"},
		{Text: "Empty", URL: ""},
	}
	if !slices.Equal(got.Links, want) || got.LinksCut {
		t.Errorf("links = %+v, cut %v", got.Links, got.LinksCut)
	}
}

func TestInspectNamesLinksThatAreNotPlainAnchors(t *testing.T) {
	got := Inspect(htmlMail(`<a href="https://example.com/logo"><img src="https://img.example.com/logo.png" alt="Logo"></a>
<a xlink:href="https://example.com/bare"><img src="cid:part1"></a>
<noscript><a href="https://example.com/noscript">Old client</a></noscript>
<map><area href="https://example.com/area" alt="Pay"></map>
<form action="https://example.com/form"><input type="submit" formaction="https://example.com/input" value="Send">
<button formaction="https://example.com/button">Go</button></form>
<a href="javascript:alert(1)">first <a href=" https://example.com/unclosed ">second`))
	want := []Link{
		{Text: "[image: Logo]", URL: "https://example.com/logo"},
		{Text: "[image]", URL: "https://example.com/bare"},
		{Text: "Old client", URL: "https://example.com/noscript"},
		{Text: "[image: Pay]", URL: "https://example.com/area"},
		{Text: "[form]", URL: "https://example.com/form"},
		{Text: "Send", URL: "https://example.com/input"},
		{Text: "Go", URL: "https://example.com/button"},
		{Text: "first", URL: "javascript:alert(1)"},
		{Text: "second", URL: " https://example.com/unclosed "},
	}
	if !slices.Equal(got.Links, want) {
		t.Errorf("links = %+v", got.Links)
	}
}

func TestInspectLeavesZeroSizeWordsOutOfALinksText(t *testing.T) {
	const url = "https://example.com/one"
	for name, c := range map[string]struct{ html, text string }{
		"filler inside a word": {
			`<a href="` + url + `">CL<span style="font-size:0">xx</span>AIM <b>NOW</b></a>`, "CLAIM NOW"},
		"a zeroed wrapper whose child sets a size": {
			`<div style="font-size:0"><a href="` + url + `">no<span style="font-size:14px">Open <i>here</i></span>no</a></div>`, "Open here"},
		"a link with no other text": {
			`<a href="` + url + `" style="font-size: 0px">unseen</a>`, ""},
		"past a zeroed element": {
			`<p style="font-size:0">gap<p><a href="` + url + `"><span style="font-size:0">x</span>Pay</a>`, "Pay"},
	} {
		got := Inspect(htmlMail(c.html))
		if want := []Link{{Text: c.text, URL: url}}; !slices.Equal(got.Links, want) {
			t.Errorf("%s: links = %+v", name, got.Links)
		}
	}
}

func TestInspectListsRemoteImagesHiddenOnesIncluded(t *testing.T) {
	got := Inspect(htmlMail(`<style>@import url("https://fonts.example.com/a;b.css");
@font-face { src: url(https://fonts.example.com/f.woff) }
.x { background: URL( 'https://img.example.com/css.png' ) }</style>
<img src="https://img.example.com/t.gif" width="0" style="display:none">
<img src="https://img.example.com/t.gif"><img src="cid:abc"><img src="data:image/png;base64,AA==">
<img srcset="//img.example.com/a.png 1x, https://img.example.com/b.png 2x" src="logo.png">
<picture><source srcset="https://img.example.com/s.webp"></picture>
<table background="HTTP://img.example.com/bg.png"><tr><td style="background-image:url(&quot;https://img.example.com/td.png&quot;)"></td></tr></table>
<video poster="https://img.example.com/poster.jpg"></video><input type="IMAGE" src="https://img.example.com/input.png">
<svg><image xlink:href="https://img.example.com/svg.png"/></svg>`))
	var want []string
	for _, p := range []string{"css.png", "t.gif"} {
		want = append(want, "https://img.example.com/"+p)
	}
	want = append(want, "//img.example.com/a.png", "https://img.example.com/b.png", "https://img.example.com/s.webp",
		"HTTP://img.example.com/bg.png", "https://img.example.com/td.png", "https://img.example.com/poster.jpg",
		"https://img.example.com/input.png", "https://img.example.com/svg.png")
	if !slices.Equal(got.Images, want) || got.ImagesCut {
		t.Errorf("images = %q, cut %v", got.Images, got.ImagesCut)
	}
}

func TestInspectReadsAStyleBlockWithItsCommentsLeftOut(t *testing.T) {
	const image = "https://img.example.com/a/*b.png"
	const rule = `.x{background:url(` + image + `)}`
	for name, style := range map[string]string{
		"the start of an import in a comment": `/* @import url( */ ` + rule,
		"the start of a font in a comment":    `/* @font-face { */ ` + rule,
		"an import in a string":               `.a::after{content:"@import url("} ` + rule,
		"a comment's start in a string":       `.a::after{content:"/*"} ` + rule,
		"a comment that is never closed":      rule + ` /* url(https://img.example.com/commented.png)`,
		"a quoted address":                    `.x{background:url("` + image + `")} /* */`,
	} {
		if got := Inspect(htmlMail("<style>" + style + "</style>")); !slices.Equal(got.Images, []string{image}) {
			t.Errorf("%s: images = %q", name, got.Images)
		}
	}
}

func TestInspectGivesTheBaseAddressAndCountsRelativeImagesAsRemote(t *testing.T) {
	got := Inspect(htmlMail(`<img src="logo.png"><base href="https://example.net/a/"><base href="https://example.org/"><a href="go">Go</a><img src="cid:x">`))
	if got.Base != "https://example.net/a/" || !slices.Equal(got.Images, []string{"logo.png"}) || got.Links[0].URL != "go" {
		t.Errorf("base = %q, images = %q, links = %+v", got.Base, got.Images, got.Links)
	}
}

func TestInspectLeavesOutAttachedFilesAndAttachedMail(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/html\r\n\r\n<a href=\"https://example.com/body\">b</a>\r\n" +
		"--b\r\nContent-Type: text/html\r\nContent-Disposition: attachment; filename=a.html\r\n\r\n<a href=\"https://example.com/file\">f</a>\r\n" +
		"--b\r\nContent-Type: message/rfc822\r\n\r\nContent-Type: text/html\r\n\r\n<a href=\"https://example.com/inner\">i</a>\r\n" +
		"--b--\r\n"
	got := Inspect([]byte(raw))
	if len(got.Links) != 1 || got.Links[0].URL != "https://example.com/body" || got.LinksCut {
		t.Errorf("links = %+v, cut %v", got.Links, got.LinksCut)
	}
	// The mail attached is not looked into, and that is said.
	if got.Attached != 1 {
		t.Errorf("attached mails = %d", got.Attached)
	}
	if got = Inspect([]byte("Content-Type: message/global\r\n\r\nSubject: x\r\n")); got.Attached != 1 || got.LinksCut {
		t.Errorf("a whole body that is a mail: %d, cut %v", got.Attached, got.LinksCut)
	}
}

func TestInspectCountsAMailAttachedAsAFile(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=Old.EML\r\n\r\nSubject: x\r\n" +
		"--b\r\nContent-Type: text/plain; name=two.eml\r\n\r\nSubject: y\r\n" +
		"--b\r\nContent-Type: message/rfc822\r\nContent-Disposition: attachment; filename=three.eml\r\n\r\nSubject: z\r\n" +
		"--b\r\nContent-Type: message/global; name=four.eml\r\n\r\nSubject: z\r\n" +
		"--b\r\nContent-Type: text/html; name=body.eml\r\n\r\n<p>read as the body</p>\r\n" +
		"--b--\r\n"
	if got := Inspect([]byte(raw)); got.Attached != 4 {
		t.Errorf("attached mails = %d, want 4", got.Attached)
	}
}

func TestInspectCutsHeadersByWholeEntriesAndMarksALongValue(t *testing.T) {
	got := Inspect([]byte("A: " + strings.Repeat("é", maxHeaderValue) + "\r\n\r\n"))
	if h := got.Headers[0]; !h.Cut || !got.HeadersCut || len(h.Value) > maxHeaderValue || !strings.HasSuffix(h.Value, "é") {
		t.Errorf("long value: %d bytes, cut %v %v", len(h.Value), h.Cut, got.HeadersCut)
	}
	got = Inspect([]byte(strings.Repeat("A: b\r\n", maxHeaders+1)))
	if len(got.Headers) != maxHeaders || !got.HeadersCut {
		t.Errorf("many: %d entries, cut %v", len(got.Headers), got.HeadersCut)
	}
	line := "A: " + strings.Repeat("x", 10_000) + "\r\n"
	got = Inspect([]byte(strings.Repeat(line, 20)))
	if len(got.Headers) != maxHeadersSize/10_001 || !got.HeadersCut || got.Headers[0].Cut {
		t.Errorf("big: %d entries, cut %v", len(got.Headers), got.HeadersCut)
	}
}

func TestInspectCutsLinksByWholeEntriesAndMarksALongOne(t *testing.T) {
	long := "https://example.com/" + strings.Repeat("é", maxAddress)
	got := Inspect(htmlMail(`<a href="` + long + `">x</a><base href="` + long + `">`))
	if l := got.Links[0]; !l.Cut || !got.LinksCut || len(l.URL) > maxAddress || !strings.HasPrefix(long, l.URL) {
		t.Errorf("long address: %d bytes, cut %v %v", len(l.URL), l.Cut, got.LinksCut)
	}
	if !strings.HasSuffix(got.Base, shortenedMark) || len(got.Base) > maxAddress+len(shortenedMark) {
		t.Errorf("base of %d bytes", len(got.Base))
	}
	got = Inspect(htmlMail(`<a href="https://example.com/">` + strings.Repeat("é", maxLinkText+1) + `</a>`))
	if l := got.Links[0]; l.Cut || got.LinksCut || l.Text != strings.Repeat("é", maxLinkText)+"…" {
		t.Errorf("long text: %q, cut %v %v", l.Text, l.Cut, got.LinksCut)
	}
	got = Inspect(htmlMail(strings.Repeat(`<a href="https://example.com/">x</a>`, maxLinks+1)))
	if len(got.Links) != maxLinks || !got.LinksCut {
		t.Errorf("many: %d links, cut %v", len(got.Links), got.LinksCut)
	}
	one := "https://example.com/" + strings.Repeat("x", 4000)
	got = Inspect(htmlMail(strings.Repeat(`<a href="`+one+`">x</a>`, 40)))
	if len(got.Links) != maxLinksSize/(len(one)+1) || !got.LinksCut || got.Links[0].Cut {
		t.Errorf("big: %d links, cut %v", len(got.Links), got.LinksCut)
	}
}

func TestInspectCutsImagesByWholeEntriesAndMarksALongOne(t *testing.T) {
	img := func(n, pad int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, `<img src="https://img.example.com/%d/%s">`, i, strings.Repeat("x", pad))
		}
		return b.String()
	}
	got := Inspect(htmlMail(img(1, maxAddress)))
	if !got.ImagesCut || !strings.HasSuffix(got.Images[0], shortenedMark) || got.LinksCut {
		t.Errorf("long: %d bytes, cut %v", len(got.Images[0]), got.ImagesCut)
	}
	if got = Inspect(htmlMail(img(maxImages+1, 0))); len(got.Images) != maxImages || !got.ImagesCut {
		t.Errorf("many: %d images, cut %v", len(got.Images), got.ImagesCut)
	}
	if got = Inspect(htmlMail(img(40, 4000))); len(got.Images) >= 20 || !got.ImagesCut || strings.HasSuffix(got.Images[0], shortenedMark) {
		t.Errorf("big: %d images, cut %v", len(got.Images), got.ImagesCut)
	}
}

func TestLinksNotShownCountsAShortenedAddressAndEachOtherOnce(t *testing.T) {
	in := Inspection{Links: []Link{
		{URL: "https://example.com/a"}, {URL: " https://example.com/a"}, {URL: "https://example.com/b"},
		{URL: "https://example.com/long", Cut: true},
	}}
	if got := in.LinksNotShown("see https://example.com/b and https://example.com/long"); got != 2 {
		t.Errorf("got %d, want 2", got)
	}
}

func TestInspectReadsPastAMalformedHeaderLine(t *testing.T) {
	const html = `<a href="https://example.net/r?c=1001">Verify</a><img src="https://img.example.com/t.gif">`
	part := "Content-Type: text/html\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" + quoted(html)
	for name, raw := range map[string]string{
		"a line with no colon": "Subject: x\r\nnot a header\r\n" + part,
		"an mbox From line":    "From sender@example.com Tue Mar 10 12:00:00 2026\r\n" + part,
		"an indented line":     " indented\r\n" + part,
		"inside a part": "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nnot a header\r\n" + part +
			"\r\n--b--\r\n",
		"before the boundary": "not a header\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n" + part + "\r\n--b--\r\n",
	} {
		got := Inspect([]byte(raw))
		want := []Link{{Text: "Verify", URL: "https://example.net/r?c=1001"}}
		if !slices.Equal(got.Links, want) || !slices.Equal(got.Images, []string{"https://img.example.com/t.gif"}) || got.LinksCut || got.ImagesCut {
			t.Errorf("%s: links = %+v, images = %q, cut %v %v", name, got.Links, got.Images, got.LinksCut, got.ImagesCut)
		}
	}
}

func TestInspectListsLinksOfHTMLThatStartsWithoutAnEmptyLine(t *testing.T) {
	const (
		one  = `<a href="https://example.com/one">one</a>`
		two  = `<a href="https://example.com/two">two</a>`
		head = "Content-Type: text/html\r\nContent-Transfer-Encoding: 7bit\r\n"
	)
	for name, raw := range map[string]string{
		"a tag":                     head + "<font>" + one + "\r\n\r\n" + two,
		"behind a junk line":        "not a header\r\n" + head + "<!DOCTYPE html>" + one + "\r\n\r\n" + two,
		"in a part":                 "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n" + head + one + "\r\nPrice: 5\r\n\r\n" + two + "\r\n--b--\r\n",
		"no empty line at all":      head + "<font>\r\n" + one + "\r\nNote: hurry\r\n" + two,
		"indented":                  head + "  " + one + "\r\n" + two,
		"text then a tag":           head + "Dear friend\r\n" + one + "\r\nPrice: 5\r\n\r\n" + two,
		"an empty line of its kind": "Content-Type: text/html\n\r\n" + one + "\nPrice: 5\n\n" + two,
		"junk before an encoded body": "Content-Type: text/html\r\nContent-Transfer-Encoding: base64\r\nnot a header\r\nnor this\r\n\r\n" +
			base64.StdEncoding.EncodeToString([]byte(one+two)),
	} {
		got := Inspect([]byte(raw))
		want := []Link{{Text: "one", URL: "https://example.com/one"}, {Text: "two", URL: "https://example.com/two"}}
		if !slices.Equal(got.Links, want) || got.LinksCut {
			t.Errorf("%s: links = %+v, cut %v", name, got.Links, got.LinksCut)
		}
	}
}

func TestInspectSaysWhenAHeaderLineItSkippedHoldsALink(t *testing.T) {
	for name, raw := range map[string]string{
		"read past": "<a href=\"https://example.com/lost\">x</a>\r\nContent-Type: text/html\r\n\r\n<p>x</p>",
		"before an encoded body": "Content-Type: text/html\r\nContent-Transfer-Encoding: base64\r\n<x>\r\n\r\n" +
			base64.StdEncoding.EncodeToString([]byte(`<a href="https://example.com/lost">x</a>`)),
	} {
		if got := Inspect([]byte(raw)); !got.LinksCut {
			t.Errorf("%s: links = %+v without a mark", name, got.Links)
		}
	}
}

func TestInspectReadsAnUnknownEncodingAsItStands(t *testing.T) {
	for _, cte := range []string{"8bit+", "X-Vendor", "quoted-printable;"} {
		got := Inspect([]byte("Content-Type: text/html\r\nContent-Transfer-Encoding: " + cte + "\r\n\r\n<a href=\"https://example.com/\">x\x00</a>"))
		if len(got.Links) != 1 || got.LinksCut || got.ImagesCut {
			t.Errorf("%s: links = %+v, cut %v %v", cte, got.Links, got.LinksCut, got.ImagesCut)
		}
	}
}

func TestInspectSaysWhenItCannotReadTheStructure(t *testing.T) {
	const html = "Content-Type: text/html\r\n\r\n<a href=\"https://example.com/\">x</a>"
	for name, raw := range map[string]string{
		"a boundary that is nowhere": "Content-Type: multipart/mixed; boundary=other\r\n\r\n--b\r\n" + html + "\r\n--b--\r\n",
		"no boundary":                "Content-Type: multipart/mixed\r\n\r\n--b\r\n" + html + "\r\n--b--\r\n",
		"a boundary lost to junk":    "Content-Type: multipart/mixed; boundary=b; junk\r\n\r\n--b\r\n" + html + "\r\n--b--\r\n",
		"an unknown encoding":        "Content-Type: text/html\r\nContent-Transfer-Encoding: x-packed\r\n\r\nPGEgaHJlZj0ieCI+",
		"an unreadable charset":      "Content-Type: text/html\r\n\r\n<\x00a\x00 \x00h\x00r\x00e\x00f\x00=\x00x\x00>\x00",
		"a part's headers over the limit": "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nA: " +
			strings.Repeat("x", DefaultLimits().MaxHeaderBytes) + "\r\n" + html + "\r\n--b--\r\n",
	} {
		if got := Inspect([]byte(raw)); !got.LinksCut || !got.ImagesCut {
			t.Errorf("%s: links = %+v, cut %v %v", name, got.Links, got.LinksCut, got.ImagesCut)
		}
	}
}

func TestInspectSaysWhenItDidNotReadAllTheHTML(t *testing.T) {
	link := `<a href="https://example.com/">x</a>`
	big := Inspect(htmlMail(strings.Repeat("<div>", maxHTMLBytes/5) + link))
	if len(big.Links) != 0 || !big.LinksCut || !big.ImagesCut {
		t.Errorf("large: %d links, cut %v %v", len(big.Links), big.LinksCut, big.ImagesCut)
	}
	deep := Inspect(htmlMail(strings.Repeat("<div>", 200_000) + link))
	if len(deep.Links) != 1 || deep.LinksCut {
		t.Errorf("deep: %d links, cut %v", len(deep.Links), deep.LinksCut)
	}
	nestedParts := []byte(nested(12, "Content-Type: text/html\n\n"+link))
	if got := Inspect(nestedParts); !got.LinksCut || !got.ImagesCut {
		t.Errorf("too many levels: cut %v %v", got.LinksCut, got.ImagesCut)
	}
	padded := []byte("A: " + strings.Repeat("x", DefaultLimits().MaxHeaderBytes) + "\r\nContent-Type: text/html\r\n\r\n" + link)
	if got := Inspect(padded); !got.LinksCut {
		t.Error("a header block over the limit is not said")
	}
}

func TestInspectReadsAStyleBlockOfUnclosedImportsInLinearTime(t *testing.T) {
	start := time.Now()
	Inspect(htmlMail("<style>" + strings.Repeat("@import url(;", 10_000) + "</style>"))
	Inspect(htmlMail("<style>" + strings.Repeat(`/* "`, 30_000) + "</style>"))
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestInspectComparesRepeatedHeadersInLinearTime(t *testing.T) {
	long := "Content-Type: text/html"
	for i := range 11_500 {
		long += fmt.Sprintf("; p%d=a", i)
	}
	raw := long + "\r\n" + strings.Repeat("Content-Type: text/html\r\n", 5000) + "\r\nhello"
	if len(raw) > DefaultLimits().MaxHeaderBytes {
		t.Fatalf("%d bytes of headers are over the limit and would be cut", len(raw))
	}
	start := time.Now()
	Inspect([]byte(raw))
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v", d)
	}
}

func urls(in Inspection) string {
	var out []string
	for _, l := range in.Links {
		out = append(out, l.URL)
	}
	return strings.Join(out, " ")
}

func TestInspectReadsHTMLTheStrictDecodersGiveUpOn(t *testing.T) {
	const (
		one  = `<a href="https://example.com/one">one</a>`
		two  = `<a href="https://example.com/two">two</a>`
		both = "https://example.com/one https://example.com/two"
	)
	b64 := base64.StdEncoding.EncodeToString
	padded := func(s string) string {
		return b64([]byte(s + strings.Repeat(" ", (4-len(s)%3)%3))) // ends in "=="
	}
	for name, c := range map[string]struct {
		header, body string
		cut          bool
	}{
		"a raw control character":  {"quoted-printable", "<p>\x01\x0c\x7f</p>\r\n" + quoted(one+two), false},
		"a line too long":          {"quoted-printable", strings.Repeat("x ", 4000) + one + "\r\n" + two, false},
		"a lone = at the end":      {"quoted-printable", quoted(one+two) + "\r\n=", false},
		"past a bad line":          {"quoted-printable", "x=\ry\r\n" + quoted(one+two), true},
		"base64 in padded pieces":  {"base64", padded(one) + "\r\n" + b64([]byte(two)), false},
		"base64 padded at its end": {"base64", padded(one+two) + "\r\n", false},
		"charset iso-2022-kr":      {"7bit; charset=iso-2022-kr", one + two, true},
		"charset hz-gb-2312":       {"7bit; charset=hz-gb-2312", one + two, true},
		"charset utf-7":            {"7bit; charset=UTF-7", one + two, true},
	} {
		cte, charset, _ := strings.Cut(c.header, "; ")
		got := Inspect([]byte("Content-Type: text/html; " + charset + "\r\nContent-Transfer-Encoding: " + cte + "\r\n\r\n" + c.body))
		if urls(got) != both || got.LinksCut != c.cut || got.ImagesCut != c.cut {
			t.Errorf("%s: links %q, cut %v %v", name, urls(got), got.LinksCut, got.ImagesCut)
		}
	}
}

func TestInspectSaysWhenHeadersDisagreeAboutTheBody(t *testing.T) {
	const link = `<a href="https://example.com/one">one</a>`
	const html = "Content-Type: text/html\r\n"
	const b64 = "Content-Transfer-Encoding: base64\r\n"
	for name, c := range map[string]struct {
		headers string
		listed  bool
		cut     bool
	}{
		"plain then html":          {"Content-Type: text/plain\r\n" + html, true, true},
		"html then plain":          {html + "Content-Type: text/plain\r\n", true, true},
		"two encodings":            {html + "Content-Transfer-Encoding: 7bit\r\n" + b64, true, true},
		"two dispositions":         {html + "Content-Disposition: inline\r\nContent-Disposition: attachment\r\n", true, true},
		"no semicolon":             {"Content-Type: text/html charset=utf-8\r\n", true, true},
		"the same twice":           {html + "Content-Type: TEXT/HTML\r\nContent-Transfer-Encoding: 7bit\r\nContent-Transfer-Encoding: 7BIT\r\n", true, false},
		"two identity encodings":   {html + "Content-Transfer-Encoding: 7bit\r\nContent-Transfer-Encoding: 8bit\r\n", true, false},
		"two file names":           {html + "Content-Disposition: inline; filename=a\r\nContent-Disposition: inline; filename=b\r\n", true, false},
		"no HTML to disagree over": {"Content-Type: text/plain\r\nContent-Type: image/png\r\n" + b64 + "Content-Transfer-Encoding: 7bit\r\n", false, false},
	} {
		got := Inspect([]byte(c.headers + "\r\n" + link))
		if (len(got.Links) == 1) != c.listed || got.LinksCut != c.cut || got.ImagesCut != c.cut {
			t.Errorf("%s: links %q, cut %v %v", name, urls(got), got.LinksCut, got.ImagesCut)
		}
	}
}

func TestInspectListsWhatAnSVGOrMathStyleDoesNotHide(t *testing.T) {
	const link = `<a href="https://example.com/one">one</a>`
	const image = "https://img.example.com/a.png"
	for name, html := range map[string]string{
		"svg":                             `<svg><style><p>` + link + `<img src="` + image + `">`,
		"math":                            `<math><style><p>` + link + `<img src="` + image + `">`,
		"CDATA in an svg style":           link + `<svg><style><![CDATA[.a{background:url(` + image + `)}]]></style></svg>`,
		"CDATA past a > and a line break": link + "<svg><style>\n<![CDATA[g>.a{background:url(" + image + ")}]]></style></svg>",
		"HTML style inside an svg":        `<svg><foreignObject><section><style><![CDATA[</style>` + link + `<img src="` + image + `">`,
		"a style once the svg is left":    `<svg><p>` + link + `<style><!-- .a{background:url(` + image + `)} --></style>`,
		"a style after a closed svg":      `<svg><g></g></svg>` + link + `<style><!-- .a{background:url(` + image + `)} --></style>`,
		"a style after a self-closed svg": `<svg/>` + link + `<style><!-- .a{background:url(` + image + `)} --></style>`,
		"CDATA in HTML inside an svg":     `<svg><foreignObject><![CDATA[x>` + link + `<img src="` + image + `">`,
	} {
		got := Inspect(htmlMail(html))
		if urls(got) != "https://example.com/one" || !slices.Equal(got.Images, []string{image}) {
			t.Errorf("%s: links %q, images %q", name, urls(got), got.Images)
		}
	}
}

func TestInspectListsOrMarksALinkAnSVGOrMathLeavesInDoubt(t *testing.T) {
	const link = `<a href="https://example.com/one">one</a>`
	for name, html := range map[string]string{
		"a style in HTML inside an svg":        `<svg><foreignObject><style><!--</style>` + link,
		"a style after an outer end tag":       `<div><svg></div><style><!--</style>` + link,
		"a style back in an svg":               `<svg><foreignObject><p></p></foreignObject><style>` + link,
		"plaintext back in an svg":             `<svg><foreignObject><p></p></foreignObject><plaintext></plaintext>` + link,
		"a CDATA section that holds a comment": `<svg><![CDATA[><!--]]></svg>` + link,
	} {
		got := Inspect(htmlMail(html))
		if urls(got) != "https://example.com/one" && (!got.LinksCut || !got.ImagesCut) {
			t.Errorf("%s: links %q, cut %v %v", name, urls(got), got.LinksCut, got.ImagesCut)
		}
	}
}

func TestInspectDoesNotMarkAnOrdinarySVG(t *testing.T) {
	const link = `<a href="https://example.com/one">one</a>`
	for name, html := range map[string]string{
		"a title and a style":           `<svg><title>Logo &amp; name</title><style>.a > b{fill:red}</style><path/></svg>` + link,
		"a style in a comment":          `<svg><style><!-- .a{fill:red} --></STYLE ></svg>` + link,
		"a style in CDATA":              `<svg><style><![CDATA[.a > b{fill:red}]]></style></svg>` + link,
		"CDATA with a > in svg text":    `<svg><text><![CDATA[a > b]]></text></svg>` + link,
		"an empty script and textarea":  `<math></math><script src="x"></script><textarea></textarea>` + link,
		"a raw element with no tag on":  link + `<svg></svg><textarea>a > b`,
		"no svg":                        `<style>a::after{content:"<b>"}</style><![CDATA[><b></b>]]>` + link,
		"a style before the first svg":  `<style>a::after{content:"<b>"}</style><svg></svg>` + link,
		"only a self-closed svg before": `<svg/><title><b></title>` + link,
	} {
		got := Inspect(htmlMail(html))
		if urls(got) != "https://example.com/one" || got.LinksCut || got.ImagesCut {
			t.Errorf("%s: links %q, cut %v %v", name, urls(got), got.LinksCut, got.ImagesCut)
		}
	}
}
