// Package drive browses and changes iCloud Drive files inside a fence: every
// path is relative to iCloud Drive, is checked up front, and is then used only
// through os.Root so nothing can reach outside the drive.
package drive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/native/files"
)

const (
	maxFileBytes = 30 << 20
	maxVisited   = 20000
	maxPathBytes = 4096
	defaultLimit = 100
	maxLimit     = 500
	sfDataless   = 0x40000000
)

// The conditions the tools report to Claude in plain words.
var (
	ErrLinks     = errors.New("links aren't followed")
	ErrBadPath   = errors.New("path must be relative to iCloud Drive, without '..'")
	ErrNotFound  = errors.New("not found")
	ErrExists    = errors.New("already exists; set overwrite to replace it")
	ErrIsFolder  = errors.New("that is a folder")
	ErrNotFolder = errors.New("the parent is not a folder")
	ErrTooBig    = errors.New("file is larger than 30 MB")
	ErrRoot      = errors.New("that is a top-level folder and cannot be changed")
	ErrCross     = errors.New("moving between Desktop, Documents and the rest of iCloud Drive isn't supported")
	ErrDownload  = errors.New("still downloading from iCloud; try again shortly")
	ErrNotFile   = errors.New("not a regular file")
	ErrChanged   = errors.New("the path changed while in use; try again")
	ErrBadCursor = errors.New("bad cursor")
	// ErrNoTrash means the old file could not be moved to the Trash, so a replacement changed nothing.
	ErrNoTrash = errors.New("the old file could not be moved to the Trash, so nothing was changed")
	// ErrTaken means the old file is in the Trash but something else took its place, so the new content was not saved.
	ErrTaken = errors.New("the old file is in the Trash, but something else appeared at that path and the new content was not saved")
	// ErrNotPlaced means the old file is in the Trash and the new content could not be put in its place.
	ErrNotPlaced = errors.New("the old file is in the Trash, and the new content could not be saved in its place")
	ErrNoName    = errors.New("give part of a name to look for")
	// ErrFolderExists means a folder to create is already there.
	ErrFolderExists = errors.New("already exists")
	// ErrNoExclusive means the disk cannot rename without the risk of overwriting, so nothing was tried.
	ErrNoExclusive = errors.New("this disk can't save a file without the risk of overwriting another, so nothing was changed")
)

// PermissionError means macOS denied access to iCloud Drive.
type PermissionError struct{}

func (*PermissionError) Error() string { return "permission denied" }

// MissingPermission names the permission to grant.
func (*PermissionError) MissingPermission() string { return "Full Disk Access" }

// Drive is the fenced view of iCloud Drive.
type Drive struct {
	roots map[string]*os.Root // "" is iCloud Drive; "Desktop" and "Documents" when synced
	trash func(string) (string, error)
	// rename is renameExclusive, replaced in tests.
	rename func(r *os.Root, from, to string) error
}

// New opens iCloud Drive under home. Desktop and Documents are separate roots
// only when iCloud Drive's entries of those names link exactly to the home folders.
func New(home string) (*Drive, error) {
	base := filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs")
	drive, err := os.OpenRoot(base)
	if err != nil {
		return nil, fmt.Errorf("iCloud Drive not available: %w", err)
	}
	d := &Drive{roots: map[string]*os.Root{"": drive}, trash: files.Trash, rename: renameExclusive}
	for _, name := range []string{"Desktop", "Documents"} {
		want := filepath.Join(home, name)
		if dest, err := os.Readlink(filepath.Join(base, name)); err != nil || dest != want {
			continue
		}
		if r, err := os.OpenRoot(want); err == nil {
			d.roots[name] = r
		}
	}
	return d, nil
}

// Entry describes one file or folder.
type Entry struct {
	Name      string
	Path      string
	Folder    bool
	Size      int64
	Modified  time.Time
	CloudOnly bool
}

// Page is one page of a folder listing; Next is empty after the last page.
type Page struct {
	Entries []Entry
	Next    string
}

// Found is the outcome of a search.
type Found struct {
	Entries []Entry
	Partial bool
}

// Written reports what Write did; TrashedTo is where the old file went when it was replaced.
type Written struct {
	Path      string
	Size      int
	Replaced  bool
	TrashedTo string
}

// Deleted reports what Delete did.
type Deleted struct {
	Path      string
	Folder    bool
	TrashedTo string
}

// target is a checked path: a root and a cleaned path inside it.
type target struct {
	root   *os.Root
	prefix string // "Desktop", "Documents" or ""
	rel    string // "." for the root itself
}

func (t target) isRoot() bool { return t.rel == "." }
func (t target) show(rel string) string {
	if rel == "." {
		return t.prefix
	}
	return path.Join(t.prefix, rel)
}

