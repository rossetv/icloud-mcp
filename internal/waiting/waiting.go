// Package waiting keeps a file another app has handed over until the person says whether to send it.
//
// The one-time code is kept only as its SHA-256. No error names a code, a file or a path.
package waiting

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rossetv/icloud-mcp/internal/mailapp"
)

const (
	// TTL is how long after its link is made a file may wait.
	TTL = 15 * time.Minute
	// MaxFileBytes is the largest file taken in, the same as the largest read from iCloud Drive.
	MaxFileBytes = 30 << 20

	maxWaiting    = 20
	maxKeptBytes  = 200 << 20
	maxNameBytes  = 255 // what the file system takes
	rememberFor   = time.Hour
	sweepInterval = 5 * time.Second
	// Not "icloud-mcp-...": the sweep of staged files removes folders so named.
	folderName = "icloud-mcp.waiting"
)

// What a caller is told when refused.
var (
	ErrTooMany   = errors.New("too many files are already waiting; send or drop one, or try again later")
	ErrNoRoom    = errors.New("the files already waiting leave no room for this one; send or drop one, or try again later")
	ErrNoLink    = errors.New("this link does not work: it is unknown, already used or expired")
	ErrTooLarge  = errors.New("the file is too large: 30 MiB at most")
	ErrBroken    = errors.New("the file did not arrive whole; make a new link")
	ErrBadSource = errors.New("the file does not say which app it comes from")
	ErrNotHere   = errors.New("a file is not waiting to be sent: it has not arrived, has expired, or was already sent or dropped")
	ErrChanged   = errors.New("a file changed while it waited, so it was deleted; hand it over again")

	errStore = errors.New("the file could not be kept")
)

// Status says where a file id stands.
type Status int

const (
	NotThere Status = iota // never made, sent, dropped or failed to arrive: make a new link
	Waiting                // the link is made and the file has not arrived
	Here                   // the file can be sent
	Expired                // its time is up: make a new link
)

// Source is where a file comes from.
type Source struct {
	App   string    // "whatsapp", "archive", "budget" or "icloud"
	Place string    // "mail", "drive" or "messages" when App is "icloud", else empty
	Since time.Time // when the file came into that app; zero when not known
}

// File is what is known of a handed-over file.
type File struct {
	ID      string
	Expires time.Time
	// The rest is set once the file is here.
	Name   string
	From   Source
	Size   int64
	Type   string // content type read from the content
	SHA256 [sha256.Size]byte
	Path   string // set only by Claim
}

type state int

const (
	awaiting state = iota
	receiving
	here
	claimed
	sent // kept a little longer for an app that reads it late
	expired
)

type entry struct {
	File
	state    state
	code     [sha256.Size]byte
	deleteAt time.Time // of a sent file
	kept     int64     // bytes of it counted in Store.kept
}

// Store holds the waiting files. It is safe for concurrent use.
type Store struct {
	folder string

	mu    sync.Mutex
	files map[string]*entry
	codes map[[sha256.Size]byte]*entry // only the unused ones
	kept  int64
}

// New empties and remakes its own folder under dir. Call it only while no other copy of the program
// runs, and run Run beside it.
func New(dir string) (*Store, error) {
	folder := filepath.Join(dir, folderName)
	if os.RemoveAll(folder) != nil || os.Mkdir(folder, 0o700) != nil {
		return nil, errors.New("the folder for handed-over files cannot be prepared")
	}
	return &Store{folder: folder, files: map[string]*entry{}, codes: map[[sha256.Size]byte]*entry{}}, nil
}

// Run deletes what is out of time until ctx ends.
func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweep()
		}
	}
}

// Create makes a one-time code for Take and the id by which the file is known afterwards.
func (s *Store) Create() (code, id string, expires time.Time, err error) {
	var raw [32 + 16]byte
	_, _ = rand.Read(raw[:]) // never fails
	code = base64.RawURLEncoding.EncodeToString(raw[:32])
	id = base64.RawURLEncoding.EncodeToString(raw[32:])

	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	n := 0
	for _, e := range s.files {
		if e.state == claimed || (e.state < claimed && now.Before(e.Expires)) {
			n++
		}
	}
	if n >= maxWaiting {
		return "", "", time.Time{}, ErrTooMany
	}
	e := &entry{File: File{ID: id, Expires: now.Add(TTL)}, code: sha256.Sum256([]byte(code))}
	s.files[id] = e
	s.codes[e.code] = e
	return code, id, e.Expires, nil
}

