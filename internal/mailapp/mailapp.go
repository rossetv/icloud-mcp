// Package mailapp changes mail through the Mail app's scripting: drafts, sends,
// replies, forwards, flags and moves. Every input reaches the embedded script
// as a handler argument, never as source.
package mailapp

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"sync/atomic"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

//go:embed scripts/mail.applescript
var source string

// Compile compiles the embedded script; run it on the osa main thread.
func Compile() (*osa.Script, error) { return osa.Compile("Mail", source) }

// Runner is what Mailer needs of a compiled script; *osa.Script satisfies it.
type Runner interface {
	Call(ctx context.Context, handler string, args ...any) (any, error)
}

// Mailer drives the Mail app.
type Mailer struct {
	run Runner
	// pause is the wait before each look for the copy Mail may leave in Drafts.
	pause time.Duration
	// started and ended count the calls that make a message, saved or sent, so that a send
	// can tell whether another one overlapped it.
	started, ended atomic.Int64
}

// New returns a Mailer over a compiled script.
func New(run Runner) *Mailer { return &Mailer{run: run, pause: time.Second} }

// Account is a Mail account and the addresses it sends from. ID is the id the
// mail store knows the account by; Mail's scripts name it by Name.
type Account struct {
	Name      string
	ID        string
	Addresses []string
}

// Ref names a message: Mail's id, plus where to look for it first.
type Ref struct {
	ID      int64
	Account string
	Mailbox string
}

// Acted says what a changing call acted on. ID is 0 when the message's id is
// not known: it was sent or moved (Mail gives a moved message a new id),
// or a saved draft could not be told apart from others with its subject.
type Acted struct {
	ID      int64
	Subject string
	Mailbox string
	Account string
	// Quoted says that the text of a new message went in as content, which Mail shows as a quotation.
	Quoted bool
	// Copy is set by a send; it is zero for a saved draft.
	Copy LeftCopy
}

// Draft is a new message.
type Draft struct {
	From        string
	To, Cc, Bcc []string
	Subject     string
	Body        string
	Attachments []string // absolute paths of staged files
	Send        bool
}

// ReplyOpts shapes a reply. Body is the whole text, quote included.
type ReplyOpts struct {
	All         bool
	Body        string
	From        string
	Attachments []string
	Send        bool
}

// ForwardOpts shapes a forward. Body is the whole text, quote included.
type ForwardOpts struct {
	To                 []string
	Body               string
	From               string
	IncludeAttachments bool
	Attachments        []string // absolute paths of staged files, added to the original's
	Send               bool
	// Mails is how many mails are attached to the original, by its own file.
	Mails int
}

// Script error numbers, see the script.
const (
	errNoMessage = 9001
	errNoMailbox = 9002
	errNoArchive = 9003
	errSendFail  = 9004
	errNoTrash   = 9005
	errInTrash   = 9006
	errInTarget  = 9007
	errNotDraft  = 9008
	errNoContent = 9009
	errIsTrash   = 9010
	errIsDrafts  = 9011
	errNotOwn    = 9012
	errMailLost  = 9013
)

var (
	ErrNotFound    = errors.New("message not found")
	ErrNoRecipient = errors.New("no recipient")
	ErrBadAddress  = errors.New("not a valid email address")
	ErrNoMailbox   = errors.New("mailbox not found")
	ErrNoArchive   = errors.New("this account has no archive mailbox")
	ErrSendFailed  = errors.New("mail could not send it")
	ErrInTrash     = errors.New("already in Trash")
	ErrInMailbox   = errors.New("already in that mailbox")
	ErrNoTrash     = errors.New("this account has no trash mailbox")
	ErrIsTrash     = errors.New("that mailbox is the Trash")
	ErrNotDraft    = errors.New("that message is not a draft")
	ErrIsDrafts    = errors.New("that mailbox is Drafts")
	// ErrNotOwnSender means a draft's sender is not one of Mail's own addresses, so nothing was sent.
	ErrNotOwnSender = errors.New("the draft's sender is not one of Mail's addresses")
	// ErrMailNotCarried means Mail does not list a mail attached to the draft or the forwarded
	// message, so nothing was saved or sent.
	ErrMailNotCarried = errors.New("an attached mail is not listed by Mail")
	// ErrNotDownloaded means an attachment is not on this Mac, so nothing was made or sent.
	ErrNotDownloaded = errors.New("an attachment is not downloaded")
	// ErrNotSent means the send never began, so nothing was sent.
	ErrNotSent = errors.New("not sent: Mail was busy; try again")
	// ErrSendUnknown means the call ended before Mail answered, after the send may have begun.
	ErrSendUnknown = errors.New("outcome unknown: the mail may have been sent")
)