// resolve fences p. With allowEmpty, "" means iCloud Drive itself.
func (d *Drive) resolve(p string, allowEmpty bool) (target, error) {
	if p == "" && allowEmpty {
		return target{root: d.roots[""], rel: "."}, nil
	}
	if p == "" || len(p) > maxPathBytes || strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") {
		return target{}, ErrBadPath
	}
	var parts []string
	for _, c := range strings.Split(p, "/") {
		switch c {
		case "..":
			return target{}, ErrBadPath
		case "", ".":
		default:
			parts = append(parts, c)
		}
	}
	if len(parts) == 0 {
		return target{}, ErrBadPath
	}
	t := target{root: d.roots[""]}
	if r, ok := d.roots[parts[0]]; ok {
		t = target{root: r, prefix: parts[0]}
		parts = parts[1:]
	}
	t.rel = "."
	if len(parts) > 0 {
		t.rel = strings.Join(parts, "/")
	}
	for i := range parts {
		fi, err := t.root.Lstat(strings.Join(parts[:i+1], "/"))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return target{}, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return target{}, ErrLinks
		}
	}
	return t, nil
}

func (d *Drive) entry(t target, rel string, fi fs.FileInfo) Entry {
	e := Entry{Name: fi.Name(), Path: t.show(rel), Folder: fi.IsDir(), Size: fi.Size(), Modified: fi.ModTime()}
	if !e.Folder {
		e.CloudOnly = dataless(fi)
	}
	return e
}

func clamp(limit int) int {
	if limit <= 0 {
		return defaultLimit
	}
	return min(limit, maxLimit)
}

// List returns a page of the folder at p ("" is iCloud Drive itself). Links are left out.
func (d *Drive) List(ctx context.Context, p string, limit int, cursor string) (Page, error) {
	t, err := d.resolve(p, true)
	if err != nil {
		return Page{}, err
	}
	offset := 0
	if cursor != "" {
		if offset, err = strconv.Atoi(cursor); err != nil || offset < 0 {
			return Page{}, ErrBadCursor
		}
	}
	dir, err := t.root.Open(t.rel)
	if err != nil {
		return Page{}, mapErr(err)
	}
	defer func() { _ = dir.Close() }()
	ents, err := dir.ReadDir(-1)
	if err != nil {
		return Page{}, ErrNotFolder
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	limit = clamp(limit)
	var page Page
	seen := 0
	for _, de := range ents {
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		rel, ct := path.Join(t.rel, de.Name()), t
		if de.Type()&fs.ModeSymlink != 0 {
			r, ok := d.roots[de.Name()]
			if !ok || t.prefix != "" || t.rel != "." {
				continue
			}
			rel, ct = ".", target{root: r, prefix: de.Name()}
		}
		seen++
		if seen <= offset {
			continue
		}
		if len(page.Entries) == limit {
			page.Next = strconv.Itoa(seen - 1)
			break
		}
		var fi fs.FileInfo
		if rel == "." {
			fi, err = ct.root.Stat(".")
		} else {
			fi, err = ct.root.Lstat(rel)
		}
		if err != nil {
			continue
		}
		e := d.entry(ct, rel, fi)
		e.Name = de.Name()
		page.Entries = append(page.Entries, e)
	}
	return page, nil
}

// Search finds names containing nameContains (case-insensitive) below under ("" is everything).
func (d *Drive) Search(ctx context.Context, nameContains, under string, limit int) (Found, error) {
	needle := strings.ToLower(nameContains)
	if needle == "" {
		return Found{}, ErrNoName
	}
	t, err := d.resolve(under, true)
	if err != nil {
		return Found{}, err
	}
	starts := []target{t}
	if under == "" {
		for _, n := range []string{"Desktop", "Documents"} {
			if r, ok := d.roots[n]; ok {
				starts = append(starts, target{root: r, prefix: n, rel: "."})
			}
		}
	}
	limit = clamp(limit)
	var out Found
	visited := 0
	for _, st := range starts {
		stop := errors.New("stop")
		err := fs.WalkDir(st.root.FS(), st.rel, func(rel string, de fs.DirEntry, err error) error {
			if cerr := ctx.Err(); cerr != nil {
				out.Partial = true
				return stop
			}
			if err != nil {
				return nil
			}
			if de.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			if visited++; visited > maxVisited {
				out.Partial = true
				return stop
			}
			if rel != "." && strings.Contains(strings.ToLower(de.Name()), needle) {
				if len(out.Entries) == limit {
					out.Partial = true
					return stop
				}
				if fi, err := de.Info(); err == nil {
					out.Entries = append(out.Entries, d.entry(st, rel, fi))
				}
			}
			return nil
		})
		if err != nil && !errors.Is(err, stop) {
			return out, err
		}
		if out.Partial {
			break
		}
	}
	return out, nil
}

// Read opens the file at p for Claude.
func (d *Drive) Read(ctx context.Context, p string) (attach.Result, error) {
	t, err := d.resolve(p, false)
	if err != nil {
		return attach.Result{}, err
	}
	if t.isRoot() {
		return attach.Result{}, ErrIsFolder
	}
	fi, err := t.root.Lstat(t.rel)
	if err != nil {
		return attach.Result{}, mapErr(err)
	}
	if fi.IsDir() {
		return attach.Result{}, ErrIsFolder
	}
	if !fi.Mode().IsRegular() {
		return attach.Result{}, ErrNotFile
	}
	if fi.Size() > maxFileBytes {
		return attach.Result{}, ErrTooBig
	}
	data, err := d.readFile(ctx, t, dataless(fi))
	if err != nil {
		return attach.Result{}, err
	}
	return attach.Open(ctx, data, fi.Name(), "", attach.DefaultLimits())
}

func (d *Drive) readFile(ctx context.Context, t target, cloud bool) ([]byte, error) {
	load := func() ([]byte, error) {
		// Non-blocking so a pipe swapped in after the check cannot hang the open.
		f, err := t.root.OpenFile(t.rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, mapErr(err)
		}
		defer func() { _ = f.Close() }()
		if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
			return nil, ErrNotFile
		}
		b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
		if err == nil && len(b) > maxFileBytes {
			err = ErrTooBig
		}
		return b, err
	}
	if !cloud {
		return load()
	}
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() { b, err := load(); ch <- res{b, err} }()
	select {
	case r := <-ch:
		return r.b, r.err
	case <-ctx.Done():
		return nil, ErrDownload
	}
}