// Take reads the file sent with code. The code works once, whether or not the file arrives whole.
func (s *Store) Take(code, name string, from Source, r io.Reader) (File, error) {
	e, err := s.use(sha256.Sum256([]byte(code)))
	if err != nil {
		return File{}, err
	}
	var f File
	switch {
	case !from.valid():
		err = ErrBadSource
	default:
		f, err = s.write(e, name, r)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.files[e.ID] != e: // dropped while it arrived
		err = ErrNoLink
		s.remove(e)
	case !time.Now().Before(e.Expires):
		err = ErrNoLink
		s.remove(e)
		e.state = expired
	case err != nil:
		s.remove(e)
		delete(s.files, e.ID)
	default:
		f.From = from
		e.File, e.state = f, here
		f.Path = ""
		return f, nil
	}
	return File{}, err
}

func (s *Store) use(code [sha256.Size]byte) (*entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.codes[code]
	if e == nil || !time.Now().Before(e.Expires) {
		return nil, ErrNoLink
	}
	delete(s.codes, code)
	e.state = receiving
	return e, nil
}

func (s Source) valid() bool {
	switch s.App {
	case "whatsapp", "archive", "budget":
		return s.Place == ""
	case "icloud":
		return s.Place == "mail" || s.Place == "drive" || s.Place == "messages"
	}
	return false
}

func (s *Store) dir(id string) string { return filepath.Join(s.folder, id) }

// write streams r to a file of e's own. Only Take's goroutine touches e.kept while e is receiving.
func (s *Store) write(e *entry, name string, r io.Reader) (File, error) {
	// MkdirAll: the system may clear an idle temporary folder away.
	if os.MkdirAll(s.dir(e.ID), 0o700) != nil {
		return File{}, errStore
	}
	// The name may depend on the content, so the file is named once it is in.
	tmp, err := os.CreateTemp(s.dir(e.ID), "arriving-*")
	if err != nil {
		return File{}, errStore
	}
	defer func() { _ = tmp.Close() }()

	sum := sha256.New()
	var head []byte
	var size int64
	buf := make([]byte, 32<<10)
	for {
		n, readErr := r.Read(buf)
		if size += int64(n); size > MaxFileBytes {
			return File{}, ErrTooLarge
		}
		if !s.reserve(e, int64(n)) {
			return File{}, ErrNoRoom
		}
		head = append(head, buf[:min(n, 512-len(head))]...)
		sum.Write(buf[:n])
		if _, err := tmp.Write(buf[:n]); err != nil {
			return File{}, errStore
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return File{}, ErrBroken
		}
	}
	if size == 0 {
		return File{}, ErrBroken
	}
	f := File{ID: e.ID, Expires: e.Expires, Size: size, Type: contentType(head)}
	sum.Sum(f.SHA256[:0])
	f.Name = cleanName(name, f.Type)
	f.Path = filepath.Join(s.dir(e.ID), f.Name)
	if tmp.Close() != nil || os.Rename(tmp.Name(), f.Path) != nil {
		return File{}, errStore
	}
	return f, nil
}

func (s *Store) reserve(e *entry, n int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kept+n > maxKeptBytes {
		return false
	}
	s.kept += n
	e.kept += n
	return true
}

// remove deletes what e has on disk. The caller holds s.mu.
func (s *Store) remove(e *entry) {
	_ = os.RemoveAll(s.dir(e.ID)) // a leftover goes at the next start
	s.kept -= e.kept
	e.kept = 0
}

func contentType(head []byte) string {
	// HEIC is unknown to DetectContentType.
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		switch string(head[8:12]) {
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1", "heif":
			return "image/heic"
		}
	}
	t, _, _ := strings.Cut(http.DetectContentType(head), ";")
	return t
}

var endings = map[string]string{
	"application/pdf": ".pdf", "image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif",
	"image/webp": ".webp", "image/heic": ".heic", "video/mp4": ".mp4", "audio/mpeg": ".mp3",
	"application/ogg": ".ogg", "application/zip": ".zip", "text/plain": ".txt",
}

// Visible gives s with stand in place of every character a reader cannot see, or without it when
// stand is negative. Spaces and line breaks stay, and so do the joiner and the two selectors that
// emoji are made of, one at a time, the joiner only between two characters that can be seen.
func Visible(s string, stand rune) string {
	var seen, selected bool // what stands before: a visible character, or one with its selector
	runes := []rune(s)
	joins := func(i int) bool { return i+1 < len(runes) && !unicode.IsSpace(runes[i+1]) && !unseen(runes[i+1]) }
	var out strings.Builder
	for i, r := range runes {
		switch {
		case unicode.IsSpace(r):
			seen, selected = false, false
		case !unseen(r):
			seen, selected = true, false
		case seen && (r == '\ufe0e' || r == '\ufe0f'):
			seen, selected = false, true
		case (seen || selected) && r == '\u200d' && joins(i):
			seen, selected = false, false
		default:
			seen, selected = false, false
			if stand < 0 {
				continue
			}
			r = stand
		}
		out.WriteRune(r)
	}
	return out.String()
}

