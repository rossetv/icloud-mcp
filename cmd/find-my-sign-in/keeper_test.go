package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"errors"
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
printf '%s\n' "${AS_APP-no}" >>"$d/env"
case "$*" in
*BatchMode=yes*)
	if [ -e "$d/asks" ]; then
		[ "$(cat "$d/asks")" = once ] && rm "$d/asks"
		echo 'Permission denied (publickey,password).' >&2
		exit 255
	fi
	;;
esac
n=1
if [ "$verb" = save-login ]; then
	n=$(($(cat "$d/tries" 2>/dev/null) + 1))
	echo "$n" >"$d/tries"
	cat >"$d/stdin.$n"
fi
i=0
while { [ -e "$d/hold" ] || [ -e "$d/hold.$verb" ]; } && [ $i -lt 250 ]; do sleep 0.02; i=$((i+1)); done
cat "$d/$verb.out" 2>/dev/null
cat "$d/$verb.err" >&2 2>/dev/null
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
	held           string // the command whose ssh a test holds up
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
	if err := os.Chmod(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.app = &app{
		stdout: &r.stdout, stderr: &r.stderr,
		sshPath: script, keeperPath: script, keeperTop: r.dir, keeperOwner: uint32(os.Getuid()),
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
		{"no key", nil, func(*rig) string { return "" }, "no key is kept"},
		{"a key with a letter lost", nil, func(r *rig) string { return r.public[1:] }, "not a Find My public key"},
		{"the whole setup code for a key", nil, func(r *rig) string { return "1.2.3/" + r.public + "/" + server }, "not a Find My public key"},
		{"no Chrome", func(r *rig) { r.chromeBinary = "/nowhere/chrome" }, nil, "needs Google Chrome"},
		{"ssh fails", func(r *rig) { r.file("status.exit", "255") }, nil, "cannot reach"},
		{"not installed", func(r *rig) { r.file("status.exit", "127") }, nil, "not set up"},
		{"turned away", func(r *rig) { r.file("status.exit", "4") }, nil, "not set up"},
		{"too old to say", func(r *rig) { r.file("status.out", "hello\n") }, nil, "older version"},
		{"another version", func(r *rig) { r.status(findmy.Status{Wire: findmy.Wire + 1, On: true, PublicKey: r.public}) }, nil, "different versions"},
		{"off", func(r *rig) { r.status(findmy.Status{Wire: findmy.Wire, PublicKey: r.public}) }, nil, "Find My is off"},
		{"a login it cannot read, under another key", func(r *rig) {
			r.status(findmy.Status{Wire: findmy.Wire, On: true, PublicKey: other, Login: findmy.LoginUnreadable})
		}, nil, "not the one you gave"},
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
			if r.signIns != 0 || r.read("tries") != "" || r.kept() != before || strings.Contains(r.read("args"), "remove-login") {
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
			if (err == nil) != tc.saved || (r.kept() != "") != (tc.saved && tc.host != "") {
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
	program := func(path string) string {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	onPath, first, second := program(filepath.Join(dir, "ssh")), program(filepath.Join(dir, "a")), program(filepath.Join(dir, "b"))
	none := filepath.Join(dir, "none")
	t.Chdir(dir)
	for _, tc := range []struct {
		name, path string
		elsewhere  []string
		want       string
	}{
		{"on PATH", dir, []string{first}, onPath},
		{"only Apple's on PATH", "/usr/bin", []string{none, first, second}, first},
		{"none on PATH", t.TempDir(), []string{none, second}, second},
		{"none anywhere", t.TempDir(), []string{none}, "/usr/bin/ssh"},
		{"in the current folder", ".", nil, "/usr/bin/ssh"},
	} {
		t.Setenv("PATH", tc.path)
		if got := findSSH(tc.elsewhere); got != tc.want {
			t.Errorf("%s: %s", tc.name, got)
		}
	}
}

func TestWhatTheOtherEndSaysIsCutAtTheLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t, server)
	r.file("status.out", strings.Repeat("x", 3*outputLimit))
	out, _, err := r.keeper(context.Background(), server, "status", nil)
	if err != nil || len(out) != outputLimit {
		t.Error(len(out), err)
	}
}

func TestEachEndingIsToldApart(t *testing.T) {
	const denied, unknown = "sam@server.example.com: Permission denied (publickey).\n", "Host key verification failed.\n"
	const tooMany = "Received disconnect from 192.0.2.1 port 22:2: Too many authentication failures\n"
	other := strings.Repeat("A", 43)
	for _, tc := range []struct {
		name, verb string // verb: the command that ends with 255 and says said
		said, cmd  string
		quiet      bool
		spoil      func(*rig)
		want       error
	}{
		{"ssh is refused", "status", denied, "", true, nil, errSSHAsks},
		{"ssh does not know the host", "status", unknown, "", true, nil, errSSHAsks},
		{"ssh offers more keys than are taken", "status", tooMany, "", true, nil, errSSHAsks},
		{"no server", "status", "ssh: connect to host: timed out\n", "", true, nil, errUnreachable},
		{"refused in Terminal", "status", denied, "", false, nil, errRefused},
		{"refused at removal in Terminal", "remove-login", denied, "remove-login", false, nil, errRefused},
		{"too many keys in Terminal", "status", tooMany, "", false, nil, errRefused},
		{"the system allows no connection", "status", "ssh: connect to host: Permission denied\n", "", false, nil, errUnreachable},
		{"refused at the hand-over in Terminal", "save-login", denied, "", false, nil, errUnreachable},
		{"asked at the hand-over", "save-login", denied, "", true, nil, errSSHAsks},
		{"gone at the hand-over", "save-login", "", "", true, nil, errUnreachable},
		{"gone at status", "status", "", "status", true, nil, errUnreachable},
		{"gone at removal", "remove-login", "", "remove-login", true, nil, errUnreachable},
		{"another key", "", "", "", true, func(r *rig) {
			r.status(findmy.Status{Wire: findmy.Wire, On: true, PublicKey: other})
		}, errOtherKey},
		{"no Chrome", "", "", "", true, func(r *rig) { r.chromeBinary = "/nowhere/chrome" }, errNoChrome},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, server)
			r.quiet = tc.quiet
			if tc.verb != "" {
				r.file(tc.verb+".exit", "255\n255\n255")
				r.file(tc.verb+".err", tc.said)
			}
			if tc.spoil != nil {
				tc.spoil(r)
			}
			err := r.run(command{name: tc.cmd, host: server, key: map[bool]string{true: r.public}[tc.cmd == ""]})
			if !errors.Is(err, tc.want) {
				t.Error("got", err)
			}
			if tc.quiet && r.stderr.String() != "" {
				t.Error("ssh's words were shown:", r.stderr.String())
			}
			if !tc.quiet && tc.said != "" && !strings.Contains(r.stderr.String(), tc.said) {
				t.Error("ssh's words were kept from the terminal:", r.stderr.String())
			}
			if tc.verb == "save-login" && !tc.quiet && r.read("tries") != "3\n" {
				t.Error("tries:", r.read("tries"))
			}
		})
	}
}

