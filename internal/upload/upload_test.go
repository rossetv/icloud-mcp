package upload

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/net/http2"
)

const token = "abcdefghijklmnopqrstuvwxyz-0123456789_ABCDE"

var proxied atomic.Bool

// TestMain names a proxy in the environment, which Go reads only once in a process.
func TestMain(m *testing.M) {
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied.Store(true) }))
	for name, value := range map[string]string{"HTTPS_PROXY": proxy.URL, "https_proxy": proxy.URL, "NO_PROXY": "", "no_proxy": ""} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}

// kind is a way for a file to reach an app.
type kind struct {
	name   string
	mark   string // what stands between /drop and the token in a link
	header bool   // the token goes in the header and not in the address
	local  bool   // the file goes to an address on this Mac instead
}

var (
	inPath   = kind{name: "token in the path", mark: "/"}
	inHeader = kind{name: "token in the header", mark: "#", header: true}
	kinds    = []kind{inPath, inHeader,
		{name: "token in the header, on this Mac", mark: "#", header: true, local: true},
		{name: "token in the path, on this Mac", mark: "/", header: true, local: true}}
)

// app starts an app that takes uploads the way k says and returns a client that may
// post there, with the prefix. It fails when a request comes in any other form.
func app(t *testing.T, k kind, h2 bool, h http.HandlerFunc) (*Client, string) {
	t.Helper()
	var public string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at, inPath := strings.CutPrefix(r.RequestURI, "/drop/")
		values := r.Header.Values("X-Upload-Token")
		switch {
		case r.Method != http.MethodPost || r.Host != public:
			t.Errorf("got a %s for %s, want a POST for %s", r.Method, r.Host, public)
		case !k.header && (!inPath || !tokenRe.MatchString(at) || len(values) != 0):
			t.Errorf("got %s with the header %q", r.RequestURI, values)
		case k.header && (r.RequestURI != "/drop" || len(values) != 1 || !tokenRe.MatchString(values[0])):
			t.Errorf("got %s with the header %q", r.RequestURI, values)
		}
		h(w, r)
	}))
	srv.EnableHTTP2 = h2
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	t.Cleanup(srv.Close)
	if k.local {
		srv.Start()
		public = "budget.example.com"
		prefix := "https://" + public + "/drop" + k.mark
		return New([]string{"https://archive.example.com/in/", prefix}, map[string]string{prefix: srv.URL + "/drop"}), prefix
	}
	srv.StartTLS()
	public = strings.TrimPrefix(srv.URL, "https://")
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	prefix := srv.URL + "/drop" + k.mark
	return NewWith([]string{"https://archive.example.com/in/", prefix}, nil, roots), prefix
}

// eachKind runs test for every way a file can reach an app.
func eachKind(t *testing.T, test func(t *testing.T, k kind)) {
	for _, k := range kinds {
		t.Run(k.name, func(t *testing.T) { test(t, k) })
	}
}

// noToken fails when err, or any error it wraps, holds the token.
func noToken(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if text := fmt.Sprintf("%v %+v", err, err); strings.Contains(text, token) {
		t.Errorf("the error holds the token: %s", text)
	}
	var r *Refused
	if errors.As(err, &r) && strings.Contains(r.Reason, token) {
		t.Errorf("the reason holds the token: %q", r.Reason)
	}
	switch e := err.(type) { //nolint:errorlint // walks each link of the chain itself
	case interface{ Unwrap() error }:
		noToken(t, e.Unwrap())
	case interface{ Unwrap() []error }:
		for _, inner := range e.Unwrap() {
			noToken(t, inner)
		}
	}
}

