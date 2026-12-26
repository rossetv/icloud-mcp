// Package drive browses and changes iCloud Drive files inside a fence: every
// path is relative to iCloud Drive, is checked up front, and is then used only
// through os.Root so nothing can reach outside the drive.
package drive

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/native/files"
	"github.com/rossetv/icloud-mcp/internal/paging"
	"github.com/rossetv/icloud-mcp/internal/readlimit"
)

const (
	maxFileBytes = 30 << 20
	maxPathBytes = 4096
	defaultLimit = 100
	maxLimit     = 500
	sfDataless   = 0x40000000
	// attrCmnAddedTime is ATTR_CMN_ADDEDTIME, when a file was added to its folder.
	attrCmnAddedTime = 0x10000000
	staleTemp        = 10 * time.Minute
	// maxSameName is how many files of one name the Trash takes.
	maxSameName  = 10000
	maxNameBytes = 255
)

// The conditions the tools report to Claude in plain words.
var (
	ErrLinks     = errors.New("links aren't followed")
	ErrBadPath   = errors.New("path must be relative to iCloud Drive, without '..'")
	ErrNotFound  = errors.New("not found")
	ErrExists    = errors.New("already exists; set overwrite to replace it")
	ErrIsFolder  = errors.New("that is a folder")
	ErrNotFolder = errors.New("the parent is not a folder")
	// ErrNotAFolder means a folder was asked for and a file was given.
	ErrNotAFolder = errors.New("that is not a folder")
	// ErrIntoItself means a folder was asked to move inside itself.
	ErrIntoItself = errors.New("a folder can't be moved into itself")
	ErrTooBig     = errors.New("file is larger than 30 MB")
	ErrRoot       = errors.New("that is a top-level folder and cannot be changed")
	ErrCross      = errors.New("moving between Desktop, Documents and the rest of iCloud Drive isn't supported")
	ErrDownload   = errors.New("still downloading from iCloud; try again shortly")
	ErrNotFile    = errors.New("not a regular file")
	// ErrNotFetched means a file or folder is only in iCloud and macOS did not fetch it.
	ErrNotFetched = errors.New("only in iCloud and could not be fetched now; try again in a minute, or open it once on the Mac")
	ErrChanged    = errors.New("the path changed while in use; try again")
	ErrBadCursor  = errors.New("bad cursor")
	// ErrNoTrash means the old file could not be moved to the Trash, so a replacement changed nothing.
	ErrNoTrash = errors.New("the old file could not be moved to the Trash, so nothing was changed")
	// ErrTrashRefused means macOS kept a file or folder out of the Trash both ways, so it is where it was.
	ErrTrashRefused = errors.New("macOS refused to move it to the Trash, so nothing was changed")
	// ErrNoTrashFolder means there is no Trash to move a file to. The app cannot make one: the folder it belongs in is iCloud's.
	ErrNoTrashFolder = errors.New("iCloud Drive has no Trash folder on this Mac, so nothing was changed")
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
	home, base string
	main       *os.Root // iCloud Drive itself

	mu     sync.Mutex
	synced map[string]*os.Root // "Desktop" and "Documents", once found linked to the home folders

	// downloads bounds reads waiting on iCloud; a timed-out read keeps its slot until it ends.
	downloads chan struct{}

	trash func(string) (string, error)
	// dataless is onlyInCloud, replaced in tests.
	dataless func(fs.FileInfo) bool
	// scanContext ends when a search must stop.
	scanContext func(context.Context) (context.Context, context.CancelFunc)
	// rename is renameExclusive, replaced in tests.
	rename func(r *os.Root, from, to string) error
	// stampAdded is setAddedNow, replaced in tests.
	stampAdded func(r *os.Root, rel string) error
}

// New opens iCloud Drive under home. Desktop and Documents are separate roots
// only when iCloud Drive's entries of those names link exactly to the home folders;
// that link is read on every call, so turning the sync on or off needs no restart.
func New(home string) (*Drive, error) {
	base := filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs")
	drive, err := os.OpenRoot(base)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return nil, &PermissionError{}
		}
		return nil, fmt.Errorf("iCloud Drive not available: %w", err)
	}
	return &Drive{
		home: home, base: base, main: drive, synced: map[string]*os.Root{},
		downloads: make(chan struct{}, 4), trash: files.Trash, rename: renameExclusive,
		stampAdded:  setAddedNow,
		scanContext: paging.ScanContext, dataless: onlyInCloud,
	}, nil
}

