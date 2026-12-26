package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rossetv/icloud-mcp/internal/waiting"
)

const (
	uploadSecret = "upload-secret-of-thirty-four-bytes"
	picture      = "\x89PNG\r\n\x1a\n made up"
)

type uploadEnv struct {
	*dropEnv
	dir string // where the store keeps its folder
}

func newUploadEnv(t *testing.T) uploadEnv {
	t.Helper()
	dir := t.TempDir()
	store, err := waiting.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	return uploadEnv{dir: dir, dropEnv: &dropEnv{store: store, env: newEnv(t, func(o *Options) {
		o.GatewaySecret = []byte(secret + secret)
		o.DropSecret, o.UploadSecret, o.Drop = []byte(dropSecret), []byte(uploadSecret), store
	})}}
}

func (u uploadEnv) uploadLink(t *testing.T) (code, id string) {
	t.Helper()
	code, id, _, err := u.store.CreateUpload(waiting.Upload{Name: "plan.png", Size: int64(len(picture)), SHA256: sha256.Sum256([]byte(picture))})
	if err != nil {
		t.Fatal(err)
	}
	return code, id
}

func uploadTo(target, code, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	r.Host = host
	r.Header.Set("X-Upload-Secret", uploadSecret)
	r.Header.Set("X-Upload-Token", code)
	return r
}

func upload(code, body string) *http.Request { return uploadTo("/upload", code, body) }

func TestUploadTakesAFileOnceAndLogsNothingOfIt(t *testing.T) {
	u := newUploadEnv(t)
	code, id := u.uploadLink(t)
	r := upload(code, picture)
	r.Header.Set("X-Drop-Name", "other.exe")
	r.Header.Set("X-Drop-From", "archive")
	w := u.do(r)
	if w.Code != http.StatusCreated || w.Body.String() != `{"file_id":"`+id+`","name":"plan.png","size":16}`+"\n" {
		t.Fatalf("status %d, body %q", w.Code, w.Body)
	}
	if f, status := u.store.Lookup(id); status != waiting.Here || f.From != (waiting.Source{App: waiting.Claude}) {
		t.Errorf("status %v, from %+v", status, f.From)
	}
	if again := u.do(upload(code, picture)); again.Code != http.StatusNotFound {
		t.Errorf("second use: %d", again.Code)
	}
	for _, secretPart := range []string{code, "plan", uploadSecret} {
		if strings.Contains(u.logs.String(), secretPart) {
			t.Errorf("log holds %q: %s", secretPart, u.logs)
		}
	}
}

func TestUploadRefusesBeforeReadingTheBodyOrUsingTheCode(t *testing.T) {
	set := func(k, v string) func(*http.Request) { return func(r *http.Request) { r.Header.Set(k, v) } }
	length := func(n int64) func(*http.Request) { return func(r *http.Request) { r.ContentLength = n } }
	cases := map[string]struct {
		target string
		mod    func(*http.Request)
		status int
	}{
		"a slash after the path":  {target: "/upload/", status: 404},
		"a slash before the path": {target: "//upload", status: 404},
		"another case":            {target: "/Upload", status: 404},
		"an escaped path":         {target: "/%75pload", status: 404},
		"a path to /mcp":          {target: "/upload/../mcp", status: 404},
		"a query":                 {target: "/upload?x", status: 404},
		"an empty query":          {target: "/upload?", status: 404},
		"wrong host":              {mod: func(r *http.Request) { r.Host = "other.example.com" }, status: 421},
		"an origin":               {mod: set("Origin", "https://"+host), status: 403},
		"no secret":               {mod: func(r *http.Request) { r.Header.Del("X-Upload-Secret") }, status: 403},
		"the drop secret":         {mod: set("X-Upload-Secret", dropSecret), status: 403},
		"the /mcp secret":         {mod: set("X-Upload-Secret", secret+secret), status: 403},
		"another method":          {mod: func(r *http.Request) { r.Method = http.MethodPut }, status: 405},
		"two codes":               {mod: func(r *http.Request) { r.Header.Add("X-Upload-Token", strings.Repeat("a", 43)) }, status: 404},
		"a byte more":             {mod: length(int64(len(picture)) + 1), status: 422},
		"a byte less":             {mod: length(int64(len(picture)) - 1), status: 422},
		"no length":               {mod: length(-1), status: 422},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			u := newUploadEnv(t)
			code, _ := u.uploadLink(t)
			if c.target == "" {
				c.target = "/upload"
			}
			// What opens /mcp must not help here, nor an upload's headers there.
			r := uploadTo(c.target, code, picture)
			r.Header.Set("Authorization", "Bearer "+goodToken)
			r.Header.Set(gatewayHeader, secret+secret)
			r.Header.Set("Content-Type", "application/json")
			if c.mod != nil {
				c.mod(r)
			}
			r.Body = io.NopCloser(untouched{t})
			if w := u.do(r); w.Code != c.status || u.calls != 0 {
				t.Errorf("status %d, want %d, %d calls of /mcp: %s", w.Code, c.status, u.calls, w.Body)
			}
			if w := u.do(upload(code, picture)); w.Code != http.StatusCreated {
				t.Errorf("the code no longer works: %d", w.Code)
			}
		})
	}
}

