package mcp

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/mail"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
)

// phish is a plain part that looks harmless beside an HTML part with a button, a linked
// logo and a tracking image.
const phish = `
Return-Path: <bounce@mailer.example.net>
Received: from mx.example.net ([203.0.113.9]) by mail.example.com; Tue, 11 Mar 2025 14:05:27 +0000
Received: from app01 ([198.51.100.4]) by mx.example.net; Tue, 11 Mar 2025 14:05:25 +0000
Authentication-Results: mail.example.com; spf=pass; dkim=pass header.d=example.net; dmarc=none
DKIM-Signature: v=1; a=rsa-sha256; d=example.net; s=k1; b=AAAA
Reply-To: claims@example.org
Message-ID: <q7@example.net>
List-Unsubscribe: <https://example.net/u?x=1>
MIME-Version: 1.0
Content-Type: multipart/alternative; boundary="b"

--b
Content-Type: text/plain; charset=utf-8

Hello, nothing to see here.
--b
Content-Type: text/html; charset=utf-8

<html><body>
<a href="https://login.example.org/r?c=1001&amp;k=2">CLAIM YOUR INVITE</a>
<a href="https://example.net/home"><img alt="Logo" src="cid:logo"></a>
<img src="https://track.example.org/o.gif?id=1001" width="1" height="1" style="display:none">
</body></html>
--b--
`

func inspectRig(t *testing.T, raw string) *mailRig {
	t.Helper()
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{4211: rfc822(raw)}
	return r
}

// inspected calls mail_inspect and decodes the answer's text.
func (r *mailRig) inspected(t *testing.T) (mailInspectOut, string) {
	t.Helper()
	res := r.call(t, "mail_inspect", map[string]any{"id": 4211})
	if res.IsError {
		t.Fatal(res.text())
	}
	var out mailInspectOut
	if err := json.Unmarshal([]byte(res.text()), &out); err != nil {
		t.Fatal(err)
	}
	return out, res.text()
}

func TestMailInspectGivesTheApprovedShape(t *testing.T) {
	out, text := inspectRig(t, phish).inspected(t)
	t.Log(text)
	last := -1
	for _, key := range []string{`"mailbox"`, `"complete"`, `"headers"`, `"links"`, `"images"`, `"headers_cut"`, `"links_cut"`} {
		at := strings.Index(text, key)
		if at <= last {
			t.Errorf("%s is missing or out of order", key)
		}
		last = at
	}
	for _, absent := range []string{"base_url", "images_cut", "note", "value_cut", "url_cut"} {
		if strings.Contains(text, `"`+absent+`"`) {
			t.Errorf("%s is there though it says nothing", absent)
		}
	}
	var names []string
	for _, h := range out.Headers {
		names = append(names, h.Name)
	}
	want := "Return-Path Received Received Authentication-Results DKIM-Signature Reply-To Message-ID List-Unsubscribe MIME-Version Content-Type"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("headers %q", got)
	}
	if !strings.Contains(out.Headers[1].Value, "203.0.113.9") || !strings.Contains(out.Headers[2].Value, "198.51.100.4") {
		t.Errorf("Received lines: %q %q", out.Headers[1].Value, out.Headers[2].Value)
	}
	if len(out.Links) != 2 || out.Links[0] != (mailLinkOut{Text: "CLAIM YOUR INVITE", URL: "https://login.example.org/r?c=1001&k=2"}) ||
		out.Links[1] != (mailLinkOut{Text: "[image: Logo]", URL: "https://example.net/home"}) {
		t.Errorf("links %+v", out.Links)
	}
	if len(out.Images) != 1 || out.Images[0] != "https://track.example.org/o.gif?id=1001" {
		t.Errorf("images %v", out.Images)
	}
	if !out.Complete || out.Mailbox != "Junk" {
		t.Errorf("mailbox %q complete %v", out.Mailbox, out.Complete)
	}
	if !strings.Contains(text, "c=1001&k=2") {
		t.Error("the address is not readable as it is in the answer's text")
	}
}