// syncedRoot returns the home folder iCloud Drive links name to, or nil when it does not.
// The error is a permission one when macOS refuses the folder.
func (d *Drive) syncedRoot(name string) (*os.Root, error) {
	if name != "Desktop" && name != "Documents" {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	want := filepath.Join(d.home, name)
	linked := false
	if dest, err := os.Readlink(filepath.Join(d.base, name)); err == nil && dest == want {
		linked = true
	}
	if r, ok := d.synced[name]; ok {
		if linked {
			return r, nil
		}
		// Not closed: a call in flight may still hold it, and Go closes an unreachable root itself.
		delete(d.synced, name)
	}
	if !linked {
		return nil, nil
	}
	r, err := os.OpenRoot(want)
	if err != nil {
		return nil, mapErr(err)
	}
	d.synced[name] = r
	return r, nil
}

// Entry describes one file or folder.
type Entry struct {
	Name      string
	Path      string
	Folder    bool
	Size      int64
	Modified  time.Time
	CloudOnly bool
	// Unavailable says why a folder listed here cannot be opened, naming the permission to grant.
	Unavailable string
}

// Page is one page of a folder listing; Next is empty after the last page.
type Page struct {
	Entries []Entry
	Next    string
}

// Found is one page of a search, in order of path.
type Found struct {
	Entries    []Entry
	Next       string   // empty once everything was searched
	SearchedTo string   // with Next: the path the search got to
	Unreadable []string // folders that could not be opened, so nothing in them was searched
	InCloud    []string // folders that are not on this Mac, so nothing in them was searched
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
		return target{root: d.main, rel: "."}, nil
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
	t := target{root: d.main}
	r, err := d.syncedRoot(parts[0])
	if err != nil {
		return target{}, err
	}
	if r != nil {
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
			return target{}, mapErr(err)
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
		e.CloudOnly = d.dataless(fi)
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
	dir, err := openFolder(t.root, t.rel)
	if err != nil {
		if errors.Is(err, syscall.ENOTDIR) {
			return Page{}, ErrNotAFolder
		}
		return Page{}, mapErr(err)
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		if fi, serr := dir.Stat(); serr == nil && !fi.IsDir() {
			return Page{}, ErrNotAFolder
		}
		return Page{}, mapErr(err)
	}
	sort.Strings(names)
	limit = clamp(limit)
	var page Page
	seen := 0
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		rel, ct := path.Join(t.rel, name), t
		fi, err := t.root.Lstat(rel)
		if err != nil {
			continue
		}
		var denied error
		if fi.Mode()&fs.ModeSymlink != 0 {
			if t.prefix != "" || t.rel != "." {
				continue
			}
			r, rerr := d.syncedRoot(name)
			if r == nil && rerr == nil {
				continue
			}
			denied = rerr
			rel, ct = ".", target{root: r, prefix: name}
			if r != nil {
				if fi, err = r.Stat("."); err != nil {
					continue
				}
			}
		}
		seen++
		if seen <= offset {
			continue
		}
		if len(page.Entries) == limit {
			page.Next = strconv.Itoa(seen - 1)
			break
		}
		if denied != nil {
			page.Entries = append(page.Entries, Entry{Name: name, Path: name, Folder: true, Unavailable: unavailable(denied)})
			continue
		}
		e := d.entry(ct, rel, fi)
		e.Name = name
		page.Entries = append(page.Entries, e)
	}
	return page, nil
}

// Search finds names containing nameContains (case-insensitive) below under ("" is everything), until
// the page is full, nothing is left or its time is up. cursor is the Next of a previous page, or empty.
func (d *Drive) Search(ctx context.Context, nameContains, under string, limit int, cursor string) (Found, error) {
	fold := func(s string) string { return strings.ToLower(norm.NFC.String(s)) }
	needle := fold(nameContains)
	if needle == "" {
		return Found{}, ErrNoName
	}
	t, err := d.resolve(under, true)
	if err != nil {
		return Found{}, err
	}
	starts := []string{""}
	if under == "" {
		starts = append(starts, "Desktop", "Documents")
	}
	// The cursor is the last path the search went past, and which of starts that is in.
	var cur paging.Position
	if cursor != "" {
		if cur, err = paging.Parse(cursor); err != nil {
			return Found{}, err
		}
		if cur.At < 0 || cur.At >= int64(len(starts)) || !fs.ValidPath(cur.ID) {
			return Found{}, paging.ErrCursor
		}
	}
	var out Found
	limit = clamp(limit)
	sctx, cancel := d.scanContext(ctx)
	defer cancel()
	stop := errors.New("stop")
	reached, shown := cur, ""
	search := func(k int64, st target) error {
		from := ""
		if k == cur.At {
			from = cur.ID
		}
		return fs.WalkDir(st.root.FS(), st.rel, func(rel string, de fs.DirEntry, err error) error {
			if sctx.Err() != nil {
				return stop
			}
			if err != nil {
				// A folder that cannot be read is skipped; the one the search starts in is the answer.
				if rel == st.rel && k == 0 {
					return mapErr(err)
				}
				out.Unreadable = append(out.Unreadable, st.show(rel))
				return nil
			}
			// Listing a folder that is not on this Mac waits for iCloud, for longer than a search may take.
			goIn := func() error {
				if !de.IsDir() {
					return nil
				}
				if fi, err := de.Info(); err != nil || !d.dataless(fi) {
					return nil
				}
				if rel != from { // the page that ended here has named it
					out.InCloud = append(out.InCloud, st.show(rel))
				}
				return fs.SkipDir
			}
			if rel == "." || strings.HasPrefix(from+"/", rel+"/") {
				return goIn()
			}
			if from != "" && slices.Compare(strings.Split(rel, "/"), strings.Split(from, "/")) < 0 {
				if de.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if de.Type()&fs.ModeSymlink == 0 && strings.Contains(fold(de.Name()), needle) {
				if len(out.Entries) == limit {
					return stop
				}
				if fi, err := de.Info(); err == nil {
					out.Entries = append(out.Entries, d.entry(st, rel, fi))
				}
			}
			reached, shown = paging.Position{At: k, ID: rel}, st.show(rel)
			return goIn()
		})
	}
	for k, name := range starts {
		k := int64(k)
		if k < cur.At {
			continue
		}
		st := t
		if name != "" {
			r, err := d.syncedRoot(name)
			if err != nil {
				out.Unreadable = append(out.Unreadable, name)
			}
			if r == nil {
				continue
			}
			st = target{root: r, prefix: name, rel: "."}
		}
		err := search(k, st)
		if errors.Is(err, stop) {
			if ctx.Err() != nil {
				return Found{}, ctx.Err()
			}
			if reached == cur {
				return Found{}, sctx.Err() // a page whose cursor stands still would be followed for ever
			}
			out.Next, out.SearchedTo = reached.Cursor(), shown
			return out, nil
		}
		if err != nil {
			return Found{}, err
		}
	}
	return out, nil
}

// Read opens the file at p for Claude.
func (d *Drive) Read(ctx context.Context, p string) (attach.Result, error) {
	data, name, err := d.File(ctx, p)
	if err != nil {
		return attach.Result{}, err
	}
	return attach.Open(ctx, data, name, "", attach.DefaultLimits())
}

// File returns the content and the name of the file at p.
func (d *Drive) File(ctx context.Context, p string) (data []byte, name string, err error) {
	data, name, _, err = d.FileSince(ctx, p)
	return data, name, err
}

// FileSince is File, with the time the file came into iCloud Drive: when it was
// added to its folder, or the newer of its creation and modification where macOS
// does not say. A move or a rename by Move counts as being added.
func (d *Drive) FileSince(ctx context.Context, p string) (data []byte, name string, since time.Time, err error) {
	t, fi, err := d.file(p)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	if data, err = d.readFile(ctx, t, d.dataless(fi)); err != nil {
		return nil, "", time.Time{}, err
	}
	return data, fi.Name(), cameIn(t), nil
}

// CopyTo makes the new file dst hold what the file at p holds, as CloneFile does, and gives its size.
func (d *Drive) CopyTo(ctx context.Context, p, dst string) (size int64, err error) {
	t, fi, err := d.file(p)
	if err != nil {
		return 0, err
	}
	err = d.fetch(ctx, d.dataless(fi), func() error {
		f, _, err := openFile(t)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		size, err = CloneFile(f, dst)
		return err
	})
	if err != nil {
		return 0, err // a fetch given up on may still write size
	}
	return size, nil
}

// CloneFile makes dst, which must not exist, a private copy of src that needs no memory for the
// content: a clone where the disk can. It gives the size, and refuses a file that is too large.
func CloneFile(src *os.File, dst string) (int64, error) {
	if unix.Fclonefileat(int(src.Fd()), unix.AT_FDCWD, dst, 0) == nil {
		// A clone takes the flags and the mode along, and a locked file could not be removed.
		if err := errors.Join(unix.Chflags(dst, 0), os.Chmod(dst, 0o600)); err != nil {
			return 0, err
		}
	} else {
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return 0, err
		}
		_, err = io.Copy(out, io.LimitReader(src, maxFileBytes+1))
		if err := errors.Join(err, out.Close()); err != nil {
			return 0, err
		}
	}
	fi, err := os.Lstat(dst)
	if err != nil {
		return 0, err
	}
	if fi.Size() > maxFileBytes {
		return 0, errors.Join(ErrTooBig, os.Remove(dst))
	}
	return fi.Size(), nil
}

// file finds the file at p that may be read.
func (d *Drive) file(p string) (target, fs.FileInfo, error) {
	t, err := d.resolve(p, false)
	if err != nil {
		return t, nil, err
	}
	if t.isRoot() {
		return t, nil, ErrIsFolder
	}
	fi, err := t.root.Lstat(t.rel)
	if err != nil {
		return t, nil, mapErr(err)
	}
	if fi.IsDir() {
		return t, nil, ErrIsFolder
	}
	if !fi.Mode().IsRegular() {
		return t, nil, ErrNotFile
	}
	if fi.Size() > maxFileBytes {
		return t, nil, ErrTooBig
	}
	return t, fi, nil
}

func openFile(t target) (*os.File, fs.FileInfo, error) {
	// Non-blocking so a pipe swapped in after the check cannot hang the open.
	f, err := t.root.OpenFile(t.rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, mapErr(err)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrNotFile
	}
	return f, fi, nil
}

func (d *Drive) readFile(ctx context.Context, t target, cloud bool) ([]byte, error) {
	var b []byte
	err := d.fetch(ctx, cloud, func() error {
		f, fi, err := openFile(t)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		b, err = readlimit.ReadUpTo(f, maxFileBytes, fi.Size())
		if err == nil && len(b) > maxFileBytes {
			err = ErrTooBig
		}
		return err
	})
	if err != nil {
		return nil, err // a fetch given up on may still write b
	}
	return b, nil
}

// fetch runs load, which reads a file. For one that is only in iCloud it first lets macOS fetch it,
// and gives up when ctx ends.
func (d *Drive) fetch(ctx context.Context, cloud bool, load func() error) error {
	if !cloud {
		return load()
	}
	select {
	case d.downloads <- struct{}{}:
	case <-ctx.Done():
		return ErrDownload
	}
	ch := make(chan error, 1)
	go func() {
		defer func() { <-d.downloads }()
		err := files.MayFetch()
		if err == nil {
			err = load()
		}
		ch <- fetchErr(err)
	}()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return ErrDownload
	}
}

