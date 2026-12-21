// Package notes reads and changes Apple Notes through the Notes app's scripting.
package notes

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html"
	"slices"
	"strings"
	"time"

	"github.com/rossetv/icloud-mcp/internal/mime"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

//go:embed scripts/notes.applescript
var source string

// Source is the embedded script, for the caller to compile once with osa.Compile("Notes", Source).
func Source() string { return source }

// Runner runs a handler of the compiled script; *osa.Script satisfies it.
type Runner interface {
	Call(ctx context.Context, handler string, args ...any) (any, error)
}

var _ Runner = (*osa.Script)(nil)

const (
	defaultLimit = 20
	snippetLen   = 200
	bodyBudget   = 20 * time.Second
	maxTextLen   = 200_000
	maxLimit     = 100
)

var (
	ErrLocked = errors.New("This note is locked; it can't be read.") //nolint:staticcheck // shown to the user as a sentence
	ErrRich   = errors.New("this note has attachments, checklists, tables or drawings that a change would lose")
	// ErrInTrash means the note is in Recently Deleted, where deleting it again would erase it.
	ErrInTrash = errors.New("the note is in Recently Deleted, so nothing was done")
	// ErrTrashFolder means the folder given is Recently Deleted, which is left out everywhere.
	ErrTrashFolder = errors.New("that folder is Recently Deleted")
	// ErrNoTrash means the note's account may keep no deleted notes, so deleting could erase it.
	ErrNoTrash = errors.New("the note's account has no Recently Deleted folder, so nothing was done")
	// ErrShared means the note or its folder is shared, so nothing was done.
	ErrShared = errors.New("the note or its folder is shared, so nothing was done")
	// ErrChanged means the note was edited after it was read, before anything was done.
	ErrChanged = errors.New("the note changed meanwhile, so nothing was done")
	// ErrCopyMade means the note was not changed, but a copy of it may have been made.
	ErrCopyMade = errors.New("the note was not changed, but a copy of it may exist")
	// ErrUnfinished means the note may have been changed, and a copy of its old version may exist.
	ErrUnfinished = errors.New("the change did not finish")
	errShape      = errors.New("unexpected answer from Notes")
)

// Script error numbers, see the script.
var scriptErrors = map[int]error{
	9011: ErrInTrash,
	9012: ErrTrashFolder,
	9013: ErrNoTrash,
	9014: ErrChanged,
	9015: ErrCopyMade,
	9016: ErrUnfinished,
	9017: ErrRich,
	9018: ErrShared,
}

// Client talks to Notes through a Runner.
type Client struct {
	r Runner
	// changing holds one value while a change reads a note and rewrites it.
	changing chan struct{}
}

// New returns a Client over r.
func New(r Runner) *Client { return &Client{r: r, changing: make(chan struct{}, 1)} }

type Folder struct {
	ID, Name, Account string
	Notes             int
}

type Note struct {
	ID, Name, Folder string
	Modified         time.Time
	Locked           bool
	Snippet          string
}

// Found is the result of Find; Partial means the body search did not finish.
type Found struct {
	Notes   []Note
	Partial bool
	// Note says in plain words why the result is partial, when it is for a reason other than time or the cap.
	Note string
}

type Content struct {
	Note
	Text        string
	Truncated   bool
	Attachments []string
}

// Deleted names the note that went to Recently Deleted; Folder is empty for a locked note.
type Deleted struct{ Name, Folder string }

func (c *Client) Folders(ctx context.Context) ([]Folder, error) {
	rows, err := c.list(ctx, "listFolders")
	if err != nil {
		return nil, err
	}
	out := make([]Folder, 0, len(rows))
	for _, m := range rows {
		out = append(out, Folder{ID: str(m, "fid"), Name: str(m, "fname"), Account: str(m, "acct"), Notes: int(num(m, "total"))})
	}
	return out, nil
}

