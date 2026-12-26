// Package waiting keeps a file another app has handed over, or Claude has uploaded, until it is sent, attached,
// saved or dropped, or its time is up.
//
// The one-time code is kept only as its SHA-256. No error names a code, a file or a path.
package waiting

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	// UploadBy is how long after its link is made an upload may start.
	UploadBy = 5 * time.Minute
	// TooOld is the age at which a waiting copy should long have gone.
	TooOld = 17 * time.Minute
	// MaxFileBytes is the largest file taken in, the same as the largest read from iCloud Drive.
	MaxFileBytes = 30 << 20

	maxWaiting    = 20
	maxKeptBytes  = 200 << 20
	maxTries      = 5   // that one link allows
	maxNameBytes  = 255 // what the file system takes
	rememberFor   = time.Hour
	sweepInterval = 5 * time.Second
	// Not "icloud-mcp-...": the sweep of staged files removes folders so named.
	folderName = "icloud-mcp.waiting"
)

// What a caller is told when refused.
var (
	ErrTooMany   = errors.New("too many files are already waiting; use one of them, or try again later")
	ErrNoRoom    = errors.New("the files already waiting leave no room for this one; use one of them, or try again later")
	ErrNoLink    = errors.New("this link does not work: it is unknown, already used or expired")
	ErrTooLarge  = errors.New("the file is too large: 30 MiB at most")
	ErrBroken    = errors.New("the file did not arrive whole")
	ErrSlow      = errors.New("the file came too slowly")
	ErrNotSaid   = errors.New("the bytes are not those of the file the link was made for")
	ErrSpent     = errors.New("this link has had its 5 tries; make a new link")
	ErrBadSource = errors.New("the file does not say which app it comes from")
	ErrNotHere   = errors.New("a file is not waiting: it has not arrived, has expired, is in use by another call, or was already sent, attached, saved or dropped")
	ErrChanged   = errors.New("a file changed while it waited, so it was deleted; bring it here again with a new link")

	errStore = errors.New("the file could not be kept")
)

// Status says where a file id stands.
type Status int

const (
	NotThere Status = iota // never made, sent, attached, saved, dropped or failed to arrive: make a new link
	Waiting                // the link is made and the file has not arrived
	Here                   // the file can be sent, attached or saved
	Expired                // its time is up: make a new link
)

// Source is where a file comes from.
type Source struct {
	App   string    // "whatsapp", "archive", "budget" or "icloud", or Claude for its own upload
	Place string    // "mail", "drive" or "messages" when App is "icloud", else empty
	Since time.Time // when the file came into that app; zero when not known
}

// Claude is the Source.App of a file Claude uploaded itself, from none of the owner's apps.
const Claude = "claude"

// Upload is what Claude says of a file before it uploads it. Only that file is taken.
type Upload struct {
	Name   string
	Size   int64
	SHA256 [sha256.Size]byte
}

// File is what is known of a waiting file.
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
	spent // its tries are used up
)

type entry struct {
	File
	state    state
	code     [sha256.Size]byte
	useBy    time.Time // of the code
	upload   *Upload   // nil for a file another app hands over
	deleteAt time.Time // of a sent file
	kept     int64     // bytes of it counted in Store.kept
	tries    int       // that stored nothing
}

// end is when e's time is up; an unused code may have less than a file.
func (e *entry) end() time.Time {
	if e.state == awaiting {
		return e.useBy
	}
	return e.Expires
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
	if Clear(dir) != nil || os.Mkdir(folder, 0o700) != nil {
		return nil, errors.New("the folder for waiting files cannot be prepared")
	}
	return &Store{folder: folder, files: map[string]*entry{}, codes: map[[sha256.Size]byte]*entry{}}, nil
}

// Clear deletes every waiting file under dir. Call it only while no other copy of the program runs.
func Clear(dir string) error { return os.RemoveAll(filepath.Join(dir, folderName)) }