func TestMailInspectSaysWhatWasCutFromEachList(t *testing.T) {
	var headers, links, images strings.Builder
	for i := range 501 {
		headers.WriteString("X-N: " + strconv.Itoa(i) + "\n")
		links.WriteString(`<a href="https://example.org/` + strconv.Itoa(i) + `">x</a>`)
	}
	for i := range 201 {
		images.WriteString(`<img src="https://example.org/i` + strconv.Itoa(i) + `">`)
	}
	html := "Content-Type: text/html\n\n"
	long := strings.Repeat("a", 17<<10)

	out, _ := inspectRig(t, headers.String()+html+links.String()+images.String()).inspected(t)
	if !out.HeadersCut || !out.LinksCut || !out.ImagesCut {
		t.Errorf("cut lists not said: headers %v links %v images %v", out.HeadersCut, out.LinksCut, out.ImagesCut)
	}
	out, _ = inspectRig(t, "X-Long: "+long+"\n"+html+`<a href="https://example.org/`+long+`">x</a>`).inspected(t)
	if !out.Headers[0].ValueCut || !out.Links[0].URLCut {
		t.Error("a shortened value or address is not marked")
	}
}

func TestMailInspectSaysWhenTheServerHoldsNoFileOrOnlyPartOfIt(t *testing.T) {
	r := inspectRig(t, phish)
	r.store.noFile = true
	out, text := r.inspected(t)
	if out.Complete || out.Note != "Mail on the server has not downloaded this message, so there is nothing to show" {
		t.Errorf("no file: %s", text)
	}
	if !strings.Contains(text, `"headers":[]`) || !strings.Contains(text, `"links":[]`) || !strings.Contains(text, `"images":[]`) {
		t.Errorf("lists are not empty lists: %s", text)
	}
	r.store.noFile, r.store.inPart = false, true
	out, text = r.inspected(t)
	if out.Complete || !strings.Contains(out.Note, "only in part") || len(out.Links) != 2 {
		t.Errorf("part of a message: %s", text)
	}
}

func TestMailReadCountsTheLinksItsTextDoesNotShow(t *testing.T) {
	r := newMailRig(t)
	r.store.message = mail.Message{BodyAvailable: true, Text: "Hello", LinksNotShown: 1}
	res := r.call(t, "mail_read", map[string]any{"id": 4211})
	if !strings.Contains(res.text(), `"links_not_shown":1`) || strings.Contains(res.text(), "links_cut") {
		t.Errorf("%s", res.text())
	}
	r.store.message.LinksNotShown, r.store.message.LinksCut = 0, true
	res = r.call(t, "mail_read", map[string]any{"id": 4211})
	if !strings.Contains(res.text(), `"links_not_shown":0`) || !strings.Contains(res.text(), `"links_cut":true`) {
		t.Errorf("a count that may be too low is not marked: %s", res.text())
	}
}

func TestMailSyncSaysItOnlyAsked(t *testing.T) {
	r := newMailRig(t)
	r.app.accounts = []mailapp.Account{{Name: "iCloud"}, {Name: "Other"}}
	res := r.call(t, "mail_sync", map[string]any{})
	if res.IsError {
		t.Fatal(res.text())
	}
	for _, want := range []string{`"asked":true`, `"accounts":2`, "does not say that new mail has arrived"} {
		if !strings.Contains(res.text(), want) {
			t.Errorf("%s lacks %s", res.text(), want)
		}
	}
	r.app.err = mailPermErr("Automation of Mail")
	if res := r.call(t, "mail_sync", map[string]any{}); !res.IsError || !strings.Contains(res.text(), "missing permission") {
		t.Errorf("%s", res.text())
	}
}

func TestMailInspectSaysThatAnAttachedMailWasNotInspected(t *testing.T) {
	attached := "--b\nContent-Type: message/rfc822\n\nContent-Type: text/html\n\n<a href=\"https://example.com/inner\">i</a>\n"
	mail := "Content-Type: multipart/mixed; boundary=b\n\n" + attached
	out, text := inspectRig(t, mail+"--b--\n").inspected(t)
	if out.Note != "1 attached mail was not inspected; its links are not listed" || out.LinksCut || len(out.Links) != 0 {
		t.Errorf("one: %s", text)
	}
	r := inspectRig(t, mail+attached+"--b--\n")
	r.store.inPart = true
	out, text = r.inspected(t)
	if !strings.Contains(out.Note, "only in part") || !strings.HasSuffix(out.Note, ". 2 attached mails were not inspected; their links are not listed") {
		t.Errorf("two, of a message held in part: %s", text)
	}
}