// Write saves data at p. The parent folder must exist. A file it replaces goes to the
// Trash first, and the new content is written beside it beforehand, so one of the two always exists.
func (d *Drive) Write(ctx context.Context, p string, data []byte, overwrite bool) (Written, error) {
	t, err := d.resolve(p, false)
	if err != nil {
		return Written{}, err
	}
	if t.isRoot() {
		return Written{}, ErrRoot
	}
	if len(data) > maxFileBytes {
		return Written{}, ErrTooBig
	}
	if err := ctx.Err(); err != nil {
		return Written{}, err
	}
	dir := path.Dir(t.rel)
	if fi, err := t.root.Stat(dir); err != nil || !fi.IsDir() {
		return Written{}, ErrNotFolder
	}
	replaced, mode := false, fs.FileMode(0o644)
	var old fs.FileInfo
	if fi, err := t.root.Lstat(t.rel); err == nil {
		if fi.IsDir() {
			return Written{}, ErrIsFolder
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return Written{}, ErrLinks
		}
		if !overwrite {
			return Written{}, ErrExists
		}
		replaced, old = true, fi
		if fi.Mode().IsRegular() {
			mode = fi.Mode().Perm()
		}
	}
	var f *os.File
	var tmp string
	for i := 0; ; i++ {
		tmp = path.Join(dir, fmt.Sprintf(".icloud-mcp-%d-%d.tmp", time.Now().UnixNano(), i))
		f, err = t.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil || !errors.Is(err, fs.ErrExist) || i > 5 {
			break
		}
	}
	if err != nil {
		return Written{}, mapErr(err)
	}
	defer func() { _ = t.root.Remove(tmp) }()
	_, werr := f.Write(data)
	if werr = errors.Join(werr, f.Chmod(mode), f.Close()); werr != nil {
		return Written{}, mapErr(werr)
	}
	if !replaced {
		err := d.rename(t.root, tmp, t.rel)
		if errors.Is(err, fs.ErrExist) {
			return Written{}, ErrExists
		}
		if err != nil {
			return Written{}, mapErr(err)
		}
		return Written{Path: t.show(t.rel), Size: len(data)}, nil
	}
	// A disk without the exclusive rename must be found out before the old file leaves.
	ready := strings.TrimSuffix(tmp, ".tmp") + "-ready.tmp"
	if err := d.rename(t.root, tmp, ready); err != nil {
		return Written{}, mapErr(err)
	}
	defer func() { _ = t.root.Remove(ready) }()
	trashedTo, err := d.trashFenced(t, old)
	if err != nil {
		var perm interface{ MissingPermission() string }
		if errors.Is(err, ErrChanged) || errors.As(err, &perm) && perm.MissingPermission() != "" {
			return Written{}, err
		}
		return Written{}, fmt.Errorf("%w: %w", ErrNoTrash, err)
	}
	if err := d.rename(t.root, ready, t.rel); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return Written{}, fmt.Errorf("%w: %w", ErrTaken, err)
		}
		return Written{}, fmt.Errorf("%w: %w", ErrNotPlaced, err)
	}
	return Written{Path: t.show(t.rel), Size: len(data), Replaced: true, TrashedTo: trashedTo}, nil
}