func TestSSHAsksNothingOnlyWhenQuietAndEachCommandGoesThroughTheWrapper(t *testing.T) {
	t.Parallel()
	r := newRig(t, server)
	var around int
	r.around = func(ctx context.Context, _ string, run func(context.Context)) { around++; run(ctx) }
	for _, quiet := range []bool{false, true} {
		r.quiet = quiet
		r.file("args", "")
		if err := r.run(command{host: server, key: r.public}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(r.read("args"), "-o BatchMode=yes -- "); got != map[bool]int{true: 2}[quiet] {
			t.Error("quiet", quiet, r.read("args"))
		}
	}
	if around != 4 {
		t.Error("around ran", around, "times")
	}
	r.around = func(ctx context.Context, _ string, run func(context.Context)) {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		run(ctx)
	}
	if err := r.run(command{name: "status", host: server}); !errors.Is(err, errStopped) {
		t.Error("ended by the wrapper:", err)
	}
	r.around = func(context.Context, string, func(context.Context)) {}
	if err := r.run(command{name: "remove-login", host: server}); !errors.Is(err, errStopped) {
		t.Error("a command that never ran passes for done:", err)
	}
	local := newRig(t, "")
	local.around = func(context.Context, string, func(context.Context)) { t.Error("this Mac was wrapped") }
	if err := local.run(command{name: "status"}); err != nil {
		t.Error(err)
	}
}

func TestALoginThatCannotBeReadIsRemovedBeforeTheSignIn(t *testing.T) {
	for _, removal := range []string{"0", "1"} {
		t.Run("removal exits "+removal, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, server)
			r.status(findmy.Status{Wire: findmy.Wire, On: true, PublicKey: r.public, Login: findmy.LoginUnreadable})
			r.file("remove-login.exit", removal)
			var before string
			r.takeLogin = func(context.Context) (login.Login, error) {
				before = r.read("args")
				return invented(), nil
			}
			err := r.run(command{host: server, key: r.public})
			var verbs []string
			for line := range strings.Lines(r.read("args")) {
				f := strings.Fields(line)
				verbs = append(verbs, f[len(f)-1])
			}
			want := "status remove-login save-login"
			if removal != "0" {
				want = "status remove-login"
				if err == nil || before != "" {
					t.Error("went on to the sign-in:", err)
				}
			} else if err != nil || !strings.Contains(before, "remove-login") {
				t.Error("not removed before the sign-in:", err)
			}
			if got := strings.Join(verbs, " "); got != want {
				t.Error(got)
			}
		})
	}
}

