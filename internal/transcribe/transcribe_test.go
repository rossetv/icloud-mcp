package transcribe

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTranscribe(t *testing.T) {
	var status int
	var answer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		if b, _ := io.ReadAll(f); string(b) != "audio" || r.FormValue("response_format") != "json" || r.FormValue("model") == "" {
			t.Errorf("sent %q %v", b, r.Form)
		}
		w.Header().Set("Location", "http://example.com/")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	for _, tc := range []struct {
		status int
		answer string
		text   string
		err    error
	}{
		{200, `{"text":" On my way\n"}`, "On my way", nil},
		{200, `{"text":""}`, "", nil},
		{200, `{}`, "", ErrUnavailable},
		{200, `<html>`, "", ErrUnavailable},
		{200, `{"text":"` + strings.Repeat("a", maxAnswer) + `"}`, "", ErrUnavailable},
		{302, ``, "", ErrUnavailable},
		{413, ``, "", ErrTooLong},
		{415, ``, "", ErrRefused},
		{502, ``, "", ErrUnavailable},
	} {
		status, answer = tc.status, tc.answer
		if text, err := New(srv.URL).Transcribe(context.Background(), []byte("audio")); text != tc.text || !errors.Is(err, tc.err) {
			t.Errorf("%d %.20s: %q %v", tc.status, tc.answer, text, err)
		}
	}
	srv.Close()
	if _, err := New(srv.URL).Transcribe(context.Background(), []byte("audio")); !errors.Is(err, ErrUnavailable) {
		t.Errorf("nobody there: %v", err)
	}
}

func TestTranscribeEndsWithTheCall(t *testing.T) {
	left := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
		close(left)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := New(srv.URL).Transcribe(ctx, []byte("audio")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Error("the service was not told")
	}
}
