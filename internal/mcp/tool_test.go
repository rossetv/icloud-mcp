package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"syscall"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

type echoIn struct {
	Query string `json:"query"`
}

type echoOut struct {
	Text string `json:"text"`
}

type deleteOut struct {
	Deleted []string `json:"deleted"`
}

func (o deleteOut) Audit() audit.Entry {
	return audit.Entry{ItemIDs: o.Deleted, Deleted: true, Permanent: true}
}

type previewOut struct {
	Name  string `json:"name"`
	image []byte
}

func (o previewOut) Content() []sdk.Content { return []sdk.Content{Image(o.image, "image/png")} }

func echo(_ context.Context, in echoIn) (echoOut, error) { return echoOut{Text: in.Query}, nil }

func one[Out any](k func(*Toolset, Tool, Handler[echoIn, Out]), t Tool, h Handler[echoIn, Out]) Register {
	return func(ts *Toolset) { k(ts, t, h) }
}

func TestKindsSetTheirHints(t *testing.T) {
	del := func(context.Context, echoIn) (deleteOut, error) { return deleteOut{}, nil }
	tools := listTools(t,
		one(Read[echoIn, echoOut], Tool{Name: "r", Description: "reads", OpenWorld: true}, echo),
		one(Write[echoIn, echoOut], Tool{Name: "w", Description: "writes"}, echo),
		one(Destructive[echoIn, deleteOut], Tool{Name: "d", Description: "deletes, permanently"}, del),
	)
	got := map[string]*sdk.ToolAnnotations{}
	for _, tool := range tools {
		got[tool.Name] = tool.Annotations
	}
	type hints struct{ readOnly, destructive, openWorld bool }
	want := map[string]hints{"r": {true, false, true}, "w": {false, false, false}, "d": {false, true, false}}
	for name, w := range want {
		a := got[name]
		if a == nil || a.OpenWorldHint == nil {
			t.Fatalf("%s: hints missing: %+v", name, a)
		}
		destructive := a.DestructiveHint != nil && *a.DestructiveHint
		if a.ReadOnlyHint != w.readOnly || destructive != w.destructive || *a.OpenWorldHint != w.openWorld {
			t.Errorf("%s: read-only %v destructive %v open-world %v, want %+v", name, a.ReadOnlyHint, destructive, *a.OpenWorldHint, w)
		}
		if !a.ReadOnlyHint && a.DestructiveHint == nil {
			t.Errorf("%s: destructive hint left to its default", name)
		}
	}
	checkTools(t,
		one(Read[echoIn, echoOut], Tool{Name: "r", Description: "reads"}, echo),
		one(Destructive[echoIn, deleteOut], Tool{Name: "d", Description: "deletes, permanently"}, del),
	)
}

