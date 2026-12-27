package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
)

// All values here are invented.
const (
	canary   = "CANARYVALUE"
	loginURL = "https://setup.icloud.com/setup/ws/1/accountLogin?clientId=" + canary
	findURL  = "https://p42-fmipweb.icloud.com/fmipservice/client/web/initClient?dsid=" + canary
	server   = "sam@server.example.com"
)

func invented() login.Login {
	cookie := func(name string) login.Cookie {
		return login.Cookie{Name: name, Value: canary, Domain: ".icloud.com", Path: "/", Expires: -1}
	}
	return login.Login{
		Cookies: []login.Cookie{cookie("X-APPLE-WEBAUTH-TOKEN"), cookie("NOT-KEPT")},
		Token:   login.Token{Token: canary}, LoginURL: loginURL, FindURL: findURL, Agent: "Browser/1.0",
	}
}

// The stub stands for ssh, and without a host for the keeper itself. It keeps
// its arguments and input, and answers from the files beside it: <command>.out,
// and <command>.exit with one status a line, one line a try.
const stub = `#!/bin/sh
d='DIR'
for last; do :; done
verb=${last##* }
printf '%s\n' "$*" >>"$d/args"
n=1
if [ "$verb" = save-login ]; then
	n=$(($(cat "$d/tries" 2>/dev/null) + 1))
	echo "$n" >"$d/tries"
	cat >"$d/stdin.$n"
fi
cat "$d/$verb.out" 2>/dev/null
code=$(sed -n "${n}p" "$d/$verb.exit" 2>/dev/null)
exit "${code:-0}"
`

type rig struct {
	*app
	t              *testing.T
	dir, public    string
	private        *ecdh.PrivateKey
	stdout, stderr strings.Builder
	signIns        int
}

// newRig is the program with a stub for ssh and a sign-in that needs no Chrome.
func newRig(t *testing.T, host string) *rig {
	t.Helper()
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, dir: t.TempDir(), private: private, public: seal.PublicKey(private)}
	script := filepath.Join(r.dir, "stub")
	if err := os.WriteFile(script, []byte(strings.Replace(stub, "DIR", r.dir, 1)), 0o755); err != nil {
		t.Fatal(err)
	}
	r.app = &app{
		stdout: &r.stdout, stderr: &r.stderr,
		sshPath: script, keeperPath: script,
		support: filepath.Join(r.dir, "support"), chromeBinary: script,
		takeLogin: func(context.Context) (login.Login, error) {
			r.signIns++
			return invented(), nil
		},
	}
	if host == "" {
		r.sshPath = "/nowhere/ssh"
	} else {
		r.keeperPath = "/opt/keeper"
	}
	r.status(findmy.Status{Wire: findmy.Wire, On: true, PublicKey: r.public})
	return r
}

func (r *rig) file(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(r.dir, name))
	return string(b)
}

func (r *rig) status(s findmy.Status) { r.file("status.out", s.Line()) }

func (r *rig) kept() string {
	b, _ := os.ReadFile(r.keyFile())
	return string(b)
}

func TestNobodySignsInWhenTheOtherEndCannotTakeTheLogin(t *testing.T) {
	other := strings.Repeat("A", 43)
	for _, tc := range []struct {
		name  string
		spoil func(*rig)
		key   func(*rig) string // the one given
		want  string
	}{
		{"no key", nil, func(*rig) string { return "" }, "--key"},
		{"no Chrome", func(r *rig) { r.chromeBinary = "/nowhere/chrome" }, nil, "needs Google Chrome"},
		{"ssh fails", func(r *rig) { r.file("status.exit", "255") }, nil, "cannot reach"},
		{"not installed", func(r *rig) { r.file("status.exit", "127") }, nil, "not set up"},
		{"turned away", func(r *rig) { r.file("status.exit", "4") }, nil, "not set up"},
		{"too old to say", func(r *rig) { r.file("status.out", "hello\n") }, nil, "older version"},
		{"another version", func(r *rig) { r.status(findmy.Status{Wire: findmy.Wire + 1, On: true, PublicKey: r.public}) }, nil, "different versions"},
		{"off", func(r *rig) { r.status(findmy.Status{Wire: findmy.Wire, PublicKey: r.public}) }, nil, "Find My is off"},
		{"a login the keeper cannot read", func(r *rig) {
			r.status(findmy.Status{Wire: findmy.Wire, On: true, PublicKey: r.public, Login: findmy.LoginUnreadable})
		}, nil, "remove the login first, with find-my-sign-in " + server + " --remove-login"},
		{"nor the key it is under", func(r *rig) {
			r.status(findmy.Status{Wire: findmy.Wire, On: true, Login: findmy.LoginUnreadable})
		}, nil, "could not open its key or its folder"},
		{"not the key given", func(r *rig) { r.status(findmy.Status{Wire: findmy.Wire, On: true, PublicKey: other}) }, nil, "not the one you gave"},
		{"not the key kept", func(r *rig) {
			if err := r.keepKey(server, other); err != nil {
				r.t.Fatal(err)
			}
		}, func(*rig) string { return "" }, "not the one kept"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, server)
			if tc.spoil != nil {
				tc.spoil(r)
			}
			key := r.public
			if tc.key != nil {
				key = tc.key(r)
			}
			before := r.kept()
			err := r.run(command{host: server, key: key})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Error("got", err)
			}
			if r.signIns != 0 || r.read("tries") != "" || r.kept() != before {
				t.Error("signed in, handed over or kept a key all the same")
			}
		})
	}
}

