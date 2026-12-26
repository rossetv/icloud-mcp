package server

// POST /drop takes a file another app on this Mac hands over, against a one-time
// code. It has no login: the drop secret says the caller is the gateway or this
// app itself, and the code says which file is awaited.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rossetv/icloud-mcp/internal/waiting"
)

const (
	dropPath   = "/drop"
	dropHeader = "X-Drop-Secret"
	// Its own rate, so that handing files over takes nothing from /mcp.
	dropsPerMinute = 60
	maxDropName    = 255
)

var dropCodeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// dropApps are the apps a file may come from over the network. This app's own
// files never leave it.
var dropApps = map[string]bool{"whatsapp": true, "archive": true, "budget": true}

// What follows the reason of a try that stored nothing.
const (
	dropAgain = "the same link still works until its time is up: send the file once more, and if that fails too skip this file and report it"
	dropLast  = "that was the last of this link's 5 tries: get a new link and try once more, and if that fails skip this file and report it"
)

const (
	dropNoLink   = "this link does not work: it is unknown, already used or expired. Do not use it again; get a new link and copy the file to it once"
	dropSpent    = "this link has had its 5 tries: get a new link and try once more, and if that fails skip this file and report it"
	dropTooLarge = "the file is too large: 30 MiB at most. Nothing was kept, and the same link still works until its time is up: send a smaller copy to it, or skip this file and report it"
	dropBad      = "the file or what was said about it could not be read; nothing was kept, and " + dropAgain
	dropBroken   = "the file did not arrive whole, and nothing was kept; "
	dropSlow     = "the file came too slowly, and nothing was kept; "
	dropBusy     = "too many files are being handed over. Nothing was kept, and the same link still works: wait the seconds in Retry-After and try once more, and if that fails skip this file and report it"
	dropNoRoom   = "nothing was kept: the files already waiting leave no room. The same link still works: wait 30 seconds and try once more, and if that fails skip this file and report it"
	dropFailed   = "the file could not be kept; " + dropAgain
)

// refuseDrop answers in words for a run with nobody there.
func (r *recorder) refuseDrop(code int, kind, text string) {
	r.kind = kind
	b, _ := json.Marshal(map[string]string{"error": text})
	r.Header().Set("Content-Type", "application/json")
	r.WriteHeader(code)
	_, _ = r.Write(b)
}

// serveDrop checks everything it can before a byte of the body is read.
func (f *front) serveDrop(rec *recorder, req *http.Request) {
	switch {
	case req.URL.EscapedPath() != dropPath || req.URL.RawQuery != "" || req.URL.ForceQuery:
		rec.refuse(http.StatusNotFound, "path")
		return
	case strings.ToLower(req.Host) != f.host:
		rec.refuse(http.StatusMisdirectedRequest, "host")
		return
	case len(req.Header.Values("Origin")) > 0:
		rec.refuse(http.StatusForbidden, "origin")
		return
	case !equal([]byte(req.Header.Get(dropHeader)), f.opts.DropSecret):
		f.slow(req.Context())
		rec.refuse(http.StatusForbidden, "drop_secret")
		return
	case req.Method != http.MethodPost:
		rec.Header().Set("Allow", http.MethodPost)
		rec.refuse(http.StatusMethodNotAllowed, "method")
		return
	}

	// one is the value of a header given exactly once.
	one := func(name string) (string, bool) {
		v := req.Header.Values(name)
		if len(v) != 1 {
			return "", false
		}
		return v[0], true
	}
	code, ok := one("X-Upload-Token")
	app, okApp := one("X-Drop-From")
	// Only an upload with a link that works is written down.
	live := ok && dropCodeRe.MatchString(code) && f.opts.Drop.Handed(code)
	note := func(outcome string) {
		if live {
			waiting.LogLink(f.log, code, false, max(req.ContentLength, 0), outcome)
		}
	}
	if !ok || !okApp || !dropCodeRe.MatchString(code) || !dropApps[app] {
		note("failed")
		rec.refuseDrop(http.StatusNotFound, "drop_no_link", dropNoLink)
		return
	}
	from := waiting.Source{App: app}
	escaped, ok := one("X-Drop-Name")
	name, err := url.PathUnescape(escaped)
	if !ok || err != nil || name == "" || len(name) > maxDropName {
		note("failed")
		rec.refuseDrop(http.StatusUnprocessableEntity, "drop_name", dropBad)
		return
	}
	if len(req.Header.Values("X-Drop-Since")) > 0 {
		v, ok := one("X-Drop-Since")
		since, err := time.Parse(time.RFC3339, v)
		if !ok || err != nil || since.Sub(f.opts.now()) > 24*time.Hour {
			note("failed")
			rec.refuseDrop(http.StatusUnprocessableEntity, "drop_since", dropBad)
			return
		}
		from.Since = since
	}
	switch {
	case req.ContentLength > waiting.MaxFileBytes:
		note("too large")
		rec.refuseDrop(http.StatusRequestEntityTooLarge, "too_large", dropTooLarge)
		return
	case req.ContentLength <= 0:
		note("wrong size")
		rec.refuseDrop(http.StatusUnprocessableEntity, "drop_empty", dropBad)
		return
	}

	select {
	case f.uploads <- struct{}{}:
		defer func() { <-f.uploads }()
	default:
		note("busy")
		rec.Header().Set("Retry-After", "10")
		rec.refuseDrop(http.StatusServiceUnavailable, "busy", dropBusy)
		return
	}
	if wait, ok := f.dropRate.take(f.opts.now()); !ok {
		note("busy")
		rec.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		rec.refuseDrop(http.StatusTooManyRequests, "rate_limit", dropBusy)
		return
	}

	allow(rec, req.ContentLength)
	file, err := f.opts.Drop.TakeSized(code, name, from, req.ContentLength, io.LimitReader(req.Body, req.ContentLength))
	note(outcomeOf(err))
	next := dropAgain
	if errors.Is(err, waiting.ErrSpent) {
		next = dropLast
	}
	switch {
	case errors.Is(err, waiting.ErrNoLink), errors.Is(err, waiting.ErrBadSource):
		rec.refuseDrop(http.StatusNotFound, "drop_no_link", dropNoLink)
	case errors.Is(err, waiting.ErrTooLarge):
		rec.refuseDrop(http.StatusRequestEntityTooLarge, "too_large", dropTooLarge)
	case errors.Is(err, waiting.ErrSlow):
		rec.refuseDrop(http.StatusRequestTimeout, "drop_slow", dropSlow+next)
	case errors.Is(err, waiting.ErrBroken):
		rec.refuseDrop(http.StatusUnprocessableEntity, "drop_broken", dropBroken+next)
	case errors.Is(err, waiting.ErrNoRoom):
		rec.Header().Set("Retry-After", "30")
		rec.refuseDrop(http.StatusServiceUnavailable, "drop_no_room", dropNoRoom)
	case errors.Is(err, waiting.ErrSpent):
		rec.refuseDrop(http.StatusTooManyRequests, "drop_spent", dropSpent)
	case err != nil:
		rec.refuseDrop(http.StatusInternalServerError, "drop_failed", dropFailed)
	default:
		b, _ := json.Marshal(map[string]any{"name": file.Name, "size": file.Size})
		rec.Header().Set("Content-Type", "application/json")
		rec.WriteHeader(http.StatusCreated)
		_, _ = rec.Write(b)
	}
}