func TestUploadAnswersEveryCodeThatDoesNotWorkAlike(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := newUploadEnv(t)
		handed, handedID := u.link(t)
		refused := func(what, code string) string {
			r := upload(code, picture)
			r.Body = io.NopCloser(untouched{t})
			w := u.do(r)
			if w.Code != http.StatusNotFound {
				t.Errorf("%s: %d", what, w.Code)
			}
			return errorOf(t, w)
		}
		words := refused("no upload awaited", strings.Repeat("a", 43))
		late, lateID := u.uploadLink(t)
		for what, code := range map[string]string{"unknown": strings.Repeat("a", 43), "malformed": "short", "none": "", "a handed code": handed} {
			if got := refused(what, code); got != words {
				t.Errorf("%s: %q, not %q", what, got, words)
			}
		}
		if _, status := u.store.Lookup(handedID); status != waiting.Waiting {
			t.Errorf("the handed code was used up: %v", status)
		}
		// The other way round: /drop knows no upload code, and leaves it good.
		if w := u.do(drop(late, picture, nil)); w.Code != http.StatusNotFound || errorOf(t, w) != dropNoLink {
			t.Errorf("an upload code at /drop: %d %s", w.Code, w.Body)
		}
		if _, status := u.store.Lookup(lateID); status != waiting.Waiting {
			t.Errorf("the upload code was used up: %v", status)
		}
		time.Sleep(waiting.UploadBy)
		if got := refused("late", late); got != words {
			t.Errorf("late: %q", got)
		}
	})
}

func TestMadeUpCodesAndSecretsUseUpNothing(t *testing.T) {
	u := newUploadEnv(t)
	f := u.h.(*front)
	// With this pool full, a request that waits in it is cut off with a panic.
	f.failing.Store(maxFailing)
	for range uploadsAtOnce {
		f.uploads <- struct{}{}
	}
	code, _ := u.uploadLink(t)
	for range uploadsPerMinute + 1 {
		if w := u.do(upload(strings.Repeat("a", 43), picture)); w.Code != http.StatusNotFound {
			t.Fatalf("a made-up code while the door is full: %d", w.Code)
		}
	}
	wrong := upload(code, picture)
	wrong.Header.Set("X-Upload-Secret", strings.Repeat("x", 34))
	if w := u.do(wrong); w.Code != http.StatusForbidden {
		t.Errorf("a wrong secret: %d", w.Code)
	}
	if n := strings.Count(u.logs.String(), "upload_no_link"); n > refusedLogsPerSecond {
		t.Errorf("%d guesses logged in one second", n)
	}
	for range uploadsAtOnce {
		<-f.uploads
	}
	if w := u.do(upload(code, picture)); w.Code != http.StatusCreated {
		t.Errorf("a good upload after them: %d %s", w.Code, w.Body)
	}
}

