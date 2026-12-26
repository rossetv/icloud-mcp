package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/drive"
	"github.com/rossetv/icloud-mcp/internal/mail"
	"github.com/rossetv/icloud-mcp/internal/marker"
	"github.com/rossetv/icloud-mcp/internal/mcp"
	"github.com/rossetv/icloud-mcp/internal/messages"
)

// lazy opens a store on first use and again on each later call until it
// opens, so granting Full Disk Access takes effect without a restart.
type lazy[T any] struct {
	name        string
	unavailable mcp.Problem
	open        func() (T, error)
	log         *slog.Logger

	mu    sync.Mutex
	store T
	ok    bool
}

type permissionError interface{ MissingPermission() string }

func newLazy[T any](name string, unavailable mcp.Problem, open func() (T, error), log *slog.Logger) *lazy[T] {
	return &lazy[T]{name: name, unavailable: unavailable, open: open, log: log}
}

func (l *lazy[T]) get() (T, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ok {
		return l.store, nil
	}
	s, err := l.open()
	if err == nil {
		l.store, l.ok = s, true
		return s, nil
	}
	var zero T
	// The error's text may name the owner's paths, so only its kind is logged or shown.
	var perm permissionError
	if errors.As(err, &perm) && perm.MissingPermission() != "" {
		l.log.Warn("store unavailable", "store", l.name, "missing_permission", perm.MissingPermission())
		return zero, err
	}
	l.log.Warn("store unavailable", "store", l.name)
	return zero, l.unavailable
}

// use runs f on the store once it is open.
func use[T, R any](l *lazy[T], f func(T) (R, error)) (R, error) {
	s, err := l.get()
	if err != nil {
		var zero R
		return zero, err
	}
	return f(s)
}

type lazyMail struct{ *lazy[*mail.Store] }

func (m lazyMail) Mailboxes(ctx context.Context) ([]mail.Mailbox, error) {
	return use(m.lazy, func(s *mail.Store) ([]mail.Mailbox, error) { return s.Mailboxes(ctx) })
}

func (m lazyMail) Search(ctx context.Context, q mail.Query) (mail.Page, error) {
	return use(m.lazy, func(s *mail.Store) (mail.Page, error) { return s.Search(ctx, q) })
}

func (m lazyMail) Message(ctx context.Context, id int64) (mail.Message, error) {
	return use(m.lazy, func(s *mail.Store) (mail.Message, error) { return s.Message(ctx, id) })
}

func (m lazyMail) Inspect(ctx context.Context, id int64) (mail.Inspection, error) {
	return use(m.lazy, func(s *mail.Store) (mail.Inspection, error) { return s.Inspect(ctx, id) })
}

func (m lazyMail) Lookup(ctx context.Context, id int64) (mail.Summary, error) {
	return use(m.lazy, func(s *mail.Store) (mail.Summary, error) { return s.Lookup(ctx, id) })
}

func (m lazyMail) RecipientCount(ctx context.Context, id int64) (int, error) {
	return use(m.lazy, func(s *mail.Store) (int, error) { return s.RecipientCount(ctx, id) })
}

func (m lazyMail) NewestID(ctx context.Context) (int64, error) {
	return use(m.lazy, func(s *mail.Store) (int64, error) { return s.NewestID(ctx) })
}

func (m lazyMail) Thread(ctx context.Context, id int64) ([]mail.Summary, error) {
	return use(m.lazy, func(s *mail.Store) ([]mail.Summary, error) { return s.Thread(ctx, id) })
}

func (m lazyMail) Raw(ctx context.Context, id int64) ([]byte, error) {
	return use(m.lazy, func(s *mail.Store) ([]byte, error) { return s.Raw(ctx, id) })
}

func (m lazyMail) Original(ctx context.Context, id int64) ([]byte, error) {
	return use(m.lazy, func(s *mail.Store) ([]byte, error) { return s.Original(ctx, id) })
}

func (m lazyMail) Attachment(ctx context.Context, id int64, index int) (attach.Result, error) {
	return use(m.lazy, func(s *mail.Store) (attach.Result, error) { return s.Attachment(ctx, id, index) })
}

func (m lazyMail) AttachmentBytes(ctx context.Context, id int64, index int) ([]byte, string, error) {
	type r struct {
		data []byte
		name string
	}
	v, err := use(m.lazy, func(s *mail.Store) (r, error) {
		d, n, err := s.AttachmentBytes(ctx, id, index)
		return r{d, n}, err
	})
	return v.data, v.name, err
}

