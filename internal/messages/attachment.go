package messages

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/readlimit"
)

const maxAttachmentBytes = 25 << 20

// heard goes with every transcript, so it is not taken for something typed.
const heard = "a voice message, written down by speech recognition: some words may be wrong"

var (
	// ErrOutside means an attachment's path leaves the Messages attachments folder.
	ErrOutside = errors.New("attachment is outside the Messages attachments folder")
	// ErrNoAttachment means no attachment has that id.
	ErrNoAttachment = errors.New("no such attachment")
	// ErrNotFile means an attachment's path is not a regular file.
	ErrNotFile = errors.New("attachment is not a regular file")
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
	// Non-blocking so a pipe in place of the file cannot hang the open.
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return missing, nil
	}
	if err != nil {
		return attach.Result{}, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return attach.Result{}, err
	}
	if !fi.Mode().IsRegular() {
		return attach.Result{}, ErrNotFile
	}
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