func TestUploadsAreBoundedByTheMinuteAndHoldUpNoOtherDoor(t *testing.T) {
	u := newUploadEnv(t)
	f := u.h.(*front)
	code, _ := u.uploadLink(t)
	for range uploadsPerMinute {
		f.uploadRate.take(u.clk.now())
	}
	r := upload(code, picture)
	r.Body = io.NopCloser(untouched{t})
	w := u.do(r)
	wait := w.Header().Get("Retry-After")
	if w.Code != http.StatusTooManyRequests || wait == "" || !strings.Contains(errorOf(t, w), " "+wait+" seconds") {
		t.Errorf("status %d, Retry-After %q: %s", w.Code, wait, w.Body)
	}
	handed, _ := u.link(t)
	if w := u.do(drop(handed, "x", nil)); w.Code != http.StatusCreated {
		t.Errorf("/drop: %d", w.Code)
	}
	if w := u.do(req(func(r *http.Request) { r.Header.Set(gatewayHeader, secret+secret) })); w.Code != http.StatusOK {
		t.Errorf("/mcp: %d", w.Code)
	}
	u.clk.t = u.clk.t.Add(time.Minute)
	if w := u.do(upload(code, picture)); w.Code != http.StatusCreated {
		t.Errorf("the same code once there is room: %d", w.Code)
	}
}

func TestUploadAnswersWithTheNameTheFileIsKeptUnder(t *testing.T) {
	u := newUploadEnv(t)
	code, id, _, err := u.store.CreateUpload(waiting.Upload{Name: "../R&D <my>\nplan.png", Size: int64(len(picture)), SHA256: sha256.Sum256([]byte(picture))})
	if err != nil {
		t.Fatal(err)
	}
	w := u.do(upload(code, picture))
	// As Claude reads it, without decoding the JSON.
	if f, _ := u.store.Lookup(id); f.Name != "_R&D <my>_plan.png" || !strings.Contains(w.Body.String(), `"name":"`+f.Name+`"`) {
		t.Errorf("answered %s, kept as %q", w.Body, f.Name)
	}
}

// meeting holds each request once its code has been found good, until all have come that far.
type meeting struct {
	*httptest.ResponseRecorder
	all *sync.WaitGroup
}

func (m meeting) SetReadDeadline(time.Time) error {
	m.all.Done()
	m.all.Wait()
	return nil
}

func TestOfTwoUploadsWithOneCodeAtTheSameMomentOneIsTaken(t *testing.T) {
	u := newUploadEnv(t)
	code, id := u.uploadLink(t)
	var all, done sync.WaitGroup
	all.Add(2)
	var answers [2]*httptest.ResponseRecorder
	var unread atomic.Int32
	for i := range answers {
		answers[i] = httptest.NewRecorder()
		done.Go(func() {
			body := strings.NewReader(picture)
			r := upload(code, picture)
			r.Body = io.NopCloser(body)
			u.h.ServeHTTP(meeting{answers[i], &all}, r)
			if body.Len() == len(picture) {
				unread.Add(1)
			}
		})
	}
	done.Wait()
	won, lost := answers[0], answers[1]
	if won.Code != http.StatusCreated {
		won, lost = lost, won
	}
	if won.Code != http.StatusCreated || lost.Code != http.StatusNotFound || errorOf(t, lost) != uploadNoLink || unread.Load() != 1 {
		t.Errorf("answers %d and %d, %d bodies unread: %s", won.Code, lost.Code, unread.Load(), lost.Body)
	}
	if _, status := u.store.Lookup(id); status != waiting.Here {
		t.Errorf("status of the file: %v", status)
	}
	kept, err := filepath.Glob(filepath.Join(u.dir, "*", "*", "*"))
	if err != nil || len(kept) != 1 || filepath.Base(kept[0]) != "plan.png" {
		t.Errorf("on disk %q, %v", kept, err)
	}
}