// Find matches note names first, then bodies within a time budget. Empty text
// lists the most recently changed notes.
func (c *Client) Find(ctx context.Context, text, folderID string, limit int) (Found, error) {
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	if text == "" {
		return c.newest(ctx, folderID, limit)
	}
	rows, err := c.list(ctx, "findByName", text, folderID, limit)
	if err != nil {
		return Found{}, err
	}
	res := Found{Notes: toNotes(rows)}
	if len(res.Notes) >= limit {
		return res, nil
	}
	bctx, cancel := context.WithTimeout(ctx, bodyBudget+5*time.Second)
	defer cancel()
	m, err := c.get(bctx, "findByBody", text, folderID, limit, int(bodyBudget/time.Second))
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		res.Partial = true
	case err != nil:
		res.Partial = true
		res.Note = "the search of note text failed, so only matches on note names are shown"
	default:
		seen := map[string]bool{}
		for _, n := range res.Notes {
			seen[n.ID] = true
		}
		hits, _ := m["hits"].([]any)
		for _, e := range hits {
			row, _ := e.(map[string]any)
			n := toNote(row)
			if !seen[n.ID] && len(res.Notes) < limit {
				res.Notes = append(res.Notes, n)
			}
		}
		res.Partial = !boolean(m, "complete") || len(hits) >= limit
		if k := int(num(m, "skipped")); k > 0 {
			res.Partial = true
			res.Note = fmt.Sprintf("%d notes could not be read and were skipped", k)
		}
	}
	return res, nil
}

// newest reads every note's id and date in one event each, which stays fast
// over thousands of notes, then describes only the newest.
func (c *Client) newest(ctx context.Context, folderID string, limit int) (Found, error) {
	m, err := c.get(ctx, "listNotes", folderID)
	if err != nil {
		return Found{}, err
	}
	ids, _ := m["ids"].([]any)
	dates, _ := m["mtimes"].([]any)
	if len(ids) != len(dates) {
		return Found{}, fmt.Errorf("listNotes: %w", errShape)
	}
	trashed := map[string]bool{}
	for _, id := range strs(m, "trashed") {
		trashed[id] = true
	}
	type dated struct {
		id string
		t  time.Time
	}
	all := make([]dated, 0, len(ids))
	for i := range ids {
		id, _ := ids[i].(string)
		t, _ := dates[i].(time.Time)
		if !trashed[id] {
			all = append(all, dated{id, t})
		}
	}
	slices.SortStableFunc(all, func(a, b dated) int { return b.t.Compare(a.t) })
	pick := make([]string, 0, min(limit, len(all)))
	for _, d := range all[:min(limit, len(all))] {
		pick = append(pick, d.id)
	}
	if len(pick) == 0 {
		return Found{}, nil
	}
	rows, err := c.list(ctx, "describeNotes", pick)
	if err != nil {
		return Found{}, err
	}
	return Found{Notes: toNotes(rows)}, nil
}

func (c *Client) Read(ctx context.Context, id string) (Content, error) {
	m, err := c.get(ctx, "readNote", id)
	if err != nil {
		return Content{}, err
	}
	if boolean(m, "islocked") {
		return Content{}, ErrLocked
	}
	n := toNote(m)
	// One more than the limit shows whether the text was cut.
	text := []rune(mime.HTMLToText(strings.NewReader(str(m, "body")), maxTextLen+1))
	cut := len(text) > maxTextLen
	if cut {
		text = text[:maxTextLen]
	}
	return Content{Note: n, Text: string(text), Truncated: cut, Attachments: strs(m, "files")}, nil
}

// Create makes a note whose first line is title and whose body is plain text.
func (c *Client) Create(ctx context.Context, folderID, title, body string) (Note, error) {
	m, err := c.get(ctx, "createNote", folderID, textToHTML(title, body))
	if err != nil {
		return Note{}, err
	}
	return toNote(m), nil
}

// Updated is a changed note and where its old version went. A copy of the old
// version is made first and moved to Recently Deleted; CopyLeft means that move
// failed and the copy, named CopyName, is still in the note's folder.
type Updated struct {
	Note
	CopyName string
	CopyLeft bool
}

// Update rewrites a note's title and/or body; a nil argument keeps that part. The
// old version is kept in Recently Deleted first. ErrCopyMade and ErrUnfinished mean
// that a copy may exist; after any other error nothing was made or changed.
func (c *Client) Update(ctx context.Context, id string, title, body *string) (Updated, error) {
	select {
	case c.changing <- struct{}{}:
		defer func() { <-c.changing }()
	case <-ctx.Done():
		return Updated{}, fmt.Errorf("%w: %w", osa.ErrNotStarted, ctx.Err())
	}
	m, err := c.get(ctx, "readNote", id)
	if err != nil {
		return Updated{}, err
	}
	if boolean(m, "islocked") {
		return Updated{}, ErrLocked
	}
	oldBody := str(m, "body")
	if isRich(oldBody, len(strs(m, "files"))) {
		return Updated{}, ErrRich
	}
	// Text is never longer than its HTML, so this limit cuts nothing.
	curTitle, curBody, _ := strings.Cut(mime.HTMLToText(strings.NewReader(oldBody), len(oldBody)+1), "\n")
	if title == nil {
		title = &curTitle
	}
	if body == nil {
		curBody = strings.TrimLeft(curBody, "\n")
		body = &curBody
	}
	out := Updated{CopyName: previousVersionPrefix + oneLine(str(m, "nname"))}
	m, err = c.get(ctx, "changeNote", id, oldBody, "<div><h1>"+html.EscapeString(out.CopyName)+"</h1></div>"+oldBody, textToHTML(*title, *body))
	if err != nil {
		// The script says itself how far it got; when it gave no answer, a copy may already exist.
		var oe *osa.Error
		cut := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
		if errors.Is(err, osa.ErrNotStarted) || errors.As(err, &oe) && !cut {
			return Updated{}, err
		}
		return Updated{}, fmt.Errorf("%w: %w", ErrUnfinished, err)
	}
	out.Note, out.CopyLeft = toNote(m), boolean(m, "copyleft")
	return out, nil
}