// LogLink writes the line kept about a link and what became of it. It tells links apart without
// holding the code, and says nothing of the file but its size.
func LogLink(log *slog.Logger, code string, upload bool, bytes int64, outcome string) {
	sum := sha256.Sum256([]byte(code))
	kind := "app"
	if upload {
		kind = "public"
	}
	log.Info("upload link", "link", hex.EncodeToString(sum[:6]), "kind", kind, "bytes", bytes, "outcome", outcome)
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

// Old lists the files that arrived TooOld or more before now. It looks at the disk and not at
// what the store knows, to find what was not deleted.
func (s *Store) Old(now time.Time) []string {
	var old []string
	found, _ := filepath.Glob(filepath.Join(s.folder, "*", "*")) // fails only on a bad pattern
	for _, p := range found {
		if info, err := os.Lstat(p); err == nil && now.Sub(info.ModTime()) >= TooOld {
			old = append(old, p)
		}
	}
	return old
}

// Create makes a one-time code for Take and the id by which the file is known afterwards.
func (s *Store) Create() (code, id string, expires time.Time, err error) {
	return s.create(TTL, nil)
}

// CreateUpload is Create for TakeUpload. The code must be used within UploadBy.
func (s *Store) CreateUpload(u Upload) (code, id string, expires time.Time, err error) {
	return s.create(UploadBy, &u)
}

func (s *Store) create(useWithin time.Duration, u *Upload) (code, id string, expires time.Time, err error) {
	var raw [32 + 16]byte
	_, _ = rand.Read(raw[:]) // never fails
	code = base64.RawURLEncoding.EncodeToString(raw[:32])
	id = base64.RawURLEncoding.EncodeToString(raw[32:])

	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	n := 0
	for _, e := range s.files {
		if e.state == claimed || (e.state < claimed && now.Before(e.end())) {
			n++
		}
	}
	if n >= maxWaiting {
		return "", "", time.Time{}, ErrTooMany
	}
	e := &entry{File: File{ID: id, Expires: now.Add(TTL)}, code: sha256.Sum256([]byte(code)), useBy: now.Add(useWithin), upload: u}
	s.files[id] = e
	s.codes[e.code] = e
	return code, id, e.Expires, nil
}

// Take reads the file sent with code. A code stores one file; a try that stores nothing gives it
// back, maxTries times. A try refused for want of room, or by a failure here, is not counted.
func (s *Store) Take(code, name string, from Source, r io.Reader) (File, error) {
	return s.TakeSized(code, name, from, 0, r)
}

// TakeSized is Take for a file whose size is known: room for all of it is held before the code is
// taken, so that files arriving together cannot run out of it half-way.
func (s *Store) TakeSized(code, name string, from Source, size int64, r io.Reader) (File, error) {
	e, err := s.use(code, false, size)
	if err != nil {
		return File{}, err
	}
	if !from.valid() {
		return s.settle(e, File{}, ErrBadSource)
	}
	f, err := s.write(e, name, r)
	f.From = from
	return s.settle(e, f, err)
}

// TakeUpload is Take for a code of CreateUpload. It keeps only the file that was announced.
func (s *Store) TakeUpload(code string, r io.Reader) (File, error) {
	size, err := s.UploadSize(code)
	if err != nil {
		return File{}, err
	}
	e, err := s.use(code, true, size)
	if err != nil {
		return File{}, err
	}
	f, err := s.write(e, e.upload.Name, r)
	if err == nil && (f.Size != e.upload.Size || f.SHA256 != e.upload.SHA256) {
		err = ErrNotSaid
	}
	f.From = Source{App: Claude}
	return s.settle(e, f, err)
}

// UploadSize gives the size an upload code was made for, or the error TakeUpload would refuse the
// code with. The code stays unused.
func (s *Store) UploadSize(code string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.unused(code, true)
	if err != nil {
		return 0, err
	}
	return e.upload.Size, nil
}

// Handed reports whether Take would take code.
func (s *Store) Handed(code string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.unused(code, false)
	return err == nil
}

// settle ends the arrival of a file: it waits, or nothing of it is left and its code is good again.
func (s *Store) settle(e *entry, f File, err error) (File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files[e.ID] != e { // dropped while it arrived
		s.remove(e)
		return File{}, ErrNoLink
	}
	if err != nil {
		s.remove(e)
		if !errors.Is(err, ErrNoRoom) && !errors.Is(err, errStore) {
			e.tries++
		}
		e.state = awaiting
		if e.tries >= maxTries {
			e.state = spent
			err = fmt.Errorf("%w; %w", err, ErrSpent)
		}
		s.codes[e.code] = e
		return File{}, err
	}
	// A file that began in time and ends after it waits from now.
	if now := time.Now(); !now.Before(e.Expires) {
		f.Expires = now.Add(TTL)
	}
	s.kept -= e.kept - f.Size
	e.kept = f.Size
	e.File, e.state = f, here
	f.Path = ""
	return f, nil
}

// use takes a code for the file that is about to arrive, holding room for size bytes of it.
func (s *Store) use(code string, upload bool, size int64) (*entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, err := s.unused(code, upload)
	if err != nil {
		return nil, err
	}
	if s.kept+size > maxKeptBytes {
		return nil, ErrNoRoom
	}
	s.kept += size
	e.kept = size
	delete(s.codes, e.code)
	e.state = receiving
	return e, nil
}

// unused finds what a code still opens at one of the two doors. The caller holds s.mu.
func (s *Store) unused(code string, upload bool) (*entry, error) {
	e := s.codes[sha256.Sum256([]byte(code))]
	switch {
	case e == nil || (e.upload != nil) != upload || !time.Now().Before(e.useBy):
		return nil, ErrNoLink
	case e.state == spent:
		return nil, ErrSpent
	}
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

// write streams r to a file of e's own. Only the goroutine that takes the file touches e.kept while e is receiving.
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
		if size > e.kept && !s.reserve(e, size-e.kept) {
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
		if errors.Is(readErr, os.ErrDeadlineExceeded) {
			return File{}, ErrSlow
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
// stand is negative. Spaces and line breaks stay, and so do the selectors, joiners and tag letters
// that emoji and some scripts are written with, where they do that and nowhere else.
func Visible(s string, stand rune) string {
	runes := []rune(s)
	var out strings.Builder
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if flag := tagFlag(runes[i:]); flag != "" {
			out.WriteString(flag)
			i += utf8.RuneCountInString(flag) - 1
			continue
		}
		if !unicode.IsSpace(r) && unseen(r) && !needed(runes, i) {
			if stand < 0 {
				continue
			}
			r = stand
		}
		out.WriteRune(r)
	}
	return out.String()
}

// tagFlag gives the flag of England, Scotland or Wales that runes start with, or "". Any other tag
// letters would be hidden text.
func tagFlag(runes []rune) string {
	const letters = 7 // the black flag, five letters and the end
	if runes[0] != '\U0001F3F4' || len(runes) < letters {
		return ""
	}
	switch s := string(runes[:letters]); s {
	case "\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F",
		"\U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F",
		"\U0001F3F4\U000E0067\U000E0062\U000E0077\U000E006C\U000E0073\U000E007F":
		return s
	}
	return ""
}

// needed says whether the unseen character at i shapes the visible ones beside it. Two in a row never do.
func needed(runes []rune, i int) bool {
	at := func(i int) rune {
		if i < 0 || i >= len(runes) {
			return 0
		}
		return runes[i]
	}
	before, after := at(i-1), at(i+1)
	// letter is what stands before i, past any marks set on it.
	j := i - 1
	for unicode.Is(unicode.Mn, at(j)) && !unseen(at(j)) {
		j--
	}
	letter := at(j)
	// Bengali and Kannada, for one, put a joiner between a letter and its virama.
	beforeVirama := virama(after) && unicode.IsLetter(letter) && !unseen(letter)
	switch runes[i] {
	case '\ufe0e', '\ufe0f':
		keycap := after == '\u20e3' && strings.ContainsRune("0123456789#*", before)
		return keycap || emoji(before) || unicode.Is(unicode.So, before) && !unseen(before)
	case '\u200d':
		if beforeVirama {
			return true
		}
		if virama(before) {
			return unicode.IsLetter(after) && !unseen(after)
		}
		if before == '\ufe0e' || before == '\ufe0f' {
			before = at(i - 2)
		}
		return emoji(before) && emoji(after)
	case '\u200c':
		return virama(before) || beforeVirama || arabic(letter) && arabic(after)
	}
	return false
}

func emoji(r rune) bool { return unicode.Is(emojis, r) && !unseen(r) }

func arabic(r rune) bool { return unicode.Is(unicode.Arabic, r) && unicode.IsLetter(r) }

// virama is the sign that takes the vowel from a letter, in the scripts of India and Sri Lanka.
func virama(r rune) bool {
	return strings.ContainsRune("\u094d\u09cd\u0a4d\u0acd\u0b4d\u0bcd\u0c4d\u0ccd\u0d4d\u0dca", r)
}

func unseen(r rune) bool {
	// Printable as Go has it, yet blank or ignored on screen: the last two are the empty Braille
	// cell and the empty note head.
	// An emoji newer than Go's tables is not printable as Go has it.
	return !unicode.IsPrint(r) && !unicode.Is(emojis, r) || unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) ||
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
	name = strings.TrimLeft(strings.Join(strings.Fields(name), " "), ". ")
	if name == "" {
		ending := endings[contentType]
		if ending == "" {
			ending = ".bin"
		}
		return "file" + ending
	}
	// Visible comes last: SafeName and the cut can take away what a joiner stood beside.
	return Visible(strings.TrimRight(cutName(mailapp.SafeName(name)), " "), '_')
}

func cutName(name string) string {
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
	case e == nil || e.state == claimed || e.state == sent || e.state == spent:
		return File{}, NotThere
	case e.state == expired || !time.Now().Before(e.end()):
		return File{ID: id, Expires: e.Expires}, Expired
	case e.state == here:
		f := e.File
		f.Path = ""
		return f, Here
	}
	return File{ID: id, Expires: e.Expires}, Waiting
}

// Claim hands the files to one caller, all or none, with the path of each, after checking that each
// is still what arrived. The caller must Finish or Release every one.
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

// Release puts a claimed file back to waiting, for a caller that could not use it.
func (s *Store) Release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.files[id]; e != nil && e.state == claimed {
		e.state = here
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
		case (e.state == awaiting || e.state == here) && !now.Before(e.end()):
			s.remove(e)
			delete(s.codes, e.code)
			e.state = expired
		case (e.state == expired || e.state == spent) && now.Sub(e.Expires) > rememberFor:
			delete(s.files, id)
			delete(s.codes, e.code)
		}
	}
}