func TestTheLoginGoesSealedOnStandardInputAndTheKeyIsKept(t *testing.T) {
	t.Parallel()
	r := newRig(t, server)
	// A shell's start-up files print too, and what the other end says is not
	// to drive the terminal.
	r.file("status.out", "welcome\n"+r.read("status.out")+"bye\n")
	r.file("save-login.out", "The login is saved\x1b[2J.\n")
	if err := r.run(command{host: server, key: r.public}); err != nil {
		t.Fatal(err)
	}
	want := "-T -o ConnectTimeout=10 -o ClearAllForwardings=yes -o ForwardAgent=no -- " + server + " /opt/keeper status\n" +
		"-T -o ConnectTimeout=10 -o ClearAllForwardings=yes -o ForwardAgent=no -- " + server + " /opt/keeper save-login\n"
	if got := r.read("args"); got != want {
		t.Error("ssh was given:\n" + got)
	}
	sealed := r.read("stdin.1")
	if strings.Contains(sealed+r.stdout.String()+r.stderr.String()+r.kept(), canary) {
		t.Error("a value of the login is readable on the way, on the screen or in the key file")
	}
	if !strings.Contains(r.stdout.String(), "The login is saved[2J.") || !strings.Contains(r.stdout.String(), "Sign Out Of All Browsers") {
		t.Error(r.stdout.String())
	}
	plain, _, err := seal.Open(r.private, []byte(sealed))
	if err != nil {
		t.Fatal(err)
	}
	l, err := login.Parse(plain)
	if err != nil || len(l.Cookies) != 1 || l.Token.Token != canary {
		t.Error("not the trimmed login", err)
	}
	if info, err := os.Stat(r.keyFile()); err != nil || info.Mode().Perm() != 0o600 || !strings.Contains(r.kept(), r.public) {
		t.Error("the key is not kept, or others can read it", err)
	}
	// The next time, the kept key will do.
	if err := r.run(command{host: server}); err != nil {
		t.Error(err)
	}
}

func TestTheHandOverIsTriedAgainOnlyWhenItMayHelp(t *testing.T) {
	for _, tc := range []struct {
		name, host, exits string
		tries             string
		saved             bool
	}{
		{"ssh, then the keeper fails", server, "255\n1\n0", "3\n", true},
		{"three failures", server, "1\n1\n1\n0", "3\n", false},
		{"not taken", server, "3", "1\n", false},
		{"not there", server, "4", "1\n", false},
		{"off", server, "5", "1\n", false},
		{"on this Mac", "", "1\n0", "2\n", true},
		{"255 is not ssh on this Mac", "", "255\n0", "1\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, tc.host)
			r.file("save-login.exit", tc.exits)
			err := r.run(command{host: tc.host, key: r.public})
			if (err == nil) != tc.saved || (r.kept() != "") != tc.saved {
				t.Error("saved:", err, r.kept())
			}
			if got := r.read("tries"); got != tc.tries {
				t.Error("tries", got)
			}
			if tc.tries == "3\n" && !bytes.Equal([]byte(r.read("stdin.1")), []byte(r.read("stdin.3"))) {
				t.Error("not the same sealed bytes each time")
			}
		})
	}
}

func TestStatusAndRemoveLoginNeedNoKey(t *testing.T) {
	t.Parallel()
	r := newRig(t, server)
	r.file("status.out", "Signed in.\n"+r.read("status.out"))
	if err := r.run(command{name: "status", host: server}); err != nil || r.stdout.String() != "Signed in.\n" {
		t.Errorf("%v: %q", err, r.stdout.String())
	}
	if err := r.run(command{name: "remove-login", host: server}); err != nil || !strings.HasSuffix(r.read("args"), " /opt/keeper remove-login\n") {
		t.Error(err, r.read("args"))
	}
	r.file("remove-login.exit", "1")
	if err := r.run(command{name: "remove-login", host: server}); err == nil {
		t.Error("a failed removal passes for done")
	}
	if r.signIns != 0 {
		t.Error("signed in")
	}
}

func TestAKeeperThatIsNotOnThisMacIsSaidToBeNotSetUp(t *testing.T) {
	t.Parallel()
	r := newRig(t, "")
	r.keeperPath = "/nowhere/keeper"
	if err := r.run(command{name: "status"}); !errors.Is(err, errNotInstalled) {
		t.Error(err)
	}
}

func TestTheSSHOfThePersonsPathIsUsed(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "ssh")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, tc := range []struct{ name, path, want string }{
		{"on PATH", dir, fake},
		{"none there", t.TempDir(), "/usr/bin/ssh"},
		{"in the current folder", ".", "/usr/bin/ssh"},
	} {
		t.Setenv("PATH", tc.path)
		a, err := newApp(io.Discard, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if a.sshPath != tc.want {
			t.Errorf("%s: %s", tc.name, a.sshPath)
		}
	}
}
