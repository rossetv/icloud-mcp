package server

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	if w.Code != http.StatusCreated || w.Body.String() != `{"file_id":"`+id+`","name":"plan.png","size":16}` {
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
		"a byte more":             {mod: length(int64(len(picture)) + 1), status: 413},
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

func TestUploadsAreBoundedAtOnceAndByTheMinuteAndHoldUpNoOtherDoor(t *testing.T) {
	u := newUploadEnv(t)
	f := u.h.(*front)
	code, _ := u.uploadLink(t)
	busy := func(want int) {
		t.Helper()
		r := upload(code, picture)
		r.Body = io.NopCloser(untouched{t})
		w := u.do(r)
		wait := w.Header().Get("Retry-After")
		if w.Code != want || wait == "" || !strings.Contains(errorOf(t, w), " "+wait+" seconds") {
			t.Errorf("status %d, want %d, Retry-After %q: %s", w.Code, want, wait, w.Body)
		}
		handed, _ := u.link(t)
		if w := u.do(drop(handed, "x", nil)); w.Code != http.StatusCreated {
			t.Errorf("/drop: %d", w.Code)
		}
		if w := u.do(req(func(r *http.Request) { r.Header.Set(gatewayHeader, secret+secret) })); w.Code != http.StatusOK {
			t.Errorf("/mcp: %d", w.Code)
		}
	}
	for range uploadsAtOnce {
		f.uploads <- struct{}{}
	}
	busy(http.StatusServiceUnavailable)
	for range uploadsAtOnce {
		<-f.uploads
	}
	for range uploadsPerMinute {
		f.uploadRate.take(u.clk.now())
	}
	busy(http.StatusTooManyRequests)
	u.clk.t = u.clk.t.Add(time.Minute)
	if w := u.do(upload(code, picture)); w.Code != http.StatusCreated {
		t.Errorf("the same code once there is room: %d", w.Code)
	}
}

func TestUploadKeepsNothingButTheFileItWasMadeFor(t *testing.T) {
	other := strings.Replace(picture, "made", "fake", 1)
	for name, c := range map[string]struct {
		body io.Reader
		want string
	}{
		"other bytes":   {strings.NewReader(other), uploadOther},
		"cut short":     {strings.NewReader(picture[:5]), uploadOther},
		"a broken line": {failingBody{io.ErrUnexpectedEOF}, uploadBroken},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUploadEnv(t)
			code, id := u.uploadLink(t)
			r := upload(code, picture)
			r.Body = io.NopCloser(c.body)
			if w := u.do(r); w.Code != http.StatusUnprocessableEntity || errorOf(t, w) != c.want {
				t.Errorf("status %d: %s", w.Code, w.Body)
			}
			if _, status := u.store.Lookup(id); status != waiting.NotThere {
				t.Errorf("status of the file: %v", status)
			}
			if w := u.do(upload(code, picture)); w.Code != http.StatusNotFound {
				t.Errorf("the code worked again: %d", w.Code)
			}
		})
	}
}

func TestUploadAnswersWithTheNameTheFileIsKeptUnder(t *testing.T) {
	u := newUploadEnv(t)
	code, id, _, err := u.store.CreateUpload(waiting.Upload{Name: "../my\nplan.png", Size: int64(len(picture)), SHA256: sha256.Sum256([]byte(picture))})
	if err != nil {
		t.Fatal(err)
	}
	w := u.do(upload(code, picture))
	var out struct{ Name string }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if f, _ := u.store.Lookup(id); out.Name != "_my_plan.png" || out.Name != f.Name {
		t.Errorf("answered %q, kept as %q", out.Name, f.Name)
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

func TestASlowUploadIsWaitedForAndAnswered(t *testing.T) {
	const largest = waiting.MaxFileBytes
	if perSecond := largest / uploadTime(largest).Seconds(); perSecond > 100<<10 {
		t.Errorf("the largest file needs %.0f bytes a second", perSecond)
	}
	if end := waiting.UploadBy + uploadTime(largest); end >= waiting.TTL {
		t.Errorf("a file that starts in time may still arrive %v after its link was made, when it no longer waits", end)
	}
	synctest.Test(t, func(t *testing.T) {
		u := newUploadEnv(t)
		code, _ := u.uploadLink(t)
		w := &deadlines{ResponseRecorder: httptest.NewRecorder()}
		u.h.ServeHTTP(w, upload(code, picture))
		if want := time.Now().Add(uploadTime(int64(len(picture)))); !w.read.Equal(want) || !w.write.After(want) {
			t.Errorf("read until %v, want %v; write until %v", w.read, want, w.write)
		}
	})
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
