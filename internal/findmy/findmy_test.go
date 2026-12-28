package findmy

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMessagesRoundTrip(t *testing.T) {
	at := time.Date(2001, 2, 3, 4, 5, 6, 0, time.FixedZone("", 3600))
	r := Request{Wire: Wire, Ask: AskHistory, Device: "0123456789ab", From: at, To: at.Add(time.Hour), Sealed: []byte{1, 2}}
	b, err := EncodeRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeRequest(b)
	if err != nil || !got.From.Equal(r.From) || got.Device != r.Device || string(got.Sealed) != string(r.Sealed) {
		t.Fatalf("got %+v, %v", got, err)
	}
	a := Answer{Wire: Wire, Fault: FaultLimit, Devices: []Device{{ID: "a", Name: "Sam's iPhone", Fix: &Fix{Latitude: 10}}}}
	b, err = EncodeAnswer(a)
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeAnswer(b)
	if err != nil || !reflect.DeepEqual(back.Devices, a.Devices) || back.Fault != a.Fault {
		t.Fatalf("got %+v, %v", back, err)
	}
}

func TestDecodeRefuses(t *testing.T) {
	big := `{"wire":1,"ask":"` + strings.Repeat("a", MaxRequestBytes) + `"}`
	cases := []struct {
		name, in string
		want     error
	}{
		{"unknown field", `{"wire":1,"ask":"devices","login":true}`, ErrMessage},
		{"data after", `{"wire":1,"ask":"devices"}{}`, ErrMessage},
		{"not json", `devices`, ErrMessage},
		{"too large", big, ErrMessage},
		{"another version", `{"wire":2,"ask":"devices","later":1}`, ErrWire},
		{"no version", `{"ask":"devices"}`, ErrWire},
	}
	for _, tc := range cases {
		if _, err := DecodeRequest([]byte(tc.in)); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestEncodeRefusesTooLarge(t *testing.T) {
	if _, err := EncodeAnswer(Answer{Devices: []Device{{Name: strings.Repeat("a", MaxAnswerBytes)}}}); !errors.Is(err, ErrMessage) {
		t.Errorf("answer: %v", err)
	}
	if _, err := EncodeRequest(Request{Sealed: make([]byte, MaxRequestBytes)}); !errors.Is(err, ErrMessage) {
		t.Errorf("request: %v", err)
	}
}

func TestParseSettings(t *testing.T) {
	off := Settings{}
	cases := []struct {
		name, in string
		want     Settings
		refused  string
	}{
		{"absent", ``, off, ""},
		{"null", `null`, off, ""},
		{"empty", `{}`, off, ""},
		{"off", `{"on":false}`, off, ""},
		{"on", `{"on":true,"family":true}`, Settings{On: true, Family: true}, ""},
		{"unknown field", `{"on":true,"familly":true}`, Settings{}, "nothing else"},
		{"wrong type", `{"on":"yes"}`, Settings{}, "nothing else"},
		{"not an object", `true`, Settings{}, "nothing else"},
	}
	for _, tc := range cases {
		got, err := ParseSettings(json.RawMessage(tc.in))
		if tc.refused != "" {
			if err == nil || !strings.Contains(err.Error(), tc.refused) || got.On {
				t.Errorf("%s: got %+v, %v; want a refusal naming %q", tc.name, got, err, tc.refused)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
}

func TestReadSettings(t *testing.T) {
	me := uint32(os.Getuid())
	write := func(t *testing.T, mode os.FileMode, body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const on = `{"listen":"x","find_my":{"on":true}}`

	if s, err := readSettings(write(t, 0o644, on), me); err != nil || !s.On {
		t.Fatalf("got %+v, %v", s, err)
	}
	link := filepath.Join(t.TempDir(), "config.json")
	if err := os.Symlink(write(t, 0o600, on), link); err != nil {
		t.Fatal(err)
	}
	openDir := write(t, 0o600, on)
	if err := os.Chmod(filepath.Dir(openDir), 0o777); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		path  string
		owner uint32
	}{
		"writable by the group":   {write(t, 0o620, on), me},
		"writable by others":      {write(t, 0o602, on), me},
		"a link":                  {link, me},
		"another user's":          {write(t, 0o600, on), me + 1},
		"in a folder open to all": {openDir, me},
		"missing":                 {filepath.Join(t.TempDir(), "config.json"), me},
		"too large":               {write(t, 0o600, on+strings.Repeat(" ", maxConfigBytes)), me},
	} {
		if s, err := readSettings(c.path, c.owner); err == nil || s.On {
			t.Errorf("%s: got %+v, %v", name, s, err)
		}
	}
	// ReadSettings itself wants root's file.
	if me != 0 {
		if _, err := ReadSettings(write(t, 0o600, on)); err == nil {
			t.Error("read a file that is not root's")
		}
	}
}

func TestPageOn(t *testing.T) {
	me := uint32(os.Getuid())
	write := func(mode os.FileMode, body string) string {
		p := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const on = `{"auth":{"mode":"cloudflare","cloudflare":{"page_audience":"abc"}}}`

	if !pageOn(write(0o644, on), me) {
		t.Fatal("a page that is set is off")
	}
	for name, body := range map[string]string{
		"token mode":     `{"auth":{"mode":"token","cloudflare":{"page_audience":"abc"}}}`,
		"no mode":        `{"auth":{"cloudflare":{"page_audience":"abc"}}}`,
		"blank":          `{"auth":{"mode":"cloudflare","cloudflare":{"page_audience":"  "}}}`,
		"absent":         `{"auth":{"mode":"cloudflare","cloudflare":{}}}`,
		"no cloudflare":  `{"auth":{"mode":"cloudflare"}}`,
		"wrong type":     `{"auth":{"mode":"cloudflare","cloudflare":{"page_audience":true}}}`,
		"not an object":  `[]`,
		"cut off":        on[:len(on)-1],
		"other settings": `{"find_my":{"on":true}}`,
	} {
		if pageOn(write(0o644, body), me) {
			t.Errorf("%s: on", name)
		}
	}
	if pageOn(write(0o666, on), me) {
		t.Error("on from a file others can write")
	}
	if me != 0 && PageOn(write(0o644, on)) {
		t.Error("on from a file that is not root's")
	}
}

func TestStatusLine(t *testing.T) {
	s := Status{Wire: Wire, On: true, PublicKey: "key", Login: LoginGood, History: HistoryNone}
	noisy := "Welcome\n" + StatusMark + `{"wire":1,"login":"none"}` + "\nsome lines\r\n" + strings.TrimSuffix(s.Line(), "\n") + "\r\nbye"
	if got, err := FindStatus([]byte(noisy)); err != nil || got != s {
		t.Errorf("got %+v, %v", got, err)
	}
	if got, err := FindStatus([]byte(StatusMark + `{"wire":2,"later":true}`)); err != nil || got.Wire != 2 {
		t.Errorf("newer keeper: got %+v, %v", got, err)
	}
	// An older keeper's line says nothing of the page, and the page is off then.
	older := StatusMark + `{"wire":1,"on":true,"publicKey":"key","login":"good","history":"none"}`
	if got, err := FindStatus([]byte(older)); err != nil || got != s {
		t.Errorf("an older line: got %+v, %v", got, err)
	}
	for _, out := range []string{"", "status: fine", StatusMark + "{", StatusMark + "{}", s.Line() + StatusMark + "cut"} {
		if _, err := FindStatus([]byte(out)); !errors.Is(err, ErrNoStatus) {
			t.Errorf("%q: %v", out, err)
		}
	}
}