// deadlines keeps those a handler sets on its connection.
type deadlines struct {
	*httptest.ResponseRecorder
	read, write time.Time
}

func (d *deadlines) SetReadDeadline(t time.Time) error  { d.read = t; return nil }
func (d *deadlines) SetWriteDeadline(t time.Time) error { d.write = t; return nil }

// The rules every upload door keeps, each tried with a real link.
func TestUploadDoors(t *testing.T) {
	other := strings.Replace(picture, "made", "fake", 1)
	errorIs := func(t *testing.T, w *httptest.ResponseRecorder, status int, want string) {
		t.Helper()
		if w.Code != status || errorOf(t, w) != want {
			t.Errorf("status %d, want %d: %s", w.Code, status, w.Body)
		}
	}
	stored := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusCreated {
			t.Errorf("status %d: %s", w.Code, w.Body)
		}
	}
	unread := func(t *testing.T, r *http.Request) *http.Request {
		r.Body = io.NopCloser(untouched{t})
		return r
	}
	failing := func(r *http.Request, err error) *http.Request {
		r.Body = io.NopCloser(failingBody{err})
		return r
	}
	cases := map[string]func(t *testing.T, u uploadEnv){
		"bound size": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			for _, body := range []string{picture + "x", picture[1:]} {
				errorIs(t, u.do(unread(t, upload(code, body))), http.StatusUnprocessableEntity, uploadSize+uploadAgain)
			}
			stored(t, u.do(upload(code, picture)))
		},
		"five wrong sizes": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			for range 4 {
				errorIs(t, u.do(unread(t, upload(code, picture+"x"))), http.StatusUnprocessableEntity, uploadSize+uploadAgain)
			}
			errorIs(t, u.do(unread(t, upload(code, picture+"x"))), http.StatusUnprocessableEntity, uploadSize+uploadLast)
			errorIs(t, u.do(unread(t, upload(code, picture))), http.StatusTooManyRequests, uploadSpent)
		},
		"bound file": func(t *testing.T, u uploadEnv) {
			code, id := u.uploadLink(t)
			errorIs(t, u.do(upload(code, other)), http.StatusUnprocessableEntity, uploadOther+uploadAgain)
			if !strings.Contains(uploadAgain, "size_bytes") {
				t.Errorf("the argument for the size is not named: %q", uploadAgain)
			}
			if _, status := u.store.Lookup(id); status != waiting.Waiting {
				t.Errorf("status of the file: %v", status)
			}
			if kept, _ := filepath.Glob(filepath.Join(u.dir, "*", "*", "*")); len(kept) != 0 {
				t.Errorf("on disk %q", kept)
			}
		},
		"given back": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			errorIs(t, u.do(failing(upload(code, picture), io.ErrUnexpectedEOF)), http.StatusUnprocessableEntity, uploadBroken+uploadAgain)
			stored(t, u.do(upload(code, picture)))
			handed, _ := u.link(t)
			r := failing(drop(handed, "x", nil), io.ErrUnexpectedEOF)
			errorIs(t, u.do(r), http.StatusUnprocessableEntity, dropBroken+dropAgain)
			stored(t, u.do(drop(handed, "x", nil)))
		},
		"five tries": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			handed, _ := u.link(t)
			for range 4 {
				errorIs(t, u.do(upload(code, other)), http.StatusUnprocessableEntity, uploadOther+uploadAgain)
				errorIs(t, u.do(failing(drop(handed, "x", nil), io.ErrUnexpectedEOF)), http.StatusUnprocessableEntity, dropBroken+dropAgain)
			}
			errorIs(t, u.do(upload(code, other)), http.StatusUnprocessableEntity, uploadOther+uploadLast)
			errorIs(t, u.do(failing(drop(handed, "x", nil), io.ErrUnexpectedEOF)), http.StatusUnprocessableEntity, dropBroken+dropLast)
			errorIs(t, u.do(unread(t, upload(code, picture))), http.StatusTooManyRequests, uploadSpent)
			errorIs(t, u.do(drop(handed, "x", nil)), http.StatusTooManyRequests, dropSpent)
		},
		"stored once": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			stored(t, u.do(upload(code, picture)))
			errorIs(t, u.do(unread(t, upload(code, picture))), http.StatusNotFound, uploadNoLink)
		},
		"late": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			handed, _ := u.link(t)
			time.Sleep(waiting.UploadBy)
			errorIs(t, u.do(unread(t, upload(code, picture))), http.StatusNotFound, uploadNoLink)
			time.Sleep(waiting.TTL - waiting.UploadBy)
			errorIs(t, u.do(drop(handed, "x", nil)), http.StatusNotFound, dropNoLink)
		},
		"wrong door": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			handed, _ := u.link(t)
			errorIs(t, u.do(unread(t, upload(handed, picture))), http.StatusNotFound, uploadNoLink)
			errorIs(t, u.do(drop(code, picture, nil)), http.StatusNotFound, dropNoLink)
			stored(t, u.do(upload(code, picture)))
			stored(t, u.do(drop(handed, "x", nil)))
		},
		"busy": func(t *testing.T, u uploadEnv) {
			// Four under way, two at each door.
			release, finished := make(chan struct{}), make(chan int)
			for i := range 4 {
				var r *http.Request
				g := &gate{reached: make(chan struct{}), go_: release}
				if i%2 == 0 {
					code, _ := u.link(t)
					r = drop(code, "x", nil)
				} else {
					code, _ := u.uploadLink(t)
					r = upload(code, picture)
				}
				r.Body = io.NopCloser(g)
				go func() {
					w := httptest.NewRecorder()
					u.h.ServeHTTP(w, r)
					finished <- w.Code
				}()
				<-g.reached
			}
			code, _ := u.uploadLink(t)
			handed, _ := u.link(t)
			for r, want := range map[*http.Request]string{upload(code, picture): uploadBusy, drop(handed, "x", nil): dropBusy} {
				w := u.do(unread(t, r))
				errorIs(t, w, http.StatusServiceUnavailable, want)
				if got := w.Header().Get("Retry-After"); got != "10" {
					t.Errorf("Retry-After %q", got)
				}
			}
			close(release)
			for range 4 {
				<-finished
			}
			stored(t, u.do(upload(code, picture)))
			stored(t, u.do(drop(handed, "x", nil)))
		},
		"no room": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			handed, _ := u.link(t)
			release, finished := make(chan struct{}), make(chan struct{})
			// Files still on their way hold the room they have yet to fill: 200 MiB of it.
			sizes := []int64{20 << 20}
			for range 6 {
				sizes = append(sizes, waiting.MaxFileBytes)
			}
			for _, size := range sizes {
				other, _ := u.link(t)
				g := &gate{reached: make(chan struct{}), go_: release}
				go func() {
					_, _ = u.store.TakeSized(other, "big", waiting.Source{App: "archive"}, size, g)
					finished <- struct{}{}
				}()
				<-g.reached
			}
			for r, want := range map[*http.Request]string{upload(code, picture): uploadNoRoom, drop(handed, "x", nil): dropNoRoom} {
				w := u.do(unread(t, r))
				errorIs(t, w, http.StatusServiceUnavailable, want)
				if got := w.Header().Get("Retry-After"); got != "30" {
					t.Errorf("Retry-After %q", got)
				}
			}
			close(release)
			for range sizes {
				<-finished
			}
			stored(t, u.do(upload(code, picture)))
			stored(t, u.do(drop(handed, "x", nil)))
		},
		"slow": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			handed, _ := u.link(t)
			const size = 1 << 20 // 4 seconds at 256 KiB a second, after the 30
			big := drop(handed, strings.Repeat("x", size), nil)
			for r, want := range map[*http.Request]time.Duration{upload(code, picture): 30*time.Second + time.Duration(len(picture))*time.Second/(256<<10), big: 34 * time.Second} {
				w := &deadlines{ResponseRecorder: httptest.NewRecorder()}
				u.h.ServeHTTP(w, failing(r, os.ErrDeadlineExceeded))
				if at := time.Now().Add(want); !w.read.Equal(at) || !w.write.After(at) {
					t.Errorf("read until %v, want %v; write until %v", w.read, at, w.write)
				}
				if w.Code != http.StatusRequestTimeout {
					t.Errorf("status %d: %s", w.Code, w.Body)
				}
			}
			stored(t, u.do(upload(code, picture)))
			stored(t, u.do(drop(handed, "x", nil)))
		},
		"log": func(t *testing.T, u uploadEnv) {
			code, _ := u.uploadLink(t)
			handed, _ := u.link(t)
			u.do(upload(code, picture+"x"))
			u.do(upload(code, other))
			u.do(failing(upload(code, picture), os.ErrDeadlineExceeded))
			u.do(upload(code, picture))
			u.do(failing(drop(handed, "x", nil), io.ErrUnexpectedEOF))
			u.do(drop(handed, "xyz", nil))
			// Neither of these had a link that works.
			u.do(upload(code, picture))
			u.do(drop(strings.Repeat("a", 43), "x", nil))
			line := func(code, kind string, bytes int, outcome string) string {
				sum := sha256.Sum256([]byte(code))
				return fmt.Sprintf(`msg="upload link" link=%x kind=%s bytes=%d outcome=%s`, sum[:6], kind, bytes, outcome)
			}
			var got []string
			for l := range strings.Lines(u.logs.String()) {
				if i := strings.Index(l, `msg="upload link"`); i >= 0 {
					got = append(got, strings.TrimSpace(l[i:]))
				}
			}
			want := []string{
				line(code, "public", 17, `"wrong size"`), line(code, "public", 16, `"wrong file"`),
				line(code, "public", 16, `"too slow"`), line(code, "public", 16, "stored"),
				line(handed, "app", 1, `"broken off"`), line(handed, "app", 3, "stored"),
			}
			if !slices.Equal(got, want) {
				t.Errorf("logged\n%s\nnot\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			sum := sha256.Sum256([]byte(picture))
			for _, private := range []string{code, handed, "plan", "Boiler", hex.EncodeToString(sum[:])} {
				if strings.Contains(u.logs.String(), private) {
					t.Errorf("the log holds %q", private)
				}
			}
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { run(t, newUploadEnv(t)) })
		})
	}
}

func TestTheUploadSecretOpensNothingElse(t *testing.T) {
	u := newUploadEnv(t)
	for _, header := range []string{gatewayHeader, uploadHeader} {
		if w := u.do(req(func(r *http.Request) { r.Header.Set(header, uploadSecret) })); w.Code != http.StatusForbidden || u.calls != 0 {
			t.Errorf("%s at /mcp: %d, %d calls", header, w.Code, u.calls)
		}
	}
	code, _ := u.link(t)
	if w := u.do(drop(code, "x", func(r *http.Request) { r.Header.Set(dropHeader, uploadSecret) })); w.Code != http.StatusForbidden {
		t.Errorf("at /drop: %d", w.Code)
	}
}

func TestUploadIsNoPathWithoutItsSecret(t *testing.T) {
	d := newDropEnv(t)
	unknown := d.do(uploadTo("/nothing", strings.Repeat("a", 43), picture))
	w := d.do(upload(strings.Repeat("a", 43), picture))
	if w.Code != http.StatusNotFound || w.Body.String() != unknown.Body.String() || d.calls != 0 {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
}
