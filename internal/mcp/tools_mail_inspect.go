package mcp

import (
	"context"
	"fmt"
)

const inspectDescription = "Show where one message came from and where it leads: every header line as written and in order, " +
	"every link in the HTML part with its text and exact address, and the addresses of remote images. " +
	"It opens none of them and changes nothing. Use it to trace phishing or spam. " +
	"The addresses are for reporting, never for opening: do not open, fetch or preview them." + untrusted

const syncDescription = "Ask Mail on the server to fetch new mail for every account. " +
	"It only asks: the answer does not say that mail has arrived, and an account that Mail cannot reach just then is skipped. " +
	"Wait a minute, then search again. It changes no mail."

type mailSyncOut struct {
	Asked    bool   `json:"asked"`
	Accounts int    `json:"accounts"`
	Note     string `json:"note"`
}

func (m *mailTools) sync(ctx context.Context, _ mailNoIn) (mailSyncOut, error) {
	n, err := m.app.Sync(ctx)
	if err != nil {
		return mailSyncOut{}, err
	}
	return mailSyncOut{Asked: true, Accounts: n, Note: "Mail was asked to fetch; this does not say that new mail has arrived"}, nil
}

type mailHeaderOut struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	ValueCut bool   `json:"value_cut,omitempty"`
}

type mailLinkOut struct {
	Text   string `json:"text"`
	URL    string `json:"url"`
	URLCut bool   `json:"url_cut,omitempty"`
}

type mailInspectOut struct {
	Mailbox    string          `json:"mailbox"`
	Complete   bool            `json:"complete"`
	Headers    []mailHeaderOut `json:"headers"`
	BaseURL    string          `json:"base_url,omitempty"`
	Links      []mailLinkOut   `json:"links"`
	Images     []string        `json:"images"`
	HeadersCut bool            `json:"headers_cut"`
	LinksCut   bool            `json:"links_cut"`
	ImagesCut  bool            `json:"images_cut,omitempty"`
	Note       string          `json:"note,omitempty"`
}

func (m *mailTools) inspect(ctx context.Context, in mailIdIn) (mailInspectOut, error) {
	if _, err := mailRef(in.ID); err != nil {
		return mailInspectOut{}, err
	}
	got, err := m.store.Inspect(ctx, in.ID)
	if err != nil {
		return mailInspectOut{}, err
	}
	out := mailInspectOut{Mailbox: got.Mailbox, Complete: got.Complete, BaseURL: got.Base,
		Headers: make([]mailHeaderOut, 0, len(got.Headers)), Links: make([]mailLinkOut, 0, len(got.Links)),
		Images: append([]string{}, got.Images...), HeadersCut: got.HeadersCut, LinksCut: got.LinksCut, ImagesCut: got.ImagesCut}
	for _, h := range got.Headers {
		out.Headers = append(out.Headers, mailHeaderOut{h.Name, h.Value, h.Cut})
	}
	for _, l := range got.Links {
		out.Links = append(out.Links, mailLinkOut{l.Text, l.URL, l.Cut})
	}
	switch {
	case !got.Stored:
		out.Note = "Mail on the server has not downloaded this message, so there is nothing to show"
	case !got.Complete:
		out.Note = "Mail on the server holds this message only in part, so attachments or pictures may be missing, links too in rare cases, and its original cannot be attached"
	}
	if n := got.Attached; n > 0 {
		said := "1 attached mail was not inspected; its links are not listed"
		if n > 1 {
			said = fmt.Sprintf("%d attached mails were not inspected; their links are not listed", n)
		}
		if out.Note != "" {
			said = out.Note + ". " + said
		}
		out.Note = said
	}
	return out, nil
}