func (m *Mailer) call(ctx context.Context, handler string, args ...any) (any, error) {
	v, err := m.run.Call(ctx, handler, args...)
	if errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, osa.ErrNotStarted) {
		return nil, fmt.Errorf("%w: %w", &osa.Error{Kind: osa.KindTimeout, App: "Mail"}, err)
	}
	var oe *osa.Error
	if errors.As(err, &oe) && oe.Kind == osa.KindScript {
		switch oe.Number {
		case errNoMessage:
			return nil, ErrNotFound
		case errNoMailbox:
			return nil, ErrNoMailbox
		case errNoArchive:
			return nil, ErrNoArchive
		case errSendFail:
			return nil, ErrSendFailed
		case errNoTrash:
			return nil, ErrNoTrash
		case errInTrash:
			return nil, ErrInTrash
		case errInTarget:
			return nil, ErrInMailbox
		case errNotDraft:
			return nil, ErrNotDraft
		case errNoContent:
			return nil, ErrNotDownloaded
		case errIsTrash:
			return nil, ErrIsTrash
		case errIsDrafts:
			return nil, ErrIsDrafts
		case errNotOwn:
			return nil, ErrNotOwnSender
		case errMailLost:
			return nil, ErrMailNotCarried
		}
	}
	return v, err
}

// send makes a call that may send mail. A call cut short by its context or by
// an Apple-event timeout may still have sent it, so that is not reported as a
// failure; one that never started sent nothing.
func (m *Mailer) send(ctx context.Context, handler string, args ...any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v, err := m.call(ctx, handler, args...)
	var oe *osa.Error
	if errors.Is(err, osa.ErrNotStarted) {
		return nil, ErrNotSent
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &oe) && oe.Kind == osa.KindTimeout {
		return nil, ErrSendUnknown
	}
	return v, err
}

func (m *Mailer) callMaybeSend(ctx context.Context, send bool, handler string, args ...any) (any, error) {
	if send {
		return m.send(ctx, handler, args...)
	}
	return m.call(ctx, handler, args...)
}

// makeMessage makes a call that saves or sends a new message, and after a send clears away
// the copy Mail may have left in Drafts. ownDraft is the draft being sent, or 0. A sent
// message is never turned into an error here, and after a failed call Drafts is not looked at.
func (m *Mailer) makeMessage(ctx context.Context, send bool, ownDraft int64, handler string, args ...any) (any, Acted, error) {
	ended := m.ended.Load()
	m.started.Add(1)
	v, err := m.callMaybeSend(ctx, send, handler, args...)
	m.ended.Add(1)
	a, err := acted(v, err)
	if send && err == nil {
		a.Copy = m.clearCopy(ctx, v, ownDraft, func() bool { return m.started.Load() != ended+1 })
	}
	return v, a, err
}

// AfterCall runs cleanup once Mail is done with the last call made under ctx.
// A call whose context ended returns at once while Mail may still be running
// it, reading staged files, so cleanup then waits for that call to end.
func (m *Mailer) AfterCall(ctx context.Context, cleanup func()) {
	if ctx.Err() == nil {
		cleanup()
		return
	}
	go func() {
		_, _ = m.run.Call(context.Background(), "settle")
		cleanup()
	}()
}

