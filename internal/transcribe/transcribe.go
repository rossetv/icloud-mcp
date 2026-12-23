// Package transcribe asks a speech-to-text service on this Mac what a voice message says.
package transcribe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/rossetv/icloud-mcp/internal/readlimit"
)

const maxAnswer = 256 << 10

var (
	// ErrUnavailable means the service did not answer, or not with a transcript.
	ErrUnavailable = errors.New("the transcription service did not answer")
	// ErrTooLong means the service refused the voice message for its length.
	ErrTooLong = errors.New("the voice message is too long to transcribe")
	// ErrRefused means the service could not read the audio.
	ErrRefused = errors.New("the transcription service could not read the voice message")
)

// Client talks to one service that answers as OpenAI's /v1/audio/transcriptions does.
type Client struct {
	url  string
	http *http.Client
}

// New returns a client for the service at url, which the configuration has checked is on this Mac.
func New(url string) *Client {
	return &Client{url: url, http: &http.Client{
		// No proxy and no redirect, so the audio goes nowhere else.
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Transcribe returns the words in audio. It ends when ctx does.
func (c *Client) Transcribe(ctx context.Context, audio []byte) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	// Writes to a bytes.Buffer do not fail.
	_ = form.WriteField("model", "whisper-1")
	_ = form.WriteField("response_format", "json")
	part, _ := form.CreateFormFile("file", "voice.caf")
	_, _ = part.Write(audio)
	_ = form.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, &body)
	if err != nil {
		return "", ErrUnavailable
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	res, err := c.http.Do(req)
	if err != nil {
		return "", failed(ctx)
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusRequestEntityTooLarge:
		return "", ErrTooLong
	case http.StatusBadRequest, http.StatusUnsupportedMediaType:
		return "", ErrRefused
	default:
		return "", ErrUnavailable
	}
	data, err := readlimit.ReadUpTo(io.LimitReader(res.Body, maxAnswer+1), maxAnswer, res.ContentLength)
	if err != nil {
		return "", failed(ctx)
	}
	var answer struct {
		Text *string `json:"text"`
	}
	if len(data) > maxAnswer || json.Unmarshal(data, &answer) != nil || answer.Text == nil {
		return "", ErrUnavailable
	}
	return strings.TrimSpace(*answer.Text), nil
}

// failed keeps the caller's own deadline apart from a service that is down.
func failed(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrUnavailable
}
