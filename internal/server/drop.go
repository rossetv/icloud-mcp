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
	// Plenty for the largest file between two programs on one Mac.
	dropReadTimeout = 30 * time.Second
	// Its own bounds, so that handing files over takes nothing from /mcp.
	dropsAtOnce    = 2
	dropsPerMinute = 60
	maxDropName    = 255
)

var dropCodeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// dropApps are the apps a file may come from over the network. This app's own
// files never leave it.
var dropApps = map[string]bool{"whatsapp": true, "archive": true, "budget": true}

const (
	dropNoLink   = "this link does not work: it is unknown, already used or expired. Do not use it again; get a new link and copy the file to it once"
	dropTooLarge = "the file is too large: 30 MiB at most. Do not try again; skip this file and report it"
	dropBad      = "the file or what was said about it could not be read; nothing was kept. Get a new link and try once more, and if that fails skip this file and report it"
	dropBusy     = "too many files are being handed over; wait the seconds in Retry-After and try once more, and if that fails skip this file and report it"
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
	if !ok || !okApp || !dropCodeRe.MatchString(code) || !dropApps[app] {
		rec.refuseDrop(http.StatusNotFound, "drop_no_link", dropNoLink)
		return
	}
	from := waiting.Source{App: app}
	escaped, ok := one("X-Drop-Name")
	name, err := url.PathUnescape(escaped)
	if !ok || err != nil || name == "" || len(name) > maxDropName {
		rec.refuseDrop(http.StatusUnprocessableEntity, "drop_name", dropBad)
		return
	}
	if len(req.Header.Values("X-Drop-Since")) > 0 {
		v, ok := one("X-Drop-Since")
		since, err := time.Parse(time.RFC3339, v)
		if !ok || err != nil || since.Sub(f.opts.now()) > 24*time.Hour {
			rec.refuseDrop(http.StatusUnprocessableEntity, "drop_since", dropBad)
			return
		}
		from.Since = since
	}
	switch {
	case req.ContentLength > waiting.MaxFileBytes:
		rec.refuseDrop(http.StatusRequestEntityTooLarge, "too_large", dropTooLarge)
		return
	case req.ContentLength <= 0:
		rec.refuseDrop(http.StatusUnprocessableEntity, "drop_empty", dropBad)
		return
	}

	select {
	case f.drops <- struct{}{}:
		defer func() { <-f.drops }()
	default:
		rec.Header().Set("Retry-After", "5")
		rec.refuseDrop(http.StatusServiceUnavailable, "busy", dropBusy)
		return
	}
	if wait, ok := f.dropRate.take(f.opts.now()); !ok {
		rec.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		rec.refuseDrop(http.StatusTooManyRequests, "rate_limit", dropBusy)
		return
	}

	// An error means a connection that takes no deadline; the server's own then holds.
	_ = http.NewResponseController(rec).SetReadDeadline(time.Now().Add(dropReadTimeout))
	file, err := f.opts.Drop.Take(code, name, from, io.LimitReader(req.Body, req.ContentLength))
	switch {
	case errors.Is(err, waiting.ErrNoLink), errors.Is(err, waiting.ErrBadSource):
		rec.refuseDrop(http.StatusNotFound, "drop_no_link", dropNoLink)
	case errors.Is(err, waiting.ErrTooLarge):
		rec.refuseDrop(http.StatusRequestEntityTooLarge, "too_large", dropTooLarge)
	case errors.Is(err, waiting.ErrBroken):
		rec.refuseDrop(http.StatusUnprocessableEntity, "drop_broken", dropBad)
	case errors.Is(err, waiting.ErrNoRoom):
		rec.Header().Set("Retry-After", "60")
		rec.refuseDrop(http.StatusServiceUnavailable, "drop_no_room",
			"nothing was kept: the files already waiting leave no room. Skip this file for now and report it")
	case err != nil:
		rec.refuseDrop(http.StatusInternalServerError, "drop_failed", "the file could not be kept. Skip this file and report it")
	default:
		b, _ := json.Marshal(map[string]any{"name": file.Name, "size": file.Size})
		rec.Header().Set("Content-Type", "application/json")
		rec.WriteHeader(http.StatusCreated)
		_, _ = rec.Write(b)
	}
}