func TestPostSendsTheBytesAndNothingAboutThePerson(t *testing.T) {
	eachKind(t, func(t *testing.T, k kind) {
		file := bytes.Repeat([]byte("%PDF-1.7"), 1<<17)
		for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
			t.Run(name, func(t *testing.T) {
				if h2 && k.local {
					t.Skip("HTTP/2 needs TLS")
				}
				c, prefix := app(t, k, h2, func(w http.ResponseWriter, r *http.Request) {
					if b, _ := io.ReadAll(r.Body); !bytes.Equal(b, file) {
						t.Errorf("got %d bytes", len(b))
					}
					for name := range r.Header {
						if !slices.Contains([]string{"Content-Type", "Content-Length", "Expect", "User-Agent", "Connection", "X-Upload-Token"}, name) {
							t.Errorf("sent the header %s", name)
						}
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, "{\"id\": 7,\n \"name\": \"receipt\"}")
				})
				taken, err := c.Post(context.Background(), prefix+token, file)
				if want := (Taken{http.StatusCreated, `{"id":7,"name":"receipt"}`}); err != nil || taken != want {
					t.Errorf("got %+v, %v", taken, err)
				}
			})
		}
	})
}

func TestPostTellsTakenFromRefusedFromUnknown(t *testing.T) {
	eachKind(t, func(t *testing.T, k kind) {
		var status int
		var body, wait string
		c, prefix := app(t, k, false, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if status/100 == 3 {
				w.Header().Set("Location", "/elsewhere/"+token)
			}
			w.Header().Set("Retry-After", wait)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		})
		big := `{"error":"` + strings.Repeat("a", maxAnswer) + `"}`
		for _, tc := range []struct {
			status  int
			body    string
			wait    string
			refused *Refused
			unknown *Unknown
		}{
			{410, `{"error":"This link was used. Ask for a new one."}`, "", &Refused{410, "This link was used. Ask for a new one.", 0}, nil},
			{404, `{"error":"no link ` + token + `"}`, "", &Refused{404, "no link [token]", 0}, nil},
			{503, `{"error":"Busy."}`, "30", &Refused{503, "Busy.", 30}, nil},
			{429, ``, "-5", &Refused{429, "", 0}, nil},
			{429, ``, "99999999999999999999", &Refused{429, "", 0}, nil},
			{413, `<html>`, "", &Refused{413, "", 0}, nil},
			{413, big, "", &Refused{413, "", 0}, nil},
			{400, `{"error":{"code":1}}`, "", &Refused{400, "", 0}, nil},
			{302, ``, "", &Refused{302, "", 0}, nil},
			{307, ``, "", &Refused{307, "", 0}, nil},
			{308, ``, "", &Refused{308, "", 0}, nil},
			{502, `<html>`, "", nil, &Unknown{}},
			{504, `<html>`, "30", nil, &Unknown{Wait: 30}},
			{200, `<html>`, "", nil, &Unknown{}},
			{200, `null`, "", nil, &Unknown{}},
			{200, `["taken"]`, "", nil, &Unknown{}},
			{200, big, "", nil, &Unknown{}},
			{200, `{}` + strings.Repeat(" ", maxAnswer), "", nil, &Unknown{}},
			{201, `<html>`, "", nil, &Unknown{}},
			{202, `{}`, "", nil, &Unknown{}},
		} {
			status, body, wait = tc.status, tc.body, tc.wait
			taken, err := c.Post(context.Background(), prefix+token, []byte("file"))
			noToken(t, err)
			var refused *Refused
			var unknown *Unknown
			errors.As(err, &refused)
			errors.As(err, &unknown)
			if taken != (Taken{}) || !reflect.DeepEqual(refused, tc.refused) || !reflect.DeepEqual(unknown, tc.unknown) {
				t.Errorf("%d %.20s: got %+v, %#v, %#v, want %#v, %#v", tc.status, tc.body, taken, refused, unknown, tc.refused, tc.unknown)
			}
		}
	})
}