// cameIn is the date FileSince gives, asked without downloading anything. It is
// zero when the file can no longer be opened.
func cameIn(t target) time.Time {
	f, err := t.root.OpenFile(t.rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_EVTONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return time.Time{}
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return time.Time{}
	}
	if added, ok := addedTime(f); ok {
		return added.UTC()
	}
	newest := fi.ModTime()
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if born := time.Unix(st.Birthtimespec.Unix()); born.After(newest) {
			newest = born
		}
	}
	return newest.UTC()
}

// addedTime asks macOS when the file was added to its folder.
func addedTime(f *os.File) (time.Time, bool) {
	list := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: attrCmnAddedTime}
	// The answer is its length, then the seconds and nanoseconds, packed on 4 bytes.
	var buf [20]byte
	_, _, errno := syscall.Syscall6(syscall.SYS_FGETATTRLIST, f.Fd(), uintptr(unsafe.Pointer(&list)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
	sec := int64(binary.NativeEndian.Uint64(buf[4:12]))
	if errno != 0 || binary.NativeEndian.Uint32(buf[:4]) != uint32(len(buf)) || sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(sec, int64(binary.NativeEndian.Uint64(buf[12:]))), true
}

// setAddedNow makes rel count as added to its folder now, without downloading it.
func setAddedNow(r *os.Root, rel string) error {
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_EVTONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return setAddedTime(f, time.Now())
}

func setAddedTime(f *os.File, at time.Time) error {
	list := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: attrCmnAddedTime}
	ts, err := unix.TimeToTimespec(at)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_FSETATTRLIST, f.Fd(), uintptr(unsafe.Pointer(&list)),
		uintptr(unsafe.Pointer(&ts)), unsafe.Sizeof(ts), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// Write saves data at p. The parent folder must exist. A file it replaces goes to the
// Trash first, and the new content is written beside it beforehand, so one of the two always exists.
func (d *Drive) Write(ctx context.Context, p string, data []byte, overwrite bool) (Written, error) {
	return d.WriteFrom(ctx, p, bytes.NewReader(data), int64(len(data)), overwrite)
}

// WriteFrom is Write for content that is read from r, which holds size bytes. A content that turns
// out longer or shorter is not saved.
func (d *Drive) WriteFrom(ctx context.Context, p string, r io.Reader, size int64, overwrite bool) (Written, error) {
	t, err := d.resolve(p, false)
	if err != nil {
		return Written{}, err
	}
	if t.isRoot() {
		return Written{}, ErrRoot
	}
	if size > maxFileBytes {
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
	removeStaleTemps(t.root, dir)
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
	n, werr := io.Copy(f, io.LimitReader(r, size+1))
	if werr = errors.Join(werr, f.Chmod(mode), f.Close()); werr != nil {
		return Written{}, mapErr(werr)
	}
	if n != size {
		return Written{}, ErrChanged
	}
	if !replaced {
		err := d.rename(t.root, tmp, t.rel)
		if errors.Is(err, fs.ErrExist) {
			return Written{}, ErrExists
		}
		if err != nil {
			return Written{}, mapErr(err)
		}
		return Written{Path: t.show(t.rel), Size: int(size)}, nil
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
	return Written{Path: t.show(t.rel), Size: int(size), Replaced: true, TrashedTo: trashedTo}, nil
}

var tempName = regexp.MustCompile(`^\.icloud-mcp-\d+-\d+(-ready)?\.tmp$`)

// removeStaleTemps deletes what an interrupted write left in dir: regular files of the temporary
// name that are over ten minutes old. Links and folders are never touched.
func removeStaleTemps(r *os.Root, dir string) {
	f, err := r.Open(dir)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	names, _ := f.Readdirnames(-1)
	for _, name := range names {
		if !tempName.MatchString(name) {
			continue
		}
		if fi, err := r.Lstat(path.Join(dir, name)); err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) > staleTemp {
			_ = r.Remove(path.Join(dir, name))
		}
	}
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
	if s, t := strings.ToLower(src.rel)+"/", strings.ToLower(dst.rel)+"/"; len(t) > len(s) && strings.HasPrefix(t, s) {
		return Written{}, ErrIntoItself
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
	// macOS keeps the added time over a rename in the same folder, which would pass a new name off as old.
	// The move has happened, so a failure here is not the move's.
	if err := d.stampAdded(dst.root, dst.rel); err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err // the path is the person's own
		}
		slog.Warn("drive: moved, but the added date could not be set", "error", err)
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
	dest, err := d.trash(got)
	if !errors.Is(err, files.ErrRefused) {
		return dest, err
	}
	refusal := err
	if dest, err = d.moveToTrash(t, want); err != nil {
		var errno syscall.Errno
		cause := err
		if errors.As(err, &errno) {
			cause = errno // the error around it may hold the path
		}
		slog.Warn("drive: neither macOS nor the app could move it to the Trash", "refusal", refusal, "error", cause)
		return "", err
	}
	slog.Warn("drive: macOS refused to move it to the Trash, so it was moved there directly", "refusal", refusal)
	return dest, nil
}

// moveToTrash renames t, if it is still want, into iCloud Drive's Trash, beside what is there.
// iCloud notices, and records where the file was, so it can be put back.
func (d *Drive) moveToTrash(t target, want fs.FileInfo) (string, error) {
	dir, err := openFolder(t.root, path.Dir(t.rel))
	if err != nil {
		return "", mapErr(err)
	}
	defer func() { _ = dir.Close() }()
	from := path.Base(t.rel)
	if err := stillThere(dir, from, want); err != nil {
		return "", err
	}
	ext := path.Ext(from)
	stem := strings.TrimSuffix(from, ext)
	if stem == "" || len(ext) > maxNameBytes/2 {
		stem, ext = from, ""
	}
	name := from
	for i := 2; ; i++ {
		// The sandbox lets the app put files in this folder but not open it, so it is named by its path.
		dest := filepath.Join(filepath.Dir(d.base), ".Trash", name)
		err := unix.RenameatxNp(int(dir.Fd()), from, unix.AT_FDCWD, dest, unix.RENAME_EXCL)
		switch {
		case err == nil:
			return dest, nil
		case errors.Is(err, fs.ErrNotExist):
			if gone := stillThere(dir, from, want); gone != nil {
				return "", gone
			}
			return "", ErrNoTrashFolder
		case !errors.Is(err, fs.ErrExist) || i > maxSameName:
			return "", fmt.Errorf("%w: %w", ErrTrashRefused, err)
		}
		number := fmt.Sprintf(" %d%s", i, ext)
		name = strings.ToValidUTF8(stem[:min(len(stem), maxNameBytes-len(number))], "") + number
	}
}

// stillThere fails unless name in dir is still the file want.
func stillThere(dir *os.File, name string, want fs.FileInfo) error {
	var now unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), name, &now, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return mapErr(err)
	}
	if was, ok := want.Sys().(*syscall.Stat_t); !ok || was.Dev != now.Dev || was.Ino != now.Ino {
		return ErrChanged
	}
	return nil
}