const previousVersionPrefix = "Previous version of "

// Delete moves a note to Recently Deleted. One already there is left alone, with ErrInTrash.
func (c *Client) Delete(ctx context.Context, id string) (Deleted, error) {
	m, err := c.get(ctx, "deleteNote", id)
	if err != nil {
		return Deleted{}, err
	}
	return Deleted{Name: str(m, "nname"), Folder: str(m, "fname")}, nil
}

var richMarkers = []string{"<object", "<img", "<table", "<canvas", "data-checked", "checklist"}

func isRich(htmlBody string, attachments int) bool {
	if attachments > 0 {
		return true
	}
	l := strings.ToLower(htmlBody)
	for _, m := range richMarkers {
		if strings.Contains(l, m) {
			return true
		}
	}
	return false
}

// textToHTML escapes plain text: the title becomes a heading, blank lines split paragraphs.
func textToHTML(title, body string) string {
	var b strings.Builder
	b.WriteString("<div><h1>" + html.EscapeString(oneLine(title)) + "</h1></div>")
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	for _, p := range strings.Split(strings.TrimSpace(body), "\n\n") {
		if strings.TrimSpace(p) == "" {
			continue
		}
		lines := strings.Split(strings.Trim(p, "\n"), "\n")
		for i, l := range lines {
			lines[i] = html.EscapeString(l)
		}
		b.WriteString("<div>" + strings.Join(lines, "<br>") + "</div>")
	}
	return b.String()
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("\r", " ", "\n", " ").Replace(s)), " ")
}

func (c *Client) call(ctx context.Context, handler string, args ...any) (any, error) {
	v, err := c.r.Call(ctx, handler, args...)
	if errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, osa.ErrNotStarted) {
		return nil, fmt.Errorf("%w: %w", &osa.Error{Kind: osa.KindTimeout, App: "Notes"}, err)
	}
	var oe *osa.Error
	if errors.As(err, &oe) && oe.Kind == osa.KindScript {
		if known, ok := scriptErrors[oe.Number]; ok {
			return nil, fmt.Errorf("%w: %w", known, err)
		}
	}
	return v, err
}

func (c *Client) get(ctx context.Context, handler string, args ...any) (map[string]any, error) {
	v, err := c.call(ctx, handler, args...)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: %w", handler, errShape)
	}
	return m, nil
}

func (c *Client) list(ctx context.Context, handler string, args ...any) ([]map[string]any, error) {
	v, err := c.call(ctx, handler, args...)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, nil
	}
	l, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: %w", handler, errShape)
	}
	out := make([]map[string]any, 0, len(l))
	for _, e := range l {
		m, ok := e.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: %w", handler, errShape)
		}
		out = append(out, m)
	}
	return out, nil
}

func toNotes(rows []map[string]any) []Note {
	out := make([]Note, 0, len(rows))
	for _, m := range rows {
		out = append(out, toNote(m))
	}
	return out
}

func toNote(m map[string]any) Note {
	n := Note{ID: str(m, "nid"), Name: str(m, "nname"), Folder: str(m, "fname"), Locked: boolean(m, "islocked")}
	n.Modified, _ = m["mtime"].(time.Time)
	if !n.Locked {
		n.Snippet = snippet(str(m, "snippet"))
	}
	return n
}

func snippet(s string) string {
	r := []rune(s)
	if len(r) > snippetLen {
		r = r[:snippetLen]
	}
	return string(r)
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func boolean(m map[string]any, k string) bool { b, _ := m[k].(bool); return b }

func num(m map[string]any, k string) int64 { n, _ := m[k].(int64); return n }

func strs(m map[string]any, k string) []string {
	l, _ := m[k].([]any)
	var out []string
	for _, e := range l {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
