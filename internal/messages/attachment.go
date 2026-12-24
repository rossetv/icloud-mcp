package messages

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/readlimit"
)

const (
	maxAttachmentBytes = 25 << 20
	maxFileBytes       = 30 << 20 // of a whole file handed over, as for iCloud Drive
)

// heard goes with every transcript, so it is not taken for something typed.
const heard = "a voice message, written down by speech recognition: some words may be wrong"

var (
	// ErrOutside means an attachment's path leaves the Messages attachments folder.
	ErrOutside = errors.New("attachment is outside the Messages attachments folder")
	// ErrNoAttachment means no attachment has that id.
	ErrNoAttachment = errors.New("no such attachment")
	// ErrNotFile means an attachment's path is not a regular file.
	ErrNotFile = errors.New("attachment is not a regular file")
	// ErrNotOnMac means the attachment is listed but its file is not stored here.
	ErrNotOnMac = errors.New("the attachment's file is not on this Mac")
	// ErrTooBig means the file is over the limit for handing it over.
	ErrTooBig = errors.New("attachment is larger than 30 MB")
)

// resolve expands ~ and returns the real path of an attachment file, which
// must lie inside <home>/Library/Messages/Attachments. A missing file gives an
// error satisfying os.ErrNotExist; a path that escapes gives ErrOutside.
func (s *Store) resolve(filename string) (string, error) {
	if filename == "" {
		return "", os.ErrNotExist
	}
	if filename == "~" || strings.HasPrefix(filename, "~/") {
		filename = filepath.Join(s.home, filename[1:])
	}
	root := filepath.Join(s.home, "Library", "Messages", "Attachments")
	p := filepath.Clean(filename)
	if !filepath.IsAbs(p) || !within(root, p) {
		return "", ErrOutside
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	if !within(realRoot, real) {
		return "", ErrOutside
	}
	return real, nil
}

func within(root, p string) bool {
	return strings.HasPrefix(p, root+string(filepath.Separator))
}

func (s *Store) exists(filename string) bool {
	p, err := s.resolve(filename)
	if err != nil {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// Attachment opens one message attachment. A file that is not on this Mac
// comes back as a result with its name, type and size only.
func (s *Store) Attachment(ctx context.Context, id int64) (attach.Result, error) {
	rows, err := s.db.Query(ctx, `SELECT COALESCE(transfer_name,''), COALESCE(mime_type,''), COALESCE(total_bytes,0), COALESCE(filename,''),
 EXISTS(SELECT 1 FROM message_attachment_join j JOIN message m ON m.ROWID=j.message_id WHERE j.attachment_id=a.ROWID AND m.is_audio_message=1),
 (SELECT m.attributedBody FROM message_attachment_join j JOIN message m ON m.ROWID=j.message_id WHERE j.attachment_id=a.ROWID AND m.is_audio_message=1 LIMIT 1)
FROM attachment a WHERE a.ROWID=?`, id)
	if err != nil {
		return attach.Result{}, err
	}
	var name, mime, filename string
	var size, voice int64
	var body []byte
	found := rows.Next()
	if found {
		err = rows.Scan(&name, &mime, &size, &filename, &voice, &body)
	} else {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return attach.Result{}, err
	}
	if !found {
		return attach.Result{}, ErrNoAttachment
	}
	if name == "" {
		name = filepath.Base(filename)
	}
	if voice != 0 {
		if mime == "" {
			mime = "audio/x-caf"
		}
		if t := voiceTranscript(body); t != "" {
			return attach.Result{Kind: attach.Text, Name: name, MIME: mime, Size: int(size), Text: t, Note: heard}, nil
		}
	}
	missing := attach.Result{Kind: attach.Other, Name: name, MIME: mime, Size: int(size), Note: "not on this Mac"}
	p, err := s.resolve(filename)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return missing, nil
	case err != nil:
		return attach.Result{}, err
	}
	f, fi, err := openRegular(p)
	if errors.Is(err, os.ErrNotExist) {
		return missing, nil
	}
	if err != nil {
		return attach.Result{}, err
	}
	defer func() { _ = f.Close() }()
	if fi.Size() > maxAttachmentBytes {
		missing.Note = "too large to open"
		return missing, nil
	}
	data, err := readlimit.ReadUpTo(f, maxAttachmentBytes, fi.Size())
	if err != nil {
		return attach.Result{}, err
	}
	if len(data) > maxAttachmentBytes {
		missing.Note = "too large to open"
		return missing, nil
	}
	if voice != 0 {
		return s.listen(ctx, data, name, mime)
	}
	return attach.Open(ctx, data, name, mime, attach.DefaultLimits())
}

// openRegular opens a resolved path, which must be a regular file.
func openRegular(p string) (*os.File, os.FileInfo, error) {
	// Non-blocking so a pipe in place of the file cannot hang the open.
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = ErrNotFile
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// File is one attachment's whole content, as it is handed to another app.
type File struct {
	Name string // the name it was sent under, chosen by the sender
	Data []byte
	Date time.Time // of the earliest message that carries it; zero when unknown
}

// File returns the attachment with the id Attachment takes, received or sent.
func (s *Store) File(ctx context.Context, id int64) (File, error) {
	rows, err := s.db.Query(ctx, `SELECT COALESCE(transfer_name,''), COALESCE(filename,''),
 COALESCE((SELECT MIN(m.date) FROM message_attachment_join j JOIN message m ON m.ROWID=j.message_id WHERE j.attachment_id=a.ROWID AND m.date>0),0)
FROM attachment a WHERE a.ROWID=?`, id)
	if err != nil {
		return File{}, err
	}
	var name, filename string
	var date int64
	found := rows.Next()
	if found {
		err = rows.Scan(&name, &filename, &date)
	} else {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return File{}, err
	}
	if !found {
		return File{}, ErrNoAttachment
	}
	if name == "" {
		name = filepath.Base(filename)
	}
	p, err := s.resolve(filename)
	if errors.Is(err, os.ErrNotExist) {
		return File{}, ErrNotOnMac
	}
	if err != nil {
		return File{}, err
	}
	f, fi, err := openRegular(p)
	if errors.Is(err, os.ErrNotExist) {
		return File{}, ErrNotOnMac
	}
	if err != nil {
		return File{}, err
	}
	defer func() { _ = f.Close() }()
	if fi.Size() > maxFileBytes {
		return File{}, ErrTooBig
	}
	data, err := readlimit.ReadUpTo(f, maxFileBytes, fi.Size())
	if err != nil {
		return File{}, err
	}
	if len(data) > maxFileBytes {
		return File{}, ErrTooBig
	}
	return File{Name: name, Data: data, Date: s.toTime(date)}, nil
}

// listen gives a voice message as its words. The file itself is not decoded here.
func (s *Store) listen(ctx context.Context, audio []byte, name, mime string) (attach.Result, error) {
	res := attach.Result{Kind: attach.Other, Name: name, MIME: mime, Size: len(audio), Note: "a voice message with no transcript"}
	if s.Transcribe == nil {
		return res, nil
	}
	text, err := s.Transcribe(ctx, audio)
	if err != nil {
		return attach.Result{}, err
	}
	if text == "" {
		res.Note = "a voice message in which no words were heard"
		return res, nil
	}
	res.Kind, res.Text, res.Note = attach.Text, text, heard
	return res, nil
}