// Accounts lists the Mail accounts with their addresses.
func (m *Mailer) Accounts(ctx context.Context) ([]Account, error) {
	v, err := m.call(ctx, "listAccounts")
	if err != nil {
		return nil, err
	}
	rows, _ := v.([]any)
	out := make([]Account, 0, len(rows))
	for _, r := range rows {
		pair, _ := r.([]any)
		if len(pair) != 3 {
			return nil, errors.New("unreadable account list")
		}
		name, _ := pair[0].(string)
		id, _ := pair[2].(string)
		out = append(out, Account{Name: name, ID: id, Addresses: stringList(pair[1])})
	}
	return out, nil
}

// Sync asks Mail to fetch new mail for every account and returns how many it asked for.
// Mail only queues the work: nothing says that anything has arrived.
func (m *Mailer) Sync(ctx context.Context) (int, error) {
	v, err := m.call(ctx, "syncAccounts")
	if err != nil {
		return 0, err
	}
	n, ok := v.(int64)
	if !ok {
		return 0, errors.New("unreadable result from Mail")
	}
	return int(n), nil
}

// Compose saves a new message to Drafts, or sends it.
func (m *Mailer) Compose(ctx context.Context, d Draft) (Acted, error) {
	from, to, cc, bcc, err := d.addresses()
	if err != nil {
		return Acted{}, err
	}
	_, a, err := m.makeMessage(ctx, d.Send, 0, "composeMessage", from, to, cc, bcc, d.Subject, d.Body, paths(d.Attachments), d.Send)
	return a, err
}

// Reply answers a message, or saves the answer to Drafts.
func (m *Mailer) Reply(ctx context.Context, ref Ref, o ReplyOpts) (Acted, error) {
	from, err := address(o.From)
	if err != nil {
		return Acted{}, err
	}
	_, a, err := m.makeMessage(ctx, o.Send, 0, "replyTo", ref.ID, ref.Account, ref.Mailbox, o.All, o.Body, from, paths(o.Attachments), o.Send)
	return a, err
}

// Forward forwards a message, or saves the forward to Drafts. With
// IncludeAttachments every attachment goes along; if Mail has not downloaded one,
// nothing is made, with ErrNotDownloaded, and if it lists fewer attached mails than
// Mails, with ErrMailNotCarried.
func (m *Mailer) Forward(ctx context.Context, ref Ref, o ForwardOpts) (Acted, error) {
	from, err := address(o.From)
	if err != nil {
		return Acted{}, err
	}
	to, err := addressList(o.To)
	if err != nil {
		return Acted{}, err
	}
	if o.Send && len(to) == 0 {
		return Acted{}, ErrNoRecipient
	}
	dir, err := os.MkdirTemp("", tempPrefix)
	if err != nil {
		return Acted{}, err
	}
	defer m.AfterCall(ctx, func() { _ = os.RemoveAll(dir) })
	_, a, err := m.makeMessage(ctx, o.Send, 0, "forwardMessage", ref.ID, ref.Account, ref.Mailbox, to, o.Body, from, dir, o.IncludeAttachments, o.Send, paths(o.Attachments), o.Mails)
	return a, err
}

// SendDraft sends a draft as a new message, then moves the draft to Trash. A message
// that is not in a drafts mailbox is refused with ErrNotDraft. The result's
// Mailbox is empty. ErrDraftKept means it was sent, ErrSendUnknown that it may
// have been; any other error means nothing was sent. Only a draft whose sender is one
// of own is sent; any other is refused with ErrNotOwnSender.
// mails is how many mails are attached to the draft, by its own file; 0 also when that is not
// known. When Mail lists fewer, nothing is sent, with ErrMailNotCarried.
func (m *Mailer) SendDraft(ctx context.Context, ref Ref, own []string, mails int) (Acted, error) {
	dir, err := os.MkdirTemp("", tempPrefix)
	if err != nil {
		return Acted{}, err
	}
	defer m.AfterCall(ctx, func() { _ = os.RemoveAll(dir) })
	v, a, err := m.makeMessage(ctx, true, ref.ID, "sendDraft", ref.ID, ref.Account, ref.Mailbox, dir, mails, paths(own))
	if err != nil {
		return a, err
	}
	if !trashed(v) {
		return a, ErrDraftKept
	}
	return a, nil
}