func TestThisMacsKeyComesFromItsOwnKeeper(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(*rig)
		given string
		want  string // in the error; empty for a sign-in that works
	}{
		{"as it is", nil, "", ""},
		{"an old entry for it", func(r *rig) {
			r.file("support/servers.json", `{"": "`+strings.Repeat("A", 43)+`"}`)
		}, "", ""},
		{"another key given", nil, strings.Repeat("A", 43), "not the one you gave"},
		{"not there", func(r *rig) { r.keeperPath = filepath.Join(r.dir, "none") }, "", "not set up"},
		{"a link", func(r *rig) {
			link := filepath.Join(r.dir, "link")
			if err := os.Symlink(r.keeperPath, link); err != nil {
				r.t.Fatal(err)
			}
			r.keeperPath = link
		}, "", "others than root"},
		{"a file others can write", func(r *rig) { chmod(r.t, r.keeperPath, 0o775) }, "", "others than root"},
		{"a folder others can write", func(r *rig) { chmod(r.t, r.dir, 0o757) }, "", "others than root"},
		{"not root's", func(r *rig) { r.keeperOwner++ }, "", "others than root"},
		{"a folder that is a link", func(r *rig) {
			link := filepath.Join(r.t.TempDir(), "link")
			if err := os.Symlink(r.dir, link); err != nil {
				r.t.Fatal(err)
			}
			r.keeperPath, r.keeperTop = filepath.Join(link, "stub"), link
		}, "", "others than root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, "")
			if err := os.MkdirAll(r.support, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.spoil != nil {
				tc.spoil(r)
			}
			before := r.kept()
			err := r.run(command{key: tc.given})
			switch {
			case tc.want == "":
				if err != nil || r.signIns != 1 {
					t.Fatal(err)
				}
				if _, _, err := seal.Open(r.private, []byte(r.read("stdin.1"))); err != nil {
					t.Error("not sealed to the keeper's key:", err)
				}
			case err == nil || !strings.Contains(err.Error(), tc.want):
				t.Error("got", err)
			case r.signIns != 0 || r.read("tries") != "":
				t.Error("a login went to it all the same")
			}
			if r.kept() != before {
				t.Error("servers.json changed:", r.kept())
			}
		})
	}
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestAKeptNameThatIsNotAServersIsPassedOver(t *testing.T) {
	t.Parallel()
	r := newRig(t, server)
	if err := os.MkdirAll(r.support, 0o700); err != nil {
		t.Fatal(err)
	}
	r.file("support/servers.json", `{"": "k", "-oProxyCommand=x": "k", "a b": "k", "192.0.2.7": "k", "sam@2001:db8::7": "k"}`)
	keys, err := r.keys()
	if err != nil || len(keys) != 2 || keys["192.0.2.7"] == "" || keys["sam@2001:db8::7"] == "" {
		t.Error(keys, err)
	}
}
