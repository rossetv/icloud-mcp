package server

// POST /upload takes a file from Claude's own sandbox, over the internet, against
// a one-time code. The upload secret says only that the request came through the
// proxy; who may call, and how often, is that proxy's to enforce.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rossetv/icloud-mcp/internal/waiting"
)

const (
	uploadPath   = "/upload"
	uploadHeader = "X-Upload-Secret"
	// Files being taken in at once, at /upload and /drop together.
	uploadsAtOnce    = 4
	uploadsPerMinute = 60
	// The slowest upload that is waited for, at either door.
	uploadBytesPerSecond = 256 << 10
	uploadGrace          = 30 * time.Second
	// The answer may still be written this long after the body had to be in.
	uploadAnswer = 15 * time.Second
)

// What follows the reason of a try that stored nothing.
const (
	uploadAgain = "the command still works until its upload_by time: run it once more with exactly the file you described, or call create_upload_link again with this file's own sha256 and size_bytes"
	uploadLast  = "that was the last of this link's 5 tries: call create_upload_link again and upload the file once; if that fails too, stop and report it"
)

const (
	uploadNoLink = "this upload does not work: its token is unknown, already used or out of time. Do not use it again. If you uploaded with it before, the file may be waiting: first give its file_id to the tool that uses it, which says if it is not there, and only then call create_upload_link again"
	uploadSpent  = "this link has had its 5 tries: call create_upload_link again and upload the file once; if that fails too, stop and report it"
	uploadSize   = "the request must carry the file whole, with a Content-Length equal to the size its link was made for. Nothing was kept; "
	uploadOther  = "the bytes that arrived are not those of the file its link was made for: the SHA-256 differs. They were deleted; "
	uploadSlow   = "the file came too slowly, and nothing was kept; "
	uploadBroken = "the file did not arrive whole, and nothing was kept; "
	// Claude's command prints no headers, so the words say how long to wait.
	uploadBusy     = "too many files are being uploaded at once. Nothing was kept, and the command still works until its upload_by time: wait for your other uploads to finish, or 10 seconds if you have none, then run it once more; if that fails too, stop and report it"
	uploadTooOften = "too many uploads this minute. Nothing was kept, and the command still works until its upload_by time: wait %d seconds, then run it once more; if that fails too, stop and report it"
	uploadNoRoom   = "nothing was kept: there is no room for this file just now. The command still works until its upload_by time: wait 30 seconds and send to the same link; if there is still no room, use one of the waiting files, and if you cannot, stop and report it"
	uploadFailed   = "the file could not be kept. The command still works until its upload_by time: run it once more; if that fails too, stop and report it"
)

// uploadTime is how long the body of an upload may take.
func uploadTime(size int64) time.Duration {
	return uploadGrace + time.Duration(size)*time.Second/uploadBytesPerSecond
}

// allow gives a body of size bytes its time. The server's own deadlines are for small requests;
// an error means a connection that takes no deadline, where those then hold.
func allow(w http.ResponseWriter, size int64) {
	conn, end := http.NewResponseController(w), time.Now().Add(uploadTime(size))
	_ = conn.SetReadDeadline(end)
	_ = conn.SetWriteDeadline(end.Add(uploadAnswer))
}

// outcomeOf is what the log says became of a file that was taken in.
func outcomeOf(err error) string {
	switch {
	case err == nil:
		return "stored"
	case errors.Is(err, waiting.ErrNoRoom):
		return "no room"
	case errors.Is(err, waiting.ErrNotSaid):
		return "wrong file"
	case errors.Is(err, waiting.ErrSlow):
		return "too slow"
	case errors.Is(err, waiting.ErrBroken):
		return "broken off"
	case errors.Is(err, waiting.ErrTooLarge):
		return "too large"
	}
	return "failed"
}

