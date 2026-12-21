package messages

import (
	"context"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

//go:embed scripts/messages.applescript
var sendScript string

var (
	phoneRE = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
	emailRE = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,190}\.[A-Za-z]{2,}$`)
	guidRE  = regexp.MustCompile(`^[A-Za-z0-9;+@._:-]{1,200}$`)
)

// Target is where to send: exactly one of an existing chat's guid or a handle
// (a phone number in E.164 form, or an email address).
type Target struct {
	Chat   string
	Handle string
}

// The conditions a send reports in plain words.
var (
	ErrNoTarget    = errors.New("give either a chat or a handle")
	ErrBadChat     = errors.New("invalid chat id")
	ErrBadHandle   = errors.New("invalid handle: use a phone number like +15555550123 or an email address")
	ErrEmptyText   = errors.New("message text is empty")
	ErrBadFilePath = errors.New("file path must be absolute and clean")
	ErrNoFile      = errors.New("file not found")
)

func (t Target) validate() error {
	switch {
	case (t.Chat == "") == (t.Handle == ""):
		return ErrNoTarget
	case t.Chat != "" && !guidRE.MatchString(t.Chat):
		return ErrBadChat
	case t.Handle != "" && !phoneRE.MatchString(t.Handle) && !emailRE.MatchString(t.Handle):
		return ErrBadHandle
	}
	return nil
}

// Sent says where a send went and how much was sent; never the content.
type Sent struct {
	To    string
	Chat  bool
	Chars int
	Bytes int
}

// Sender sends through the Messages app.
type Sender struct {
	script *osa.Script
}

// NewSender compiles the embedded send script.
func NewSender() (*Sender, error) {
	sc, err := osa.Compile("Messages", sendScript)
	if err != nil {
		return nil, err
	}
	return &Sender{script: sc}, nil
}

func (s *Sender) send(ctx context.Context, to Target, what, kind string, res Sent) (Sent, error) {
	handler := "send" + kind + "tohandle"
	res.To = to.Handle
	if to.Chat != "" {
		handler, res.To, res.Chat = "send"+kind+"tochat", to.Chat, true
	}
	if _, err := s.script.Call(ctx, handler, res.To, what); err != nil {
		return Sent{}, err
	}
	return res, nil
}

// SendText sends text to a chat or a handle.
func (s *Sender) SendText(ctx context.Context, to Target, text string) (Sent, error) {
	if err := to.validate(); err != nil {
		return Sent{}, err
	}
	if strings.TrimSpace(text) == "" {
		return Sent{}, ErrEmptyText
	}
	return s.send(ctx, to, text, "text", Sent{Chars: len([]rune(text)), Bytes: len(text)})
}

// SendFile sends the file at path, an absolute path the caller staged, to a chat or a handle.
func (s *Sender) SendFile(ctx context.Context, to Target, path string) (Sent, error) {
	if err := to.validate(); err != nil {
		return Sent{}, err
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return Sent{}, ErrBadFilePath
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return Sent{}, ErrNoFile
	}
	return s.send(ctx, to, path, "file", Sent{Bytes: int(st.Size())})
}