func (m lazyMail) NewSince(ctx context.Context, markers *marker.Store, limit int) (mail.Page, error) {
	return use(m.lazy, func(s *mail.Store) (mail.Page, error) { return s.NewSince(ctx, markers, limit) })
}

type lazyMessages struct{ *lazy[*messages.Store] }

func (m lazyMessages) Chats(ctx context.Context, limit int, cursor string) (messages.ChatPage, error) {
	return use(m.lazy, func(s *messages.Store) (messages.ChatPage, error) { return s.Chats(ctx, limit, cursor) })
}

func (m lazyMessages) Messages(ctx context.Context, chatID int64, before *time.Time, limit int, cursor string) (messages.MessagePage, error) {
	return use(m.lazy, func(s *messages.Store) (messages.MessagePage, error) {
		return s.Messages(ctx, chatID, before, limit, cursor)
	})
}

func (m lazyMessages) Search(ctx context.Context, q messages.Query) (messages.SearchPage, error) {
	return use(m.lazy, func(s *messages.Store) (messages.SearchPage, error) { return s.Search(ctx, q) })
}

func (m lazyMessages) NewSince(ctx context.Context, markers *marker.Store, limit int) ([]messages.Message, bool, error) {
	s, err := m.get()
	if err != nil {
		return nil, false, err
	}
	return s.NewSince(ctx, markers, limit)
}

func (m lazyMessages) Attachment(ctx context.Context, id int64) (attach.Result, error) {
	return use(m.lazy, func(s *messages.Store) (attach.Result, error) { return s.Attachment(ctx, id) })
}

func (m lazyMessages) File(ctx context.Context, id int64) (messages.File, error) {
	return use(m.lazy, func(s *messages.Store) (messages.File, error) { return s.File(ctx, id) })
}

func (m lazyMessages) ChatByGUID(ctx context.Context, guid string) (messages.ChatInfo, error) {
	return use(m.lazy, func(s *messages.Store) (messages.ChatInfo, error) { return s.ChatByGUID(ctx, guid) })
}

func (m lazyMessages) Outgoing(ctx context.Context, to messages.Target, since time.Time) (messages.Message, bool, error) {
	s, err := m.get()
	if err != nil {
		return messages.Message{}, false, err
	}
	return s.Outgoing(ctx, to, since)
}

type lazyDrive struct{ *lazy[*drive.Drive] }

func (d lazyDrive) List(ctx context.Context, p string, limit int, cursor string) (drive.Page, error) {
	return use(d.lazy, func(s *drive.Drive) (drive.Page, error) { return s.List(ctx, p, limit, cursor) })
}

func (d lazyDrive) Search(ctx context.Context, nameContains, under string, limit int, cursor string) (drive.Found, error) {
	return use(d.lazy, func(s *drive.Drive) (drive.Found, error) { return s.Search(ctx, nameContains, under, limit, cursor) })
}

func (d lazyDrive) Read(ctx context.Context, p string) (attach.Result, error) {
	return use(d.lazy, func(s *drive.Drive) (attach.Result, error) { return s.Read(ctx, p) })
}

func (d lazyDrive) CopyTo(ctx context.Context, p, dst string) (int64, error) {
	return use(d.lazy, func(s *drive.Drive) (int64, error) { return s.CopyTo(ctx, p, dst) })
}

func (d lazyDrive) FileSince(ctx context.Context, p string) (data []byte, name string, since time.Time, err error) {
	s, err := d.get()
	if err != nil {
		return nil, "", time.Time{}, err
	}
	return s.FileSince(ctx, p)
}

func (d lazyDrive) Write(ctx context.Context, p string, data []byte, overwrite bool) (drive.Written, error) {
	return use(d.lazy, func(s *drive.Drive) (drive.Written, error) { return s.Write(ctx, p, data, overwrite) })
}

func (d lazyDrive) WriteFrom(ctx context.Context, p string, r io.Reader, size int64, overwrite bool) (drive.Written, error) {
	return use(d.lazy, func(s *drive.Drive) (drive.Written, error) { return s.WriteFrom(ctx, p, r, size, overwrite) })
}

func (d lazyDrive) MakeFolder(ctx context.Context, p string) (string, error) {
	return use(d.lazy, func(s *drive.Drive) (string, error) { return s.MakeFolder(ctx, p) })
}

func (d lazyDrive) Move(ctx context.Context, from, to string) (drive.Written, error) {
	return use(d.lazy, func(s *drive.Drive) (drive.Written, error) { return s.Move(ctx, from, to) })
}

func (d lazyDrive) Delete(ctx context.Context, p string) (drive.Deleted, error) {
	return use(d.lazy, func(s *drive.Drive) (drive.Deleted, error) { return s.Delete(ctx, p) })
}