// sameFile reports whether a and b are the same device and inode.
func sameFile(a, b fs.FileInfo) bool {
	x, okA := a.Sys().(*syscall.Stat_t)
	y, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && x.Dev == y.Dev && x.Ino == y.Ino
}

// openFolder opens rel to read it as a folder. O_DIRECTORY fails a file before it is read, so a cloud-only file is not downloaded; without O_NONBLOCK, opening a pipe waits for a writer.
func openFolder(r *os.Root, rel string) (*os.File, error) {
	return r.OpenFile(rel, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
}

// openPath opens rel inside r without following a final link or downloading it, and returns the path and identity of the open file.
func openPath(r *os.Root, rel string) (string, fs.FileInfo, error) {
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_EVTONLY|syscall.O_NONBLOCK, 0)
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

// onlyInCloud reports whether fi is an iCloud placeholder whose content is not on this Mac.
func onlyInCloud(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Flags&sfDataless != 0
}

// unavailable words why a folder could not be opened.
func unavailable(err error) string {
	var perm *PermissionError
	if errors.As(err, &perm) {
		return "needs " + perm.MissingPermission() + " to be granted"
	}
	return "could not be opened"
}

// fetchErr words what macOS itself reports about a file that had to be fetched,
// such as when the Mac is offline.
func fetchErr(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) && !errors.Is(err, ErrNotFetched) {
		return fmt.Errorf("%w: %w", ErrNotFetched, err)
	}
	return err
}

func mapErr(err error) error {
	switch {
	case errors.Is(err, syscall.EDEADLK):
		return fmt.Errorf("%w: %w", ErrNotFetched, err)
	case errors.Is(err, fs.ErrNotExist):
		return ErrNotFound
	case errors.Is(err, syscall.ENOTDIR):
		return ErrNotFolder
	case errors.Is(err, fs.ErrPermission):
		return &PermissionError{}
	case errors.Is(err, errors.ErrUnsupported):
		return ErrNoExclusive
	case strings.Contains(err.Error(), "path escapes"):
		return ErrBadPath
	}
	return err
}
