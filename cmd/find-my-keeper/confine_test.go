package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
	"github.com/rossetv/icloud-mcp/internal/keeper"
	"github.com/rossetv/icloud-mcp/internal/native/confine"
)

// With this in the environment the test binary confines itself over that folder.
const confinedIn = "FIND_MY_KEEPER_CONFINE"

// say prints whether something can be done: yes, no when the profile forbids it,
// or what else went wrong.
func say(what string, err error) {
	switch {
	case err == nil, errors.Is(err, syscall.ECONNREFUSED):
		fmt.Println(what, "yes")
	case errors.Is(err, fs.ErrPermission):
		fmt.Println(what, "no")
	default:
		fmt.Println(what, err)
	}
}

// verify asks the system, through another process, whether a certificate holds.
func verify(der []byte) error {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	_, err = cert.Verify(x509.VerifyOptions{KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
	return err
}

// tryConfined is the whole of a keeper's work, and what it must not do, after
// confining itself to the folder.
func tryConfined(root string) {
	data, config, requests := filepath.Join(root, "data"), filepath.Join(root, "config.json"), filepath.Join(root, "requests.log")
	raw, err := os.ReadFile(filepath.Join(root, "ca.pem"))
	if err != nil {
		panic(err)
	}
	block, _ := pem.Decode(raw)
	if _, err := confineSelf(confine.Self, slog.New(slog.DiscardHandler), data, config, requests, nil); err != nil {
		fmt.Println(err)
		return
	}

	_, err = os.ReadFile(config)
	say("read the setting", err)
	log, err := os.OpenFile(requests, os.O_WRONLY|os.O_APPEND, 0)
	say("append to the request log", err)

	apple := &fakeApple{}
	k := keeper.New(keeper.Options{Dir: data, Settings: findmy.Settings{On: true}, Transport: apple, Requests: log})
	ctx := context.Background()
	handle := func(door string, uid uint32, r findmy.Request) findmy.Answer { return k.Handle(ctx, door, uid, r) }
	status := handle(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskStatus})
	b, _ := invented().JSON()
	sealed, err := seal.To(status.PublicKey, b, time.Now())
	if err != nil {
		fmt.Println("no key:", err)
		return
	}
	saved := handle(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskSaveLogin, Sealed: sealed})
	k.Check(ctx)
	recorded := handle(findmy.CommandDoor, 0, findmy.Request{Ask: findmy.AskRecorded})
	removed := handle(findmy.CommandDoor, 0, findmy.Request{Ask: findmy.AskDeleteHistory, Device: recorded.Recorded[0].ID})
	k.Check(ctx)
	all := handle(findmy.CommandDoor, 0, findmy.Request{Ask: findmy.AskDeleteHistory, All: true})
	forgotten := handle(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskRemoveLogin})
	fmt.Printf("work %q %q %d %q %q %q\n", status.Fault, saved.Fault, len(recorded.Recorded), removed.Fault, all.Fault, forgotten.Fault)

	say("check a certificate", verify(block.Bytes))

	_, err = net.Dial("tcp", "127.0.0.1:443")
	say("reach port 443", err)
	_, err = net.Dial("unix", "/private/var/run/mDNSResponder")
	say("look up names", err)
	if os.Getenv("ICLOUD_MCP_LIVE") == "1" {
		c, err := tls.Dial("tcp", "example.com:443", nil)
		if err == nil {
			_ = c.Close()
		}
		say("reach a real host", err)
	}

	_, err = net.Dial("tcp", "127.0.0.1:8443")
	say("reach another port", err)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err == nil {
		_ = l.Close()
	}
	say("listen", err)
	say("start a program", exec.Command("/usr/bin/true").Run())
	_, err = os.ReadFile(filepath.Join(root, "other"))
	say("read another file", err)
	say("write another file", os.WriteFile(filepath.Join(root, "new"), nil, 0o600))
	say("write the setting", os.WriteFile(config, nil, 0o600))
}

// It cannot be undone, so another process tries it.
func TestTheConfinedKeeperDoesItsWorkAndNothingElse(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	roots, err := exec.Command("/usr/bin/security", "find-certificate", "-c", "Apple Root CA", "-p",
		"/System/Library/Keychains/SystemRootCertificates.keychain").Output()
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"ca.pem": string(roots), "config.json": "{}", "requests.log": "", "other": "x"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), confinedIn+"="+root)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// Confined or not, the system must say the same of a certificate.
	block, _ := pem.Decode(roots)
	verdict := "yes"
	if err := verify(block.Bytes); err != nil {
		verdict = err.Error()
	}
	want := []string{
		"read the setting yes", "append to the request log yes", `work "notSignedIn" "" 1 "" "" ""`,
		"check a certificate " + verdict, "reach port 443 yes", "look up names yes",
		"reach another port no", "listen no", "start a program no",
		"read another file no", "write another file no", "write the setting no",
	}
	if os.Getenv("ICLOUD_MCP_LIVE") == "1" {
		want = append(want[:6], append([]string{"reach a real host yes"}, want[6:]...)...)
	}
	if got := strings.TrimSpace(string(out)); got != strings.Join(want, "\n") {
		t.Errorf("%s", got)
	}
}