func unseen(r rune) bool {
	// Printable as Go has it, yet blank or ignored on screen: the last two are the empty Braille
	// cell and the empty note head.
	return !unicode.IsPrint(r) || unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) ||
		r == '\u2800' || r == '\U0001D159'
}

// cleanName gives the name the person is shown and the file is sent under.
func cleanName(name, contentType string) string {
	name = strings.Map(func(r rune) rune {
		// These could break the line of a question, or make a name read backwards in it.
		if unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp) {
			return '_'
		}
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(name, "_"))
	// A question shows a run of spaces as one.
	name = strings.Join(strings.Fields(name), " ")
	if strings.TrimLeft(name, ".") == "" {
		ending := endings[contentType]
		if ending == "" {
			ending = ".bin"
		}
		return "file" + ending
	}
	// After SafeName, which can strip what a joiner followed.
	name = Visible(mailapp.SafeName(name), '_')
	if len(name) <= maxNameBytes {
		return name
	}
	ending := filepath.Ext(name)
	if len(ending) > 20 {
		ending = ""
	}
	cut := maxNameBytes - len(ending)
	for !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut] + ending
}

// Lookup tells where id stands. The File is filled as far as is known.
func (s *Store) Lookup(id string) (File, Status) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.files[id]
	switch {
	case e == nil || e.state == claimed || e.state == sent:
		return File{}, NotThere
	case e.state == expired || !time.Now().Before(e.Expires):
		return File{ID: id, Expires: e.Expires}, Expired
	case e.state == here:
		f := e.File
		f.Path = ""
		return f, Here
	}
	return File{ID: id, Expires: e.Expires}, Waiting
}

// Claim hands the files to one caller, all or none, with the path of each, after checking that each
// is still what arrived. The caller must Finish every one.
func (s *Store) Claim(ids ...string) ([]File, error) {
	taken, err := s.claim(ids)
	if err != nil {
		return nil, err
	}
	var changed []*entry
	for _, e := range taken {
		// No lock: nothing else writes to a claimed entry's File.
		if !unchanged(e.File) {
			changed = append(changed, e)
		}
	}
	files := make([]File, len(taken))
	for i, e := range taken {
		files[i] = e.File
	}
	if changed == nil {
		return files, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range taken {
		e.state = here
	}
	for _, e := range changed {
		s.remove(e)
		delete(s.files, e.ID)
	}
	return nil, ErrChanged
}

func (s *Store) claim(ids []string) ([]*entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var taken []*entry
	for _, id := range ids {
		e := s.files[id]
		// An id named twice is refused here too: the first naming claimed it.
		if e == nil || e.state != here || !now.Before(e.Expires) {
			for _, t := range taken {
				t.state = here
			}
			return nil, ErrNotHere
		}
		e.state = claimed
		taken = append(taken, e)
	}
	if taken == nil {
		return nil, ErrNotHere
	}
	return taken, nil
}

func unchanged(f File) bool {
	in, err := os.Open(f.Path)
	if err != nil {
		return false
	}
	defer func() { _ = in.Close() }()
	sum := sha256.New()
	_, err = io.Copy(sum, in)
	return err == nil && bytes.Equal(sum.Sum(nil), f.SHA256[:])
}

// Finish deletes a claimed file, however the send ended. An app that reads the file after the call
// returns is given keep to do so, never past the file's own time.
func (s *Store) Finish(id string, keep time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.files[id]
	if e == nil || e.state != claimed {
		return
	}
	now := time.Now()
	e.state, e.deleteAt = sent, now.Add(keep)
	if e.deleteAt.After(e.Expires) {
		e.deleteAt = e.Expires
	}
	if !now.Before(e.deleteAt) {
		s.remove(e)
		delete(s.files, id)
	}
}

// Drop forgets id and deletes its file, unless it is being sent or was sent.
func (s *Store) Drop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.files[id]
	if e == nil || e.state == claimed || e.state == sent {
		return
	}
	delete(s.files, id)
	delete(s.codes, e.code)
	if e.state != receiving { // Take removes what it is still writing
		s.remove(e)
	}
}

func (s *Store) sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, e := range s.files {
		switch {
		case e.state == sent && !now.Before(e.deleteAt):
			s.remove(e)
			delete(s.files, id)
		case (e.state == awaiting || e.state == here) && !now.Before(e.Expires):
			s.remove(e)
			delete(s.codes, e.code)
			e.state = expired
		case e.state == expired && now.Sub(e.Expires) > rememberFor:
			delete(s.files, id)
		}
	}
}
