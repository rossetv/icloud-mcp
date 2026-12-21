package messages

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/rossetv/icloud-mcp/internal/attach"
)

const maxAttachmentBytes = 25 << 20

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
	rows, err := s.db.Query(ctx, `SELECT COALESCE(transfer_name,''), COALESCE(mime_type,''), COALESCE(total_bytes,0), COALESCE(filename,'')
FROM attachment WHERE ROWID=?`, id)
	if err != nil {
		return attach.Result{}, err
	}
	var name, mime, filename string
	var size int64
	found := rows.Next()
	if found {
		err = rows.Scan(&name, &mime, &size, &filename)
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
	data, err := readUpTo(f, maxAttachmentBytes, fi.Size())
	if err != nil {
		return attach.Result{}, err
	}
	if len(data) > maxAttachmentBytes {
		missing.Note = "too large to open"
		return missing, nil
	}
	return attach.Open(ctx, data, name, mime, attach.DefaultLimits())
}

// readUpTo reads r to its end, or to limit+1 bytes, into a buffer sized from
// hint so a file of the hinted size is read without the buffer growing. A wrong
// hint only costs growth: the read stays bounded by limit+1.
func readUpTo(r io.Reader, limit, hint int64) ([]byte, error) {
	lr := io.LimitReader(r, limit+1)
	buf := make([]byte, min(max(hint, 0), limit)+1)
	n, err := io.ReadFull(lr, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return buf[:n], nil
	}
	if err != nil {
		return buf[:n], err
	}
	rest, err := io.ReadAll(lr)
	return append(buf, rest...), err
}
