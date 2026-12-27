package main

// The other end: the keeper's commands, over ssh or on this Mac, and the keys
// this computer has kept for them.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/rossetv/icloud-mcp/internal/atomicfile"
)

const (
	systemSSH  = "/usr/bin/ssh"
	keeperPath = "/Library/PrivilegedHelperTools/io.github.rossetv.icloud-mcp.find-my"
)

// The keeper's exit statuses, ssh's and the shell's.
const (
	keeperFailed    = 1
	keeperNotTaken  = 3
	keeperNotThere  = 4
	keeperFindMyOff = 5
	shellNotFound   = 127
	sshFailed       = 255
)

const outputLimit = 64 << 10

var errNotInstalled = errors.New("the Find My keeper is not set up there, or does not answer: run the installer's --find-my step on that Mac")

// findSSH is the ssh on PATH, which may know keys that Apple's does not, such as
// security keys. A false one learns nothing of the login: all that goes through
// ssh is sealed to the keeper's key.
func findSSH() string {
	if path, err := exec.LookPath("ssh"); err == nil {
		return path
	}
	return systemSSH
}

// limited keeps the start of what is written and drops the rest.
type limited struct{ bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	l.Buffer.Write(p[:min(len(p), outputLimit-l.Len())])
	return len(p), nil
}

// printable takes out what could drive a terminal: the text is another computer's.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || unicode.IsGraphic(r) {
			return r
		}
		return -1
	}, s)
}

type cleaned struct{ w io.Writer }

func (c cleaned) Write(p []byte) (int, error) {
	_, err := io.WriteString(c.w, printable(string(p)))
	return len(p), err
}

// keeper runs one of the keeper's commands, on host or, when that is empty, here.
// The command is a constant: nothing of the login is ever in an argument.
func (a *app) keeper(ctx context.Context, host, verb string, stdin []byte) (out []byte, code int, err error) {
	name, args := a.keeperPath, []string{verb}
	if host != "" {
		name, args = a.sshPath, []string{"-T", "-o", "ConnectTimeout=10", "-o", "ClearAllForwardings=yes",
			"-o", "ForwardAgent=no", "--", host, a.keeperPath + " " + verb}
	}
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout limited
	cmd.Stdout, cmd.Stderr = &stdout, cleaned{a.stderr}
	// Not killed outright: ssh may be asking for a password with the echo off.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second // a shared ssh connection keeps the pipes open
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return nil, 0, errStopped
	case cmd.ProcessState != nil:
		return stdout.Bytes(), cmd.ProcessState.ExitCode(), nil
	case host == "" && errors.Is(err, fs.ErrNotExist):
		return nil, shellNotFound, nil
	}
	return nil, 0, fmt.Errorf("cannot start %s", name)
}

// failure says in a sentence why a command of the keeper did not work.
func failure(host string, code int) error {
	switch {
	case code == sshFailed && host != "":
		return errors.New("cannot reach that host over ssh")
	case code == shellNotFound || code == keeperNotThere:
		return errNotInstalled
	}
	return errors.New("the Find My keeper failed: run the command again, and if it still fails, read its log on the server's Mac with sudo cat /Library/Logs/icloud-mcp/find-my.log")
}

// keys is the file of the public keys kept, by host; "" is this Mac.
func (a *app) keys() (map[string]string, error) {
	keys := map[string]string{}
	b, err := os.ReadFile(a.keyFile())
	if errors.Is(err, fs.ErrNotExist) {
		return keys, nil
	}
	if err != nil || json.Unmarshal(b, &keys) != nil || keys == nil {
		return nil, fmt.Errorf("cannot read %s: delete it and run the command with --key again", a.keyFile())
	}
	return keys, nil
}

func (a *app) keyFile() string { return filepath.Join(a.support, "servers.json") }

func (a *app) keepKey(host, key string) error {
	keys, err := a.keys()
	if err != nil {
		return err
	}
	keys[host] = key
	b, err := json.MarshalIndent(keys, "", "  ")
	if err == nil {
		err = os.MkdirAll(a.support, 0o700)
	}
	if err == nil {
		err = atomicfile.Write(a.keyFile(), append(b, '\n'))
	}
	if err != nil {
		return fmt.Errorf("the login is saved, but the key could not be kept in %s: give --key again next time", a.keyFile())
	}
	return nil
}