func TestOnlyAListedAddressWithATokenIsAccepted(t *testing.T) {
	eachKind(t, func(t *testing.T, k kind) {
		var asked atomic.Int32
		c, prefix := app(t, k, false, func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, `{}`)
		})
		host := strings.TrimSuffix(strings.TrimPrefix(prefix, "https://"), "/drop"+k.mark)
		drop, other := "/drop"+k.mark, "#"
		if k.mark == other {
			other = "/"
		}
		for _, link := range []string{
			"",
			token,
			prefix,
			prefix + token[:19],
			prefix + strings.Repeat("a", 129),
			prefix + token + "=",
			prefix + token + "/",
			prefix + token + "/x",
			prefix + "x/" + token,
			prefix + "/" + token,
			prefix + "../" + token,
			prefix + "../drop/" + token,
			prefix + "..%2f" + token,
			prefix + "%61" + token,
			prefix + token + ".pdf",
			prefix + token + "?to=evil.example",
			prefix + token + "?",
			prefix + token + "#",
			prefix + token + ";a",
			prefix + token + "\\",
			prefix + token + "\n",
			prefix + token + "\r\nHost: evil.example",
			prefix + token + "\x00",
			prefix + token + " ",
			prefix + token + " " + prefix + token,
			prefix + "\u0430" + token,
			prefix + "\uff41" + token,
			" " + prefix + token,
			"<" + prefix + token + ">",
			strings.Replace(prefix, "https", "http", 1) + token,
			strings.Replace(prefix, "https", "HTTPS", 1) + token,
			strings.Replace(prefix, "https:", "", 1) + token,
			strings.Replace(prefix, drop, "/DROP"+k.mark, 1) + token,
			strings.Replace(prefix, drop, "/dropped"+k.mark, 1) + token,
			strings.Replace(prefix, drop, "/x/../drop"+k.mark, 1) + token,
			strings.Replace(prefix, drop, "//drop"+k.mark, 1) + token,
			strings.Replace(prefix, drop, "\\drop\\", 1) + token,
			strings.Replace(prefix, drop, "/", 1) + token,
			"https://" + host + "@evil.example" + drop + token,
			"https://me@" + host + drop + token,
			"https://" + host + ".evil.example" + drop + token,
			"https://127.0.0.1" + drop + token,
			"https://evil.example" + drop + token,
			"https://" + host + "/drop" + other + token,
			"https://" + host + "/drop" + token,
			"https://" + host + "/drop##" + token,
			"https://" + host + "/drop/#" + token,
			"https://" + host + "/drop#/" + token,
			"https://" + host + "/drop%23" + token,
			"https://" + host + "/drop?#" + token,
			"https://" + host + "/drop?x=1#" + token,
			"https://" + host + "/#" + token,
			"https://" + host + "#" + token,
			"https://evil.example/?" + prefix + token,
			"https://ARCHIVE.example.com/in/" + token,
			"https://archive.example.com./in/" + token,
			"https://archive.example.com:443/in/" + token,
			"https://archive.example.com/drop/" + token,
		} {
			if _, err := c.Post(context.Background(), link, []byte("file")); !errors.Is(err, ErrLink) {
				t.Errorf("%q: got %v", link, err)
			}
		}
		if n := asked.Load(); n != 0 {
			t.Errorf("%d requests went out", n)
		}
		for _, ok := range []string{token, token[:20], strings.Repeat("-", 128)} {
			if _, err := c.Post(context.Background(), prefix+ok, []byte("file")); err != nil {
				t.Errorf("the token %q: %v", ok, err)
			}
		}
		if _, err := New(nil, nil).Post(context.Background(), prefix+token, nil); !errors.Is(err, ErrLink) {
			t.Errorf("with nothing listed: %v", err)
		}
	})
}

func TestARefusalBeforeTheWholeFileWasReadKeepsItsReason(t *testing.T) {
	eachKind(t, func(t *testing.T, k kind) {
		for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
			t.Run(name, func(t *testing.T) {
				if h2 && k.local {
					t.Skip("HTTP/2 needs TLS")
				}
				c, prefix := app(t, k, h2, func(w http.ResponseWriter, r *http.Request) {
					if (r.ProtoMajor == 2) != h2 {
						t.Errorf("spoke %s", r.Proto)
					}
					w.WriteHeader(http.StatusGone)
					_, _ = io.WriteString(w, `{"error":"expired"}`)
				})
				_, err := c.Post(context.Background(), prefix+token, bytes.Repeat([]byte("a"), 16<<20))
				var r *Refused
				if !errors.As(err, &r) || r.Reason != "expired" {
					t.Errorf("got %v", err)
				}
			})
		}
	})
}