// serveUpload checks everything it can before a byte of the body is read. No
// refusal waits in slow: its pool is shared with /mcp, and strangers get this far.
func (f *front) serveUpload(rec *recorder, req *http.Request) {
	switch {
	case req.URL.EscapedPath() != uploadPath || req.URL.RawQuery != "" || req.URL.ForceQuery:
		rec.refuse(http.StatusNotFound, "path")
		return
	case strings.ToLower(req.Host) != f.host:
		rec.refuse(http.StatusMisdirectedRequest, "host")
		return
	case len(req.Header.Values("Origin")) > 0:
		rec.refuse(http.StatusForbidden, "origin")
		return
	case !equal([]byte(req.Header.Get(uploadHeader)), f.opts.UploadSecret):
		rec.refuse(http.StatusForbidden, "upload_secret")
		return
	case req.Method != http.MethodPost:
		rec.Header().Set("Allow", http.MethodPost)
		rec.refuse(http.StatusMethodNotAllowed, "method")
		return
	}

	var code string
	if v := req.Header.Values("X-Upload-Token"); len(v) == 1 && dropCodeRe.MatchString(v[0]) {
		code = v[0]
	}
	size, err := f.opts.Drop.UploadSize(code)
	switch {
	case errors.Is(err, waiting.ErrSpent):
		rec.refuseDrop(http.StatusTooManyRequests, "upload_spent", uploadSpent)
		return
	case err != nil:
		rec.refuseDrop(http.StatusNotFound, "upload_no_link", uploadNoLink)
		return
	}
	note := func(outcome string, bytes int64) { waiting.LogLink(f.log, code, true, bytes, outcome) }
	if req.ContentLength != size {
		note("wrong size", max(req.ContentLength, 0))
		// An empty file in its place uses up one of the link's tries, with the body unread.
		next := uploadAgain
		if _, err := f.opts.Drop.TakeUpload(code, http.NoBody); errors.Is(err, waiting.ErrSpent) {
			next = uploadLast
		}
		rec.refuseDrop(http.StatusUnprocessableEntity, "upload_size", uploadSize+next)
		return
	}

	// Only a live code comes this far, so made-up ones cannot use these up.
	select {
	case f.uploads <- struct{}{}:
		defer func() { <-f.uploads }()
	default:
		note("busy", size)
		rec.Header().Set("Retry-After", "10")
		rec.refuseDrop(http.StatusServiceUnavailable, "busy", uploadBusy)
		return
	}
	if wait, ok := f.uploadRate.take(f.opts.now()); !ok {
		note("busy", size)
		seconds := int(wait.Seconds()) + 1
		rec.Header().Set("Retry-After", strconv.Itoa(seconds))
		rec.refuseDrop(http.StatusTooManyRequests, "rate_limit", fmt.Sprintf(uploadTooOften, seconds))
		return
	}

	allow(rec, size)
	file, err := f.opts.Drop.TakeUpload(code, io.LimitReader(req.Body, size))
	note(outcomeOf(err), size)
	next := uploadAgain
	if errors.Is(err, waiting.ErrSpent) {
		next = uploadLast
	}
	switch {
	case errors.Is(err, waiting.ErrNoLink):
		rec.refuseDrop(http.StatusNotFound, "upload_no_link", uploadNoLink)
	case errors.Is(err, waiting.ErrNotSaid):
		rec.refuseDrop(http.StatusUnprocessableEntity, "upload_other_file", uploadOther+next)
	case errors.Is(err, waiting.ErrSlow):
		rec.refuseDrop(http.StatusRequestTimeout, "upload_slow", uploadSlow+next)
	case errors.Is(err, waiting.ErrBroken):
		rec.refuseDrop(http.StatusUnprocessableEntity, "upload_broken", uploadBroken+next)
	case errors.Is(err, waiting.ErrNoRoom):
		rec.Header().Set("Retry-After", "30")
		rec.refuseDrop(http.StatusServiceUnavailable, "upload_no_room", uploadNoRoom)
	case errors.Is(err, waiting.ErrSpent):
		rec.refuseDrop(http.StatusTooManyRequests, "upload_spent", uploadSpent)
	case err != nil:
		rec.refuseDrop(http.StatusInternalServerError, "upload_failed", uploadFailed)
	default:
		rec.Header().Set("Content-Type", "application/json")
		rec.WriteHeader(http.StatusCreated)
		// Claude reads this as text and repeats the name, so an & must stay one.
		out := json.NewEncoder(rec)
		out.SetEscapeHTML(false)
		_ = out.Encode(map[string]any{"file_id": file.ID, "name": file.Name, "size": file.Size})
	}
}
