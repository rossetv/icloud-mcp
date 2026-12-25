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
	// Its own bounds, so that no other door can use them up.
	uploadsAtOnce    = 2
	uploadsPerMinute = 60
	// The slowest upload that is waited for. The largest file then takes under 9
	// minutes, so one that starts in time also ends before its own time is up.
	uploadBytesPerSecond = 64 << 10
	uploadGrace          = 30 * time.Second
	// The answer may still be written this long after the body had to be in.
	uploadAnswer = 15 * time.Second
)

const (
	uploadNoLink   = "this upload does not work: its token is unknown, already used or out of time. Do not use it again; call create_upload_link again and upload the file once"
	uploadTooLarge = "the file is larger than the size its link was made for. Nothing was kept, and the command still works until its upload_by time: run it with exactly the file you described, or call create_upload_link again with this file's own sha256 and size"
	uploadSize     = "the request must carry the file whole, with a Content-Length equal to the size its link was made for. Nothing was kept, and the command still works until its upload_by time: run it with exactly the file you described, or call create_upload_link again with this file's own sha256 and size"
	uploadOther    = "the bytes that arrived are not those of the file its link was made for: the SHA-256 differs. They were deleted. Work out sha256 and size again, call create_upload_link again and upload the file once more; if that fails too, stop and report it"
	uploadBroken   = "the file did not arrive whole, and nothing was kept. Call create_upload_link again and try once more; if that fails too, stop and report it"
	// Claude's command prints no headers, so the words say how long to wait.
	uploadBusy     = "too many files are being uploaded at once. Nothing was kept, and the command still works until its upload_by time: wait for your other uploads to finish, or 5 seconds if you have none, then run it once more; if that fails too, stop and report it"
	uploadTooOften = "too many uploads this minute. Nothing was kept, and the command still works until its upload_by time: wait %d seconds, then run it once more; if that fails too, stop and report it"
	uploadNoRoom   = "nothing was kept: the files already waiting leave no room. Use one of them, then call create_upload_link again; if you cannot, stop and report it"
	uploadFailed   = "the file could not be kept. Stop and report it"
)

// uploadTime is how long the body of an upload may take.
func uploadTime(size int64) time.Duration {
	return uploadGrace + time.Duration(size)*time.Second/uploadBytesPerSecond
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
	size, ok := f.opts.Drop.UploadSize(code)
	switch {
	case !ok:
		rec.refuseDrop(http.StatusNotFound, "upload_no_link", uploadNoLink)
		return
	// The code stays good: only somebody who has it gets here, and it takes no other file anyway.
	case req.ContentLength > size:
		rec.refuseDrop(http.StatusRequestEntityTooLarge, "too_large", uploadTooLarge)
		return
	case req.ContentLength != size:
		rec.refuseDrop(http.StatusUnprocessableEntity, "upload_size", uploadSize)
		return
	}

	// Only a live code comes this far, so made-up ones cannot use these up.
	select {
	case f.uploads <- struct{}{}:
		defer func() { <-f.uploads }()
	default:
		rec.Header().Set("Retry-After", "5")
		rec.refuseDrop(http.StatusServiceUnavailable, "busy", uploadBusy)
		return
	}
	if wait, ok := f.uploadRate.take(f.opts.now()); !ok {
		seconds := int(wait.Seconds()) + 1
		rec.Header().Set("Retry-After", strconv.Itoa(seconds))
		rec.refuseDrop(http.StatusTooManyRequests, "rate_limit", fmt.Sprintf(uploadTooOften, seconds))
		return
	}

	// The server's own deadlines are for small requests. An error means a
	// connection that takes no deadline; the server's own then hold.
	conn, end := http.NewResponseController(rec), time.Now().Add(uploadTime(size))
	_ = conn.SetReadDeadline(end)
	_ = conn.SetWriteDeadline(end.Add(uploadAnswer))
	file, err := f.opts.Drop.TakeUpload(code, io.LimitReader(req.Body, size))
	switch {
	case errors.Is(err, waiting.ErrNoLink):
		rec.refuseDrop(http.StatusNotFound, "upload_no_link", uploadNoLink)
	case errors.Is(err, waiting.ErrNotSaid):
		rec.refuseDrop(http.StatusUnprocessableEntity, "upload_other_file", uploadOther)
	case errors.Is(err, waiting.ErrBroken):
		rec.refuseDrop(http.StatusUnprocessableEntity, "upload_broken", uploadBroken)
	case errors.Is(err, waiting.ErrNoRoom):
		rec.refuseDrop(http.StatusServiceUnavailable, "upload_no_room", uploadNoRoom)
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