func TestAProxyFromTheEnvironmentIsNotUsed(t *testing.T) {
	_, prefix := app(t, inPath, false, func(http.ResponseWriter, *http.Request) {})
	// Go never uses a proxy for 127.0.0.1, but does for this other name of the same Mac.
	prefix = strings.Replace(prefix, "127.0.0.1", "0.0.0.0", 1)
	_, _ = NewWith([]string{prefix}, nil, x509.NewCertPool()).Post(context.Background(), prefix+token, []byte("file"))
	if proxied.Load() {
		t.Error("the proxy was asked")
	}
}

func TestAConnectionLostAfterTheFileWentOutMayHaveDeliveredIt(t *testing.T) {
	eachKind(t, func(t *testing.T, k kind) {
		c, prefix := app(t, k, false, func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			panic(http.ErrAbortHandler)
		})
		_, err := c.Post(context.Background(), prefix+token, []byte("file"))
		if u := new(Unknown); !errors.As(err, &u) {
			t.Errorf("got %v", err)
		}
		noToken(t, err)
	})
}

// h2App is an app that turns the first upload away as one it did not work on, which
// HTTP/2 lets a client send again: at the headers, or once it has the whole file.
// It takes every later one, and counts the files it got.
func h2App(t *testing.T, afterFile bool) (c *Client, prefix string, files *atomic.Int32) {
	t.Helper()
	var tries atomic.Int32
	files = &atomic.Int32{}
	serve := func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
		if _, err := io.ReadFull(conn, make([]byte, len(http2.ClientPreface))); err != nil {
			return
		}
		f := http2.NewFramer(conn, conn)
		_ = f.WriteSettings()
		turnedAway := false
		for {
			frame, err := f.ReadFrame()
			if err != nil {
				return
			}
			id := frame.Header().StreamID
			switch frame := frame.(type) {
			case *http2.SettingsFrame:
				if !frame.IsAck() {
					_ = f.WriteSettingsAck()
				}
			case *http2.HeadersFrame:
				if turnedAway = tries.Add(1) == 1; turnedAway && !afterFile {
					_ = f.WriteRSTStream(id, http2.ErrCodeRefusedStream)
					continue
				}
				_ = f.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: []byte("\x08\x03100"), EndHeaders: true})
			case *http2.DataFrame:
				if !frame.StreamEnded() {
					continue
				}
				files.Add(1)
				if turnedAway {
					_ = f.WriteRSTStream(id, http2.ErrCodeRefusedStream)
					continue
				}
				_ = f.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: []byte("\x88"), EndHeaders: true}) // status 200
				_ = f.WriteData(id, true, []byte("{}"))
			}
		}
	}
	srv := httptest.NewUnstartedServer(nil)
	srv.TLS = &tls.Config{NextProtos: []string{"h2"}}
	srv.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){"h2": serve}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	prefix = srv.URL + "/drop/"
	return NewWith([]string{prefix}, nil, roots), prefix, files
}

func TestAnUploadTurnedAwayBeforeTheFileWentOutIsSentAgain(t *testing.T) {
	c, prefix, files := h2App(t, false)
	if _, err := c.Post(context.Background(), prefix+token, []byte("file")); err != nil || files.Load() != 1 {
		t.Errorf("got %v, and the app %d files", err, files.Load())
	}
}

func TestAFileThatWentOutIsNeverSentAgainByItself(t *testing.T) {
	c, prefix, files := h2App(t, true)
	_, err := c.Post(context.Background(), prefix+token, []byte("file"))
	if u := new(Unknown); !errors.As(err, &u) || files.Load() != 1 {
		t.Errorf("got %v, and the app %d files", err, files.Load())
	}
}

