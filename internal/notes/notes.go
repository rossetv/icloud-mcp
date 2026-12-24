// Package notes reads and changes Apple Notes through the Notes app's scripting.
package notes

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html"
	"math"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/rossetv/icloud-mcp/internal/mime"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/paging"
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
	maxTextLen   = 200_000
	searchBatch  = 100 // notes whose text one script call searches

	// MaxLimit is the most notes one page of Find holds.
	MaxLimit = 100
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

// Found is one page of the result of Find.
type Found struct {
	Notes      []Note
	Next       string    // empty once every note was searched
	SearchedTo time.Time // the creation date the text search got back to, when it is not finished
	Locked     int       // locked notes the text search had to pass over
	Skipped    int       // notes whose text could not be read
	Total      int       // without text: how many notes there are to list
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

// Find looks for text in note names first and then in the text of the other notes, each newest
// first, until the page is full, nothing is left or its time is up. cursor is the Next of a
// previous page, or empty. Empty text lists the most recently changed notes.
func (c *Client) Find(ctx context.Context, text, folderID string, limit int, cursor string) (Found, error) {
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, MaxLimit)
	if text == "" && cursor != "" {
		return Found{}, paging.ErrCursor // the list of the newest notes has one page
	}
	all, err := c.listNotes(ctx, folderID)
	if err != nil {
		return Found{}, err
	}
	if text != "" {
		return c.search(ctx, all, text, limit, cursor)
	}
	slices.SortStableFunc(all, func(a, b listed) int { return b.Modified.Compare(a.Modified) })
	ns, err := c.describe(ctx, all[:min(limit, len(all))])
	return Found{Notes: ns, Total: len(all)}, err
}

// listed is what one event each reads of every note, which stays fast over thousands of notes.
type listed struct {
	Note
	created time.Time
}

func (c *Client) listNotes(ctx context.Context, folderID string) ([]listed, error) {
	m, err := c.get(ctx, "listNotes", folderID)
	if err != nil {
		return nil, err
	}
	column := func(k string) []any { l, _ := m[k].([]any); return l }
	ids, names, created, changed, locked := column("ids"), column("nnames"), column("ctimes"), column("mtimes"), column("lockeds")
	for _, l := range [][]any{names, created, changed, locked} {
		if len(l) != len(ids) {
			return nil, fmt.Errorf("listNotes: %w", errShape)
		}
	}
	trashed := map[string]bool{}
	for _, id := range strs(m, "trashed") {
		trashed[id] = true
	}
	all := make([]listed, 0, len(ids))
	for i := range ids {
		var n listed
		n.ID, _ = ids[i].(string)
		n.Name, _ = names[i].(string)
		n.created, _ = created[i].(time.Time)
		n.Modified, _ = changed[i].(time.Time)
		n.Locked, _ = locked[i].(bool)
		if !trashed[n.ID] {
			all = append(all, n)
		}
	}
	return all, nil
}

// describe adds the folder and the start of the text. A note that cannot be read keeps what the list said.
func (c *Client) describe(ctx context.Context, picked []listed) ([]Note, error) {
	if len(picked) == 0 {
		return nil, nil
	}
	ids := make([]string, len(picked))
	for i, n := range picked {
		ids[i] = n.ID
	}
	rows, err := c.list(ctx, "describeNotes", ids)
	if err != nil {
		return nil, err
	}
	known := map[string]Note{}
	for _, n := range toNotes(rows) {
		known[n.ID] = n
	}
	out := make([]Note, len(picked))
	for i, n := range picked {
		out[i] = n.Note
		if d, ok := known[n.ID]; ok {
			out[i] = d
		}
	}
	return out, nil
}

// A search goes through the names, then the texts; its cursor starts with which. It goes by the
// date a note was made, not changed, so that an edit between two pages does not change the order.
// An edit of a note's first line, its name, may still move it from one to the other: that note
// can then be missed, or come twice.
const (
	inNames = "n"
	inTexts = "t"
)

func (n listed) position(phase string) paging.Position {
	return paging.Position{At: n.created.Unix(), ID: phase + n.ID}
}

