// Package dialogs shows the sign-in app's windows through osascript. A window
// has no field, shows fixed words and the server's name, and ends by itself.
// Only the exact name of the button that goes on lets the caller go on.
package dialogs

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// Windows shows the windows, one process for each.
type Windows struct {
	Osascript string // empty: /usr/bin/osascript
}

// Choice is the answer to the first question.
type Choice int

// The zero Choice is Cancel, as is every answer that is not another's button.
const (
	Cancel Choice = iota
	SignIn
	Remove
)

// Wait is how the waiting window ended.
type Wait int

const (
	Ended     Wait = iota // the context ended and the window is gone
	Cancelled             // Cancel, or the window failed
	GaveUp                // nobody pressed anything in time
)

// Message is a window that only tells.
type Message int

const (
	Removed Message = iota
	SignedIn
	SignedInPage
	NoServer
	SSHAsks
	TooSlow
	OtherKey
	NotSetUp
	NoChrome
	Failed
	MayBeDone
	FindMyOff
	NoKeeper
)

// Which asks which of the servers is meant, with none chosen beforehand, and
// gives its place in names. Equal names cannot be told apart and count as Cancel.
func (w Windows) Which(ctx context.Context, names []string) (i int, ok bool) {
	if len(names) == 0 || len(slices.Compact(slices.Sorted(slices.Values(names)))) != len(names) {
		return 0, false
	}
	answer, err := w.run(ctx, listLimit, listScript, names...)
	if err != nil || answer == "" {
		return 0, false
	}
	if i = slices.Index(names, answer); i < 0 {
		return 0, false
	}
	return i, true
}

// Ask is the first question: sign in to server, remove its login, or neither.
func (w Windows) Ask(ctx context.Context, server string) Choice {
	switch w.pressed(ctx, question, server) {
	case "Sign in":
		return SignIn
	case "Remove login":
		return Remove
	}
	return Cancel
}

// ConfirmRemove asks a second time before a login is removed.
func (w Windows) ConfirmRemove(ctx context.Context, server string) bool {
	return w.pressed(ctx, removal, server) == "Remove login"
}

// Waiting shows that server is being reached, until ctx ends.
func (w Windows) Waiting(ctx context.Context, server string) Wait {
	answer, err := w.run(ctx, waiting.limit(), waiting.script(), server)
	switch {
	case ctx.Err() != nil:
		return Ended
	case errors.Is(err, context.DeadlineExceeded), err == nil && answer == "":
		return GaveUp
	}
	return Cancelled
}

// Say shows a message until it is read or its time is up.
func (w Windows) Say(ctx context.Context, m Message) {
	w.pressed(ctx, messages[m])
}

// pressed is the name of the button pressed, empty where there is none to trust.
func (w Windows) pressed(ctx context.Context, d dialog, args ...string) string {
	answer, err := w.run(ctx, d.limit(), d.script(), args...)
	if err != nil {
		return ""
	}
	return answer
}

// run shows one window and gives what its script printed. The process is ended,
// and its window with it, when ctx ends or limit is over.
func (w Windows) run(ctx context.Context, limit time.Duration, script string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	path := w.Osascript
	if path == "" {
		path = "/usr/bin/osascript"
	}
	cmd := exec.CommandContext(ctx, path, append([]string{"-e", script, "--"}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=en_US.UTF-8"}
	// Standard error is dropped: osascript writes harmless lines there.
	var stdout answer
	cmd.Stdout = &stdout
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(stdout.buf.String(), "\n"), nil
}

// answer holds no more than a server's name needs.
type answer struct{ buf bytes.Buffer }

func (a *answer) Write(p []byte) (int, error) {
	if a.buf.Len()+len(p) > 1024 {
		return 0, errors.New("answer too long")
	}
	return a.buf.Write(p)
}