// ErrDraftKept means the message was sent but the draft could not be moved to Trash.
var ErrDraftKept = errors.New("sent, but the draft is still in Drafts")

// SetRead marks a message read or unread.
func (m *Mailer) SetRead(ctx context.Context, ref Ref, read bool) (Acted, error) {
	v, err := m.call(ctx, "setRead", ref.ID, ref.Account, ref.Mailbox, read)
	return acted(v, err)
}

// SetFlagged flags or unflags a message.
func (m *Mailer) SetFlagged(ctx context.Context, ref Ref, flagged bool) (Acted, error) {
	v, err := m.call(ctx, "setFlagged", ref.ID, ref.Account, ref.Mailbox, flagged)
	return acted(v, err)
}

// Move files a message in a mailbox of its own account. One already there is left
// alone, with ErrInMailbox.
func (m *Mailer) Move(ctx context.Context, ref Ref, mailbox string) (Acted, error) {
	if mailbox == "" {
		return Acted{}, ErrNoMailbox
	}
	v, err := m.call(ctx, "moveMessage", ref.ID, ref.Account, ref.Mailbox, mailbox)
	return acted(v, err)
}

// Archive moves a message to its account's Archive mailbox. One already there is left
// alone, with ErrInMailbox.
func (m *Mailer) Archive(ctx context.Context, ref Ref) (Acted, error) {
	v, err := m.call(ctx, "archiveMessage", ref.ID, ref.Account, ref.Mailbox)
	return acted(v, err)
}

// Delete moves a message to its account's Trash. One already there is left
// alone, with ErrInTrash.
func (m *Mailer) Delete(ctx context.Context, ref Ref) (Acted, error) {
	v, err := m.call(ctx, "deleteMessage", ref.ID, ref.Account, ref.Mailbox)
	return acted(v, err)
}

func (d Draft) addresses() (from string, to, cc, bcc []string, err error) {
	if from, err = address(d.From); err != nil {
		return
	}
	if to, err = addressList(d.To); err != nil {
		return
	}
	if cc, err = addressList(d.Cc); err != nil {
		return
	}
	if bcc, err = addressList(d.Bcc); err != nil {
		return
	}
	if d.Send && len(to) == 0 {
		err = ErrNoRecipient
	}
	return
}

// address checks one address and returns its bare form; empty stays empty.
func address(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	a, err := mail.ParseAddress(s)
	if err != nil {
		return "", ErrBadAddress
	}
	return a.Address, nil
}

func addressList(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, s := range in {
		a, err := address(s)
		if err != nil || a == "" {
			return nil, ErrBadAddress
		}
		out = append(out, a)
	}
	return out, nil
}

func paths(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func stringList(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, e := range l {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func trashed(v any) bool {
	l, _ := v.([]any)
	if len(l) < 5 {
		return false
	}
	b, _ := l[4].(bool)
	return b
}

func acted(v any, err error) (Acted, error) {
	if err != nil {
		return Acted{}, err
	}
	l, _ := v.([]any)
	if len(l) < 4 {
		return Acted{}, fmt.Errorf("unreadable result from Mail")
	}
	id, _ := l[0].(int64)
	subj, _ := l[1].(string)
	box, _ := l[2].(string)
	acct, _ := l[3].(string)
	return Acted{ID: id, Subject: subj, Mailbox: box, Account: acct, Quoted: len(l) > 4 && l[len(l)-1] == "quoted"}, nil
}