func TestBadToolsAreRefusedAtStartup(t *testing.T) {
	cases := map[string][]Register{
		"no description": {one(Read[echoIn, echoOut], Tool{Name: "r", Description: " "}, echo)},
		"twice": {
			one(Read[echoIn, echoOut], Tool{Name: "r", Description: "reads"}, echo),
			one(Write[echoIn, echoOut], Tool{Name: "r", Description: "writes"}, echo),
		},
		"destructive without audit": {one(Destructive[echoIn, echoOut], Tool{Name: "d", Description: "deletes"}, echo)},
		"bad schema": {func(ts *Toolset) {
			Read(ts, Tool{Name: "c", Description: "chan"}, func(context.Context, echoIn) (chan int, error) { return nil, nil })
		}},
	}
	for name, regs := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := New(testDeps(&fakeAudit{}, regs...)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestCallReturnsStructuredResult(t *testing.T) {
	h := newHandler(t, testDeps(&fakeAudit{}, one(Read[echoIn, echoOut], Tool{Name: "echo", Description: "echoes"}, echo)))
	r := callTool(t, h, "echo", map[string]any{"query": "hello"})
	if r.IsError || !strings.Contains(string(r.StructuredContent), `"hello"`) {
		t.Fatalf("result %+v", r)
	}
}

type permErr struct{}

func (permErr) Error() string             { return "denied by tcc" }
func (permErr) MissingPermission() string { return "Automation for Mail" }

func TestErrorsBecomePlainToolErrors(t *testing.T) {
	block := func(ctx context.Context, _ echoIn) (echoOut, error) {
		<-ctx.Done()
		return echoOut{}, errors.New("script interrupted")
	}
	cases := []struct {
		name    string
		kind    func(*Toolset, Tool, Handler[echoIn, echoOut])
		h       Handler[echoIn, echoOut]
		want    string
		outcome string
	}{
		{"problem", Read[echoIn, echoOut], func(context.Context, echoIn) (echoOut, error) {
			return echoOut{}, fmt.Errorf("wrapped: %w", Problem("that note is locked"))
		}, "that note is locked", audit.OutcomeRefused},
		{"permission", Read[echoIn, echoOut], func(context.Context, echoIn) (echoOut, error) {
			return echoOut{}, fmt.Errorf("run: %w", permErr{})
		}, "Automation for Mail", audit.OutcomeRefused},
		{"read timeout", Read[echoIn, echoOut], block, "timed out; try again", audit.OutcomeError},
		{"write timeout", Write[echoIn, echoOut], block, "check whether it was done", audit.OutcomeError},
		{"problem after timeout", Write[echoIn, echoOut], func(ctx context.Context, _ echoIn) (echoOut, error) {
			<-ctx.Done()
			return echoOut{}, Problem("not sent: Mail was busy; try again")
		}, "not sent: Mail was busy; try again", audit.OutcomeRefused},
		{"panic", Read[echoIn, echoOut], func(context.Context, echoIn) (echoOut, error) {
			panic("secret subject line")
		}, "failed; try again", audit.OutcomeError},
		{"other read", Read[echoIn, echoOut], func(context.Context, echoIn) (echoOut, error) {
			return echoOut{}, errors.New("message not found\ngoroutine 1 [running]")
		}, "failed; try again", audit.OutcomeError},
		{"other write", Write[echoIn, echoOut], func(context.Context, echoIn) (echoOut, error) {
			return echoOut{}, fmt.Errorf("move: %w", &fs.PathError{Op: "open", Path: "/Users/example/secret.txt", Err: syscall.EIO})
		}, "failed; check whether it was done before trying again", audit.OutcomeError},
		{"not started", Write[echoIn, echoOut], func(context.Context, echoIn) (echoOut, error) {
			return echoOut{}, fmt.Errorf("%w: %w", osa.ErrNotStarted, context.DeadlineExceeded)
		}, "nothing was done; try again", audit.OutcomeError},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := &fakeAudit{}
			d := testDeps(a, one(c.kind, Tool{Name: "t", Description: "test"}, c.h))
			d.CallTimeout = 20 * time.Millisecond
			r := callTool(t, newHandler(t, d), "t", map[string]any{"query": "x"})
			if !r.IsError || !strings.Contains(r.text(), c.want) {
				t.Fatalf("result %+v, want error with %q", r, c.want)
			}
			if (strings.HasPrefix(c.name, "problem") || strings.HasPrefix(c.name, "other") || c.name == "panic") && r.text() != c.want {
				t.Fatalf("problem text %q, want it as is", r.text())
			}
			if strings.Contains(r.text(), "goroutine") || strings.Contains(r.text(), "secret") {
				t.Fatalf("leaked: %q", r.text())
			}
			if e := a.all(); len(e) != 1 || e[0].Outcome != c.outcome {
				t.Fatalf("audit %+v, want outcome %s", e, c.outcome)
			}
		})
	}
}

func TestEachCallIsAuditedWithoutContent(t *testing.T) {
	a := &fakeAudit{}
	del := func(_ context.Context, in echoIn) (deleteOut, error) {
		return deleteOut{Deleted: []string{"msg-1"}}, nil
	}
	h := newHandler(t, testDeps(a,
		one(Read[echoIn, echoOut], Tool{Name: "echo", Description: "echoes"}, echo),
		one(Destructive[echoIn, deleteOut], Tool{Name: "del", Description: "deletes, permanently"}, del),
	))
	callTool(t, h, "echo", map[string]any{"query": "private words"})
	callTool(t, h, "del", map[string]any{"query": "private words"})
	got := a.all()
	if len(got) != 2 {
		t.Fatalf("entries %+v", got)
	}
	if e := got[0]; e.Tool != "echo" || e.Outcome != audit.OutcomeOK || len(e.ItemIDs) != 0 {
		t.Errorf("read entry %+v", e)
	}
	if e := got[1]; e.Tool != "del" || len(e.ItemIDs) != 1 || e.ItemIDs[0] != "msg-1" || !e.Deleted || !e.Permanent {
		t.Errorf("delete entry %+v", e)
	}
	if strings.Contains(fmt.Sprint(got), "private") {
		t.Errorf("content in audit: %+v", got)
	}
}

func TestAuditFailureIsReportedNotHidden(t *testing.T) {
	a := &fakeAudit{err: errors.New("disk full")}
	h := newHandler(t, testDeps(a, one(Write[echoIn, echoOut], Tool{Name: "w", Description: "writes"}, echo)))
	r := callTool(t, h, "w", map[string]any{"query": "x"})
	if !r.IsError || !strings.Contains(r.text(), "do not repeat") {
		t.Fatalf("result %+v", r)
	}
}