// renameExclusive renames from to to inside r and fails if anything is at to, in one step. There is
// no plain rename to fall back on: that one overwrites.
func renameExclusive(r *os.Root, from, to string) error {
	src, err := r.Open(path.Dir(from))
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := r.Open(path.Dir(to))
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	return unix.RenameatxNp(int(src.Fd()), path.Base(from), int(dst.Fd()), path.Base(to), unix.RENAME_EXCL)
}

// MakeFolder creates one folder at p; the parent must exist.
func (d *Drive) MakeFolder(ctx context.Context, p string) (string, error) {
	t, err := d.resolve(p, false)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if t.isRoot() {
		return "", ErrRoot
	}
	if err := t.root.Mkdir(t.rel, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", ErrFolderExists
		}
		return "", mapErr(err)
	}
	return t.show(t.rel), nil
}

// Move renames from to to inside one root; it never replaces what is there.
func (d *Drive) Move(ctx context.Context, from, to string) (Written, error) {
	src, err := d.resolve(from, false)
	if err != nil {
		return Written{}, err
	}
	dst, err := d.resolve(to, false)
	if err != nil {
		return Written{}, err
	}
	if src.root != dst.root {
		return Written{}, ErrCross
	}
	if src.isRoot() || dst.isRoot() {
		return Written{}, ErrRoot
	}
	if err := ctx.Err(); err != nil {
		return Written{}, err
	}
	sfi, err := src.root.Lstat(src.rel)
	if err != nil {
		return Written{}, mapErr(err)
	}
	err = d.rename(src.root, src.rel, dst.rel)
	if errors.Is(err, fs.ErrExist) {
		return Written{}, ErrExists
	}
	if err != nil {
		return Written{}, mapErr(err)
	}
	return Written{Path: dst.show(dst.rel), Size: int(sfi.Size())}, nil
}

// Delete moves the file or folder at p to the Trash, where it can be recovered.
func (d *Drive) Delete(ctx context.Context, p string) (Deleted, error) {
	t, err := d.resolve(p, false)
	if err != nil {
		return Deleted{}, err
	}
	if t.isRoot() {
		return Deleted{}, ErrRoot
	}
	if err := ctx.Err(); err != nil {
		return Deleted{}, err
	}
	fi, err := t.root.Lstat(t.rel)
	if err != nil {
		return Deleted{}, mapErr(err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return Deleted{}, ErrLinks
	}
	dest, err := d.trashFenced(t, fi)
	if err != nil {
		return Deleted{}, err
	}
	return Deleted{Path: t.show(t.rel), Folder: fi.IsDir(), TrashedTo: dest}, nil
}

// trashFenced trashes t only while it is still the file that was checked (want) and sits inside its root.
func (d *Drive) trashFenced(t target, want fs.FileInfo) (string, error) {
	rootPath, _, err := openPath(t.root, ".")
	if err != nil {
		return "", mapErr(err)
	}
	got, opened, err := openPath(t.root, t.rel)
	if err != nil {
		return "", mapErr(err)
	}
	// Names compare unreliably (case, Unicode form), so the file itself is compared.
	if !sameFile(want, opened) || !strings.HasPrefix(got, rootPath+"/") {
		return "", ErrChanged
	}
	// Trashing by path after the check leaves a small race that NSFileManager cannot close.
	return d.trash(got)
}

// sameFile reports whether a and b are the same device and inode.
func sameFile(a, b fs.FileInfo) bool {
	x, okA := a.Sys().(*syscall.Stat_t)
	y, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && x.Dev == y.Dev && x.Ino == y.Ino
}

// openPath opens rel inside r without following a final link or downloading it, and returns the path and identity of the open file.
func openPath(r *os.Root, rel string) (string, fs.FileInfo, error) {
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_EVTONLY, 0)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	buf := make([]byte, maxPathBytes+1)
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETPATH, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		return "", nil, errno
	}
	n := bytes.IndexByte(buf, 0)
	if n < 0 {
		return "", nil, errors.New("path too long")
	}
	return string(buf[:n]), fi, nil
}

// dataless reports whether fi is an iCloud placeholder whose content is not on this Mac.
func dataless(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Flags&sfDataless != 0
}

func mapErr(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ErrNotFound
	case errors.Is(err, fs.ErrPermission):
		return &PermissionError{}
	case errors.Is(err, errors.ErrUnsupported):
		return ErrNoExclusive
	case strings.Contains(err.Error(), "path escapes"):
		return ErrBadPath
	}
	return err
}