func TestAnAnswerThatNetHTTPCannotReadDoesNotShowTheToken(t *testing.T) {
	eachKind(t, func(t *testing.T, k kind) {
		c, prefix := app(t, k, false, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 "+token+"\r\n\r\n")
			_ = conn.Close()
		})
		_, err := c.Post(context.Background(), prefix+token, []byte("file"))
		if err == nil {
			t.Error("taken")
		}
		noToken(t, err)
	})
}

func TestAFileHasGoneOutOnceAByteOfItCould(t *testing.T) {
	eachKind(t, func(t *testing.T, k kind) {
		// The app hangs up when it has seen the headers, before it asks for the file.
		c, prefix := app(t, k, false, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
		if _, err := c.Post(context.Background(), prefix+token, []byte("file")); !errors.Is(err, ErrNotSent) {
			t.Errorf("no byte went out: got %v", err)
		}
		// The headers are all there is of an empty file.
		_, err := c.Post(context.Background(), prefix+token, nil)
		if u := new(Unknown); !errors.As(err, &u) {
			t.Errorf("an empty file: got %v", err)
		}
	})
}

func TestAnAnswerBeforeTheFileWentOutIsNeverTaken(t *testing.T) {
	eachKind(t, func(t *testing.T, k kind) {
		// The handler reads nothing, so the file is never asked for.
		for body, status := range map[string]int{`<html>`: http.StatusServiceUnavailable, `{}`: http.StatusOK} {
			c, prefix := app(t, k, false, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			})
			if _, err := c.Post(context.Background(), prefix+token, []byte("file")); !errors.Is(err, ErrNotSent) {
				t.Errorf("%d %s: got %v", status, body, err)
			}
		}
	})
}

func TestAFileForThisMacNeverGoesToTheInternetInstead(t *testing.T) {
	var asked atomic.Bool
	public := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(true)
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "{}")
	}))
	defer public.Close()
	roots := x509.NewCertPool()
	roots.AddCert(public.Certificate())
	gone := httptest.NewServer(nil)
	gone.Close()
	prefix := public.URL + "/drop#"
	_, err := NewWith([]string{prefix}, map[string]string{prefix: gone.URL + "/drop"}, roots).Post(context.Background(), prefix+token, []byte("file"))
	if !errors.Is(err, ErrNotSent) || asked.Load() {
		t.Errorf("got %v, and the public address was asked: %v", err, asked.Load())
	}
	noToken(t, err)
}

func TestASlowAppIsLeftWhenTheCallEnds(t *testing.T) {
	eachKind(t, func(t *testing.T, k kind) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		left := make(chan struct{})
		c, prefix := app(t, k, false, func(_ http.ResponseWriter, r *http.Request) {
			defer close(left)
			_, _ = io.Copy(io.Discard, r.Body)
			cancel()
			<-r.Context().Done()
		})
		_, err := c.Post(ctx, prefix+token, []byte("file"))
		if u := new(Unknown); !errors.As(err, &u) {
			t.Fatalf("got %v", err)
		}
		noToken(t, err)
		<-left
	})
}

func TestNothingIsSentToAnAppThatIsAwayOrCannotProveItsName(t *testing.T) {
	var asked atomic.Bool
	_, prefix := app(t, inPath, false, func(http.ResponseWriter, *http.Request) { asked.Store(true) })
	gone := httptest.NewTLSServer(nil)
	gone.Close()
	for name, p := range map[string]string{"unknown certificate": prefix, "nobody there": gone.URL + "/drop/"} {
		_, err := NewWith([]string{p}, nil, x509.NewCertPool()).Post(context.Background(), p+token, []byte("file"))
		if !errors.Is(err, ErrNotSent) {
			t.Errorf("%s: got %v", name, err)
		}
		noToken(t, err)
	}
	if asked.Load() {
		t.Error("a request went to an app with an unknown certificate")
	}
}