func TestResultCarriesImage(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G'}
	h := newHandler(t, testDeps(&fakeAudit{}, func(ts *Toolset) {
		Read(ts, Tool{Name: "p", Description: "previews"}, func(context.Context, echoIn) (previewOut, error) {
			return previewOut{Name: "a.png", image: png}, nil
		})
	}))
	r := callTool(t, h, "p", map[string]any{"query": "x"})
	if r.IsError || len(r.Content) != 2 || r.Content[0].Type != "image" ||
		string(r.Content[0].Data) != string(png) || r.Content[0].MIMEType != "image/png" {
		t.Fatalf("result %+v", r)
	}
	if c := r.Content[1]; c.Type != "text" || !strings.Contains(c.Text, `"name":"a.png"`) {
		t.Fatalf("no JSON text beside the image: %+v", c)
	}
}

type targetIn struct {
	IDs []string `json:"ids"`
}

func (in targetIn) AuditTargets() []string { return in.IDs }

func TestFailedDestructiveCallAuditsItsTargets(t *testing.T) {
	a := &fakeAudit{}
	h := newHandler(t, testDeps(a, func(ts *Toolset) {
		Destructive(ts, Tool{Name: "del", Description: "deletes, permanently"}, func(context.Context, targetIn) (deleteOut, error) {
			return deleteOut{}, errors.New("lost the connection")
		})
	}))
	callTool(t, h, "del", map[string]any{"ids": []string{"msg-1", "msg-2"}})
	if e := a.all(); len(e) != 1 || e[0].Outcome != audit.OutcomeError || fmt.Sprint(e[0].ItemIDs) != "[msg-1 msg-2]" {
		t.Fatalf("audit %+v", e)
	}
}

type ptrOut struct {
	IDs []string `json:"ids"`
}

func (o *ptrOut) Audit() audit.Entry { return audit.Entry{ItemIDs: o.IDs} }

type ptrPreview struct {
	Name string `json:"name"`
}

func (o *ptrPreview) Content() []sdk.Content { return []sdk.Content{Image(nil, o.Name)} }

func TestNilResultIsAFailureNotACrash(t *testing.T) {
	nilOut := func(context.Context, echoIn) (*ptrOut, error) { return nil, nil }
	nilPreview := func(context.Context, echoIn) (*ptrPreview, error) { return nil, nil }
	regs := map[string]Register{
		"audit":   one(Destructive[echoIn, *ptrOut], Tool{Name: "t", Description: "deletes"}, nilOut),
		"content": one(Read[echoIn, *ptrPreview], Tool{Name: "t", Description: "previews"}, nilPreview),
	}
	for name, reg := range regs {
		t.Run(name, func(t *testing.T) {
			a := &fakeAudit{}
			r := callTool(t, newHandler(t, testDeps(a, reg)), "t", map[string]any{"query": "x"})
			if !r.IsError || !strings.HasPrefix(r.text(), "failed; ") {
				t.Fatalf("result %+v", r)
			}
			if e := a.all(); len(e) != 1 || e[0].Outcome != audit.OutcomeError {
				t.Fatalf("audit %+v", e)
			}
		})
	}
}

func TestUnmappedErrorLogsItsTypeNotItsText(t *testing.T) {
	var logs bytes.Buffer
	d := testDeps(&fakeAudit{}, one(Read[echoIn, echoOut], Tool{Name: "t", Description: "test"}, func(context.Context, echoIn) (echoOut, error) {
		return echoOut{}, fmt.Errorf("open: %w", &osa.Error{Kind: osa.KindUnavailable, App: "Notes"})
	}))
	d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	callTool(t, newHandler(t, d), "t", map[string]any{"query": "x"})
	if l := logs.String(); !strings.Contains(l, "*osa.Error") || !strings.Contains(l, string(osa.KindUnavailable)) || strings.Contains(l, "open:") {
		t.Fatalf("log %q", l)
	}
}

func TestAToolResultsTextWritesAmpersandsPlainlyAndKeepsAnglesEscaped(t *testing.T) {
	const in = `https://example.org/r?a=1&b=2 <b> \u0026`
	h := newHandler(t, testDeps(&fakeAudit{}, one(Read[echoIn, echoOut], Tool{Name: "r", Description: "reads"}, echo)))
	res := callTool(t, h, "r", map[string]any{"query": in})
	text := res.text()
	if !strings.Contains(text, "a=1&b=2") {
		t.Errorf("& is not written plainly: %s", text)
	}
	if strings.ContainsAny(text, "<>") || !strings.Contains(text, `\u003cb\u003e`) {
		t.Errorf("< and > are not escaped: %s", text)
	}
	var out echoOut
	if err := json.Unmarshal([]byte(text), &out); err != nil || out.Text != in {
		t.Errorf("after a round trip %q, err %v", out.Text, err)
	}
}