// after keeps the notes that come after a position, newest first.
func after(ns []listed, p paging.Position, phase string) []listed {
	var out []listed
	for _, n := range ns {
		if q := n.position(phase); q.At < p.At || q.At == p.At && q.ID < p.ID {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b listed) int {
		return cmp.Or(b.created.Compare(a.created), strings.Compare(b.ID, a.ID))
	})
	return out
}

func (c *Client) search(ctx context.Context, all []listed, text string, limit int, cursor string) (Found, error) {
	at := paging.Position{At: math.MaxInt64, ID: inNames}
	if cursor != "" {
		var err error
		if at, err = paging.Parse(cursor); err != nil {
			return Found{}, err
		}
		if !strings.HasPrefix(at.ID, inNames) && !strings.HasPrefix(at.ID, inTexts) {
			return Found{}, paging.ErrCursor
		}
	}
	fold := func(s string) string { return strings.ToLower(norm.NFC.String(s)) }
	var named, rest []listed
	for _, n := range all {
		if strings.Contains(fold(n.Name), fold(text)) {
			named = append(named, n)
		} else {
			rest = append(rest, n)
		}
	}
	var res Found
	if strings.HasPrefix(at.ID, inNames) {
		named = after(named, at, inNames)
		page := named[:min(limit, len(named))]
		var err error
		if res.Notes, err = c.describe(ctx, page); err != nil {
			return Found{}, err
		}
		if len(page) < len(named) {
			res.Next = page[limit-1].position(inNames).Cursor()
			return res, nil
		}
		at = paging.Position{At: math.MaxInt64, ID: inTexts}
	}
	rest = after(rest, at, inTexts)

	sctx, cancel := paging.ScanContext(ctx)
	defer cancel()
	end, _ := sctx.Deadline()
	passed, found := 0, false
	var err error
	for passed < len(rest) && len(res.Notes) < limit && !found && sctx.Err() == nil {
		batch := rest[passed:min(passed+searchBatch, len(rest))]
		var hits []Note
		var n, skipped int
		n, hits, skipped, err = c.searchTexts(ctx, end, text, batch, limit-len(res.Notes))
		found = len(hits) > 0
		res.Notes = append(res.Notes, hits...)
		res.Skipped += skipped
		passed += n
		if n < len(batch) {
			break
		}
	}
	if ctx.Err() != nil {
		return Found{}, ctx.Err()
	}
	for _, n := range rest[:passed] {
		if n.Locked {
			res.Locked++
		}
	}
	if passed == len(rest) {
		return res, nil
	}
	if passed > 0 {
		at, res.SearchedTo = rest[passed-1].position(inTexts), rest[passed-1].created
	} else if len(res.Notes) == 0 {
		// Nothing was searched: a page whose cursor stands still would be followed for ever.
		return Found{}, cmp.Or(err, error(context.DeadlineExceeded))
	}
	res.Next = at.Cursor()
	return res, nil
}

// searchTexts looks for text in the notes of batch and says how many of them it went through.
// It looks until end, and has a little longer to answer. A locked note has no text to read.
func (c *Client) searchTexts(ctx context.Context, end time.Time, text string, batch []listed, limit int) (passed int, hits []Note, skipped int, err error) {
	var ids []string
	var at []int // where each of ids is in batch
	for i, n := range batch {
		if !n.Locked {
			ids, at = append(ids, n.ID), append(at, i)
		}
	}
	if len(ids) == 0 {
		return len(batch), nil, 0, nil
	}
	left := max(0, time.Until(end))
	ctx, cancel := context.WithTimeout(ctx, left+5*time.Second)
	defer cancel()
	m, err := c.get(ctx, "searchNotes", text, ids, limit, int(left/time.Second))
	if err != nil {
		return 0, nil, 0, err
	}
	rows, _ := m["hits"].([]any)
	for _, r := range rows {
		row, _ := r.(map[string]any)
		hits = append(hits, toNote(row))
	}
	passed = len(batch)
	if n := int(num(m, "passed")); n < len(ids) {
		passed = at[n]
	}
	return passed, hits, int(num(m, "skipped")), nil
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
