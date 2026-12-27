package door

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// These tests need a service of launchd's: with ICLOUD_MCP_DOOR=1 they put a
// throwaway agent into this user's own domain, without root, and take it out again.
// The agent and the other programs are copies of this test binary, signed ad hoc.

const (
	role  = "DOOR_TEST"
	label = "test.icloud-mcp.door-throwaway"
)

func TestMain(m *testing.M) {
	switch os.Getenv(role) {
	case "serve":
		serveAll()
	case "ask":
		privileged = false
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		out, err := Call(ctx, os.Getenv("DOOR_NAME"), os.Getenv("DOOR_REQUIREMENT"), []byte(os.Getenv("DOOR_ASK")))
		fmt.Printf("%s|%v", out, err)
	case "linger":
		time.Sleep(3 * time.Second)
	default:
		code := m.Run()
		if made != "" {
			_ = os.RemoveAll(made)
		}
		os.Exit(code)
	}
}

// serveAll is the agent: four doors, which differ in whom they take.
func serveAll() {
	var served, ended, now, most atomic.Int64
	closing, last := make(chan struct{}), make(chan struct{})
	var closeOnce sync.Once
	serve := func(door string) func(context.Context, uint32, []byte) []byte {
		return func(ctx context.Context, uid uint32, request []byte) []byte {
			if string(request) == "stats" {
				return fmt.Appendf(nil, "served %d, ended %d, most %d, now %d", served.Load(), ended.Load(), most.Load(), now.Load())
			}
			served.Add(1)
			for n := now.Add(1); ; {
				if m := most.Load(); n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			defer now.Add(-1)
			switch string(request) {
			case "uid":
				return fmt.Appendf(nil, "%s %d", door, uid)
			case "pid":
				return fmt.Append(nil, os.Getpid())
			case "wait":
				<-ctx.Done()
				ended.Add(1)
				return []byte("ended")
			case "held":
				<-last
				return []byte("held to the end")
			case "largest":
				return bytes.Repeat([]byte("x"), 1<<20)
			case "larger":
				return bytes.Repeat([]byte("x"), 1<<20+1)
			case "close":
				closeOnce.Do(func() { close(closing) })
			}
			return []byte("yes")
		}
	}
	ours := func(uid uint32) bool { return uid == uint32(os.Getuid()) }
	var doors []*Listener
	for _, name := range []string{"app", "commands", "stranger", "rough"} {
		allowed := ours
		if name == "stranger" {
			allowed = func(uid uint32) bool { return !ours(uid) }
		}
		l, err := Listen(label+"."+name, os.Getenv("DOOR_"+name), allowed, serve(name))
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		doors = append(doors, l)
	}
	<-closing
	time.AfterFunc(300*time.Millisecond, func() { close(last) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, l := range doors {
		l.Close(ctx)
	}
}

// programs are what the tests run: this binary, which is the program the app's door
// wants, and copies of it.
type programs struct {
	self, agent, command, rebuilt, renamed, attacker string
	uid                                              string
}

var build = sync.OnceValues(func() (programs, error) {
	var p programs
	dir, err := os.MkdirTemp("", "door")
	if err != nil {
		return p, err
	}
	made = dir
	p.uid = strconv.Itoa(os.Getuid())
	if p.self, err = os.Executable(); err != nil {
		return p, err
	}
	run := func(name string, args ...string) {
		if err == nil {
			var out []byte
			if out, err = exec.Command(name, args...).CombinedOutput(); err != nil {
				err = fmt.Errorf("%s: %w: %s", name, err, out)
			}
		}
	}
	p.attacker = filepath.Join(dir, "attacker")
	run("clang", "-fobjc-arc", "-framework", "Foundation", "testdata/attacker.m", "-o", p.attacker)
	for path, sign := range map[*string][]string{
		&p.agent:   {"--identifier", "test.door-agent"},
		&p.command: {"--identifier", "test.door-command"},
		// The same program under the same name, but another build of it.
		&p.rebuilt: {"--identifier", "a.out", "--options", "runtime"},
		&p.renamed: {"--identifier", "test.door-other"},
	} {
		*path = filepath.Join(dir, fmt.Sprint("copy", len(sign), sign[1]))
		run("cp", p.self, *path)
		run("codesign", append([]string{"--force", "--sign", "-"}, append(sign, *path)...)...)
	}
	return p, err
})

var made string

var signed = regexp.MustCompile(`(?s)Identifier=(\S+).*CDHash=([0-9a-f]{40})`)

// only is the requirement that this program meets and no other build does.
func only(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("codesign", "-dvvv", path).CombinedOutput()
	m := signed.FindSubmatch(out)
	if err != nil || m == nil {
		t.Fatalf("%v: %s", err, out)
	}
	return fmt.Sprintf(`identifier "%s" and cdhash H"%s"`, m[1], m[2])
}

func launchctl(args ...string) ([]byte, error) {
	return exec.Command("launchctl", args...).CombinedOutput()
}

// start puts an agent into the user's domain: arguments is what it runs, env its environment.
func start(t *testing.T, env map[string]string, arguments ...string) {
	t.Helper()
	domain := "gui/" + strconv.Itoa(os.Getuid())
	stop := func() {
		_, _ = launchctl("bootout", domain+"/"+label)
		for range 100 {
			if _, err := launchctl("print", domain+"/"+label); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Errorf("the agent %s is still there", label)
	}
	stop() // one that a killed run left
	t.Cleanup(stop)
	// A run that is killed cleans up nothing, so somebody else waits for its end.
	after := exec.Command("/bin/sh", "-c", `while kill -0 "$1"; do sleep 1; done; launchctl bootout "$2"; rm -rf "$3"`,
		"sh", strconv.Itoa(os.Getpid()), domain+"/"+label, made)
	if err := after.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = after.Process.Kill(); _ = after.Wait() })
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>` + label +
		`</string><key>ThrottleInterval</key><integer>1</integer><key>ProgramArguments</key><array>`)
	for _, a := range arguments {
		b.WriteString("<string>" + a + "</string>")
	}
	b.WriteString("</array><key>EnvironmentVariables</key><dict>")
	for k, v := range env {
		b.WriteString("<key>" + k + "</key><string>" + v + "</string>")
	}
	b.WriteString("</dict><key>MachServices</key><dict>")
	for _, name := range []string{"app", "commands", "stranger", "rough"} {
		b.WriteString("<key>" + label + "." + name + "</key><true/>")
	}
	b.WriteString("</dict></dict></plist>")
	plist := filepath.Join(t.TempDir(), label+".plist")
	if err := os.WriteFile(plist, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := launchctl("bootstrap", domain, plist); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func say(t *testing.T, door, requirement, request string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := Call(ctx, label+"."+door, requirement, []byte(request))
	return string(out), err
}

// as has another program ask, and gives back what it printed.
func as(t *testing.T, program, door, requirement, request string) string {
	t.Helper()
	cmd := exec.Command(program)
	cmd.Env = append(os.Environ(), role+"=ask", "DOOR_NAME="+label+"."+door, "DOOR_REQUIREMENT="+requirement, "DOOR_ASK="+request)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return string(out)
}

func setUp(t *testing.T) programs {
	t.Helper()
	if os.Getenv("ICLOUD_MCP_DOOR") != "1" {
		t.Skip("set ICLOUD_MCP_DOOR=1 to put a throwaway agent into this user's launchd domain")
	}
	p, err := build()
	if err != nil {
		t.Fatal(err)
	}
	privileged = false
	t.Cleanup(func() { privileged = true })
	return p
}

func TestDoors(t *testing.T) {
	p := setUp(t)
	agent := only(t, p.agent)
	start(t, map[string]string{role: "serve", "DOOR_app": only(t, p.self), "DOOR_commands": only(t, p.command),
		"DOOR_stranger": only(t, p.self), "DOOR_rough": fmt.Sprintf("(%s) or (%s)", only(t, p.self), only(t, p.attacker))}, p.agent)
	stats := func() string {
		t.Helper()
		out, err := say(t, "app", agent, "stats")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// becomes waits for the agent to have seen what happened elsewhere.
	becomes := func(want string) {
		t.Helper()
		var got string
		for range 200 {
			if got = stats(); strings.Contains(got, want) {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Errorf("%q, not %q", got, want)
	}

	t.Run("the right program is answered, with its user's id", func(t *testing.T) {
		if out, err := say(t, "app", agent, "uid"); err != nil || out != "app "+p.uid {
			t.Errorf("%q, %v", out, err)
		}
	})
	t.Run("two doors in one process each take their own program", func(t *testing.T) {
		if out := as(t, p.command, "commands", agent, "uid"); out != "commands "+p.uid+"|<nil>" {
			t.Error(out)
		}
		before := stats()
		if out := as(t, p.command, "app", agent, "uid"); out != "|"+ErrCut.Error() {
			t.Error(out)
		}
		if out, err := say(t, "commands", agent, "uid"); !errors.Is(err, ErrCut) {
			t.Errorf("%q, %v", out, err)
		}
		if after := stats(); after != before {
			t.Errorf("%s, then %s", before, after)
		}
	})
	t.Run("another program is not served", func(t *testing.T) {
		before := stats()
		for _, program := range []string{p.rebuilt, p.renamed} {
			if out := as(t, program, "app", agent, "uid"); out != "|"+ErrCut.Error() {
				t.Errorf("%s: %s", program, out)
			}
		}
		if after := stats(); after != before {
			t.Errorf("%s, then %s", before, after)
		}
	})
	t.Run("a program that becomes the right one after it asked is not served", func(t *testing.T) {
		before := stats()
		pid, err := say(t, "app", agent, "pid")
		if err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(p.attacker, "swap", label+".app", pid, p.self).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		var a, b int
		_, _ = fmt.Sscanf(before, "served %d", &a)
		_, _ = fmt.Sscanf(stats(), "served %d", &b)
		if b != a+1 { // the one that asked for the process id
			t.Errorf("%d served, then %d", a, b)
		}
	})
	t.Run("another user is not served", func(t *testing.T) {
		before := stats()
		if out, err := say(t, "stranger", agent, "uid"); !errors.Is(err, ErrCut) {
			t.Errorf("%q, %v", out, err)
		}
		if after := stats(); after != before {
			t.Errorf("%s, then %s", before, after)
		}
	})
	t.Run("the answer of another program is not taken", func(t *testing.T) {
		if out, err := say(t, "app", only(t, p.rebuilt), "uid"); !errors.Is(err, ErrRefused) || out != "" {
			t.Errorf("%q, %v", out, err)
		}
	})
	t.Run("a call for the whole Mac does not reach a user's own service", func(t *testing.T) {
		privileged = true
		defer func() { privileged = false }()
		if out, err := say(t, "app", agent, "uid"); !errors.Is(err, ErrNotThere) {
			t.Errorf("%q, %v", out, err)
		}
	})
	t.Run("anything but one value of the right length closes the connection", func(t *testing.T) {
		pid, _ := say(t, "app", agent, "pid")
		out, err := exec.Command(p.attacker, "malformed", label+".rough").CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) != 12 {
			t.Fatalf("%s", out)
		}
		for _, line := range lines {
			what, outcome, _ := strings.Cut(line, ": ")
			want := "cut"
			if what == "right" || what == "first" {
				want = "answered"
			}
			if outcome != want {
				t.Errorf("%s: %s", what, outcome)
			}
		}
		if after, _ := say(t, "app", agent, "pid"); after != pid {
			t.Errorf("the agent was %s and is %s", pid, after)
		}
	})
	t.Run("the longest request and answer pass, a longer answer does not", func(t *testing.T) {
		if out, err := say(t, "app", agent, strings.Repeat("x", 128<<10)); err != nil || out != "yes" {
			t.Errorf("%q, %v", out, err)
		}
		if out, err := say(t, "app", agent, "largest"); err != nil || len(out) != 1<<20 {
			t.Errorf("%d bytes, %v", len(out), err)
		}
		if out, err := say(t, "app", agent, "larger"); !errors.Is(err, ErrCut) {
			t.Errorf("%d bytes, %v", len(out), err)
		}
	})
	t.Run("the context of a request ends when its caller goes away", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if _, err := Call(ctx, label+".app", agent, []byte("wait")); !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		becomes("ended 1,")
	})
	crowd := func(t *testing.T, request string) (leave func()) {
		t.Helper()
		cmd := exec.Command(p.attacker, "crowd", label+".rough", request)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := out.Read(make([]byte, 16)); err != nil {
			t.Error(err)
		}
		return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
	}
	t.Run("a crowd that does not hang up keeps nobody out", func(t *testing.T) {
		defer crowd(t, "uid")()
		if out, err := say(t, "rough", agent, "uid"); err != nil || out != "rough "+p.uid {
			t.Errorf("%q, %v", out, err)
		}
	})
	t.Run("a crowd is served eight at a time, and is gone when it leaves", func(t *testing.T) {
		leave := crowd(t, "wait")
		defer leave()
		if got := stats(); !strings.HasSuffix(got, "most 8, now 8") {
			t.Error(got)
		}
		if out, err := say(t, "rough", agent, "uid"); !errors.Is(err, ErrCut) {
			t.Errorf("a caller too many: %q, %v", out, err)
		}
		if out, err := say(t, "app", agent, "uid"); err != nil {
			t.Errorf("the other door: %q, %v", out, err)
		}
		leave()
		becomes("now 0")
		if out, err := say(t, "rough", agent, "uid"); err != nil {
			t.Errorf("after it left: %q, %v", out, err)
		}
	})
	t.Run("a thousand calls leave nothing in memory", func(t *testing.T) {
		pid, err := say(t, "app", agent, "pid")
		if err != nil {
			t.Fatal(err)
		}
		calls := func(n int) {
			for range n {
				if _, err := say(t, "app", agent, strings.Repeat("x", 64<<10)); err != nil {
					t.Fatal(err)
				}
				_, _ = say(t, "stranger", agent, strings.Repeat("x", 64<<10))
			}
		}
		mine := strconv.Itoa(os.Getpid())
		calls(200)
		server, client := footprint(t, pid), footprint(t, mine)
		began := time.Now()
		calls(1000)
		t.Logf("%v a pair of calls; agent %d KB, then %d; caller %d KB, then %d",
			time.Since(began)/1000, server, footprint(t, pid), client, footprint(t, mine))
		// The requests alone are 128 MB. XPC itself keeps some 200 bytes of each program it has checked.
		if grown := footprint(t, pid) - server; grown > 8<<10 {
			t.Errorf("the agent grew by %d KB", grown)
		}
		if grown := footprint(t, mine) - client; grown > 8<<10 {
			t.Errorf("the caller grew by %d KB", grown)
		}
	})
	t.Run("closing answers the request in hand, and the next start one that comes after", func(t *testing.T) {
		pid, err := say(t, "app", agent, "pid")
		if err != nil {
			t.Fatal(err)
		}
		held := make(chan string, 1)
		go func() {
			out, err := Call(context.Background(), label+".app", agent, []byte("held"))
			held <- fmt.Sprintf("%s|%v", out, err)
		}()
		inHand := func() bool { return strings.HasSuffix(stats(), "now 1") }
		for !inHand() {
			time.Sleep(10 * time.Millisecond)
		}
		if out, err := say(t, "app", agent, "close"); err != nil || out != "yes" {
			t.Fatalf("%q, %v", out, err)
		}
		time.Sleep(100 * time.Millisecond)
		for range 2 {
			next, err := say(t, "app", agent, "pid")
			if errors.Is(err, ErrCut) { // XPC had it before the door closed
				next, err = say(t, "app", agent, "pid")
			}
			if err != nil || next == pid {
				t.Errorf("answered by %s, as before by %s, %v", next, pid, err)
			}
		}
		if got := <-held; got != "held to the end|<nil>" {
			t.Error(got)
		}
	})
}

// The other way round: a program holds the name that is not the one the caller wants.
func TestAnImpostorUnderTheNameIsNotBelieved(t *testing.T) {
	p := setUp(t)
	agent := only(t, p.agent)
	start(t, nil, p.attacker, "impostor", label+".app", p.agent)
	if out, err := say(t, "app", only(t, p.attacker), "uid"); err != nil || out != "forged" {
		t.Fatalf("the impostor does not work: %q, %v", out, err)
	}
	if out, err := say(t, "app", agent, "uid"); !errors.Is(err, ErrRefused) || out != "" {
		t.Errorf("%q, %v", out, err)
	}
	if out := as(t, p.self, "app", agent, "swap"); strings.Contains(out, "forged") || strings.HasSuffix(out, "<nil>") {
		t.Errorf("one that became the right program: %s", out)
	}
}

var footprintLine = regexp.MustCompile(`Footprint: (\d+) B`)

func footprint(t *testing.T, pid string) int {
	t.Helper()
	out, err := exec.Command("footprint", "-f", "bytes", "-p", pid).CombinedOutput()
	m := footprintLine.FindSubmatch(out)
	if m == nil {
		t.Fatalf("%v: %s", err, out)
	}
	n, _ := strconv.Atoi(string(m[1]))
	return n >> 10
}
