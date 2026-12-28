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
	"maps"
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

// What a command can end with, beside errStopped, errClosed and errTimeout.
var (
	errNotInstalled = errors.New("the Find My keeper is not set up there, or does not answer: run the installer's --find-my step on that Mac")
	errUnreachable  = errors.New("cannot reach that host over ssh")
	errSSHAsks      = errors.New("ssh needs an answer from you first: connect to the server once with ssh in Terminal and answer what it asks")
	errRefused      = errors.New("the server answered, but did not let your ssh key in: see \"An ssh key for the app\" in the guide")
	errFindMyOff    = errors.New("the server's Find My is off: set find_my.on in config.json there and run the installer's --find-my step")
	errOtherKey     = errors.New("the server's key is not the one kept for it: if you set Find My up anew there, run the setup again from the guide with the code the installer prints; if you did not, treat the server as broken into")
)

// saidAs is an ending with a sentence of its own, which errors.Is finds as kind.
type saidAs struct {
	kind     error
	sentence string
}

func (e saidAs) Error() string { return e.sentence }
func (e saidAs) Unwrap() error { return e.kind }

// sshElsewhere is where an ssh that knows security keys is looked for.
var sshElsewhere = []string{"/opt/homebrew/bin/ssh", "/usr/local/bin/ssh"}

// findSSH is the ssh on PATH, which may know keys that Apple's does not, such as
// security keys. An app's PATH has only Apple's, so then the others are tried. A
// false one learns nothing of the login: all that goes through ssh is sealed to
// the keeper's key.
func findSSH(elsewhere []string) string {
	if path, err := exec.LookPath("ssh"); err == nil && path != systemSSH {
		return path
	}
	return installedSSH(elsewhere)
}

// installedSSH is the ssh that findSSH gives the app, whose PATH has only Apple's.
func installedSSH(elsewhere []string) string {
	for _, path := range elsewhere {
		if _, err := exec.LookPath(path); err == nil {
			return path
		}
	}
	return systemSSH
}

// limited keeps the start of what is written and drops the rest. The buffer is
// not embedded: io.Copy would use its ReadFrom and pass the limit by.
type limited struct{ b bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	l.b.Write(p[:min(len(p), outputLimit-l.b.Len())])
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
// The command is a constant: nothing of the login is ever in an argument. Every
// ssh command goes through here, and through around where it is set.
func (a *app) keeper(ctx context.Context, host, verb string, stdin []byte) (out []byte, code int, err error) {
	if host == "" {
		if _, err := os.Stat(a.keeperPath); errors.Is(err, fs.ErrNotExist) {
			return nil, shellNotFound, nil
		}
		return execute(ctx, nil, a.keeperPath, []string{verb}, stdin, cleaned{a.stderr})
	}
	args := []string{"-T", "-o", "ConnectTimeout=10", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no"}
	var said limited // ssh's own words, only to tell how it failed
	stderr := io.MultiWriter(cleaned{a.stderr}, &said)
	if a.quiet {
		args = append(args, "-o", "BatchMode=yes")
		stderr = &said
	}
	args = append(args, "--", host, a.keeperPath+" "+verb)
	run := func(ctx context.Context) { out, code, err = execute(ctx, a.sshEnv, a.sshPath, args, stdin, stderr) }
	if a.around != nil {
		err = errStopped // until run has said otherwise: what never ran did not work
		a.around(ctx, verb, run)
	} else {
		run(ctx)
	}
	if err == nil && code == sshFailed {
		words := said.b.String()
		tooMany := strings.Contains(words, "Too many authentication failures")
		switch {
		case a.quiet && (tooMany || strings.Contains(words, "Permission denied") || strings.Contains(words, "Host key verification failed")):
			return nil, code, errSSHAsks
		// Not at save-login: an error from here ends its tries. The bracket tells
		// ssh's refusal from a connection that the system did not allow.
		case !a.quiet && verb != "save-login" && (tooMany || strings.Contains(words, "Permission denied (")):
			return nil, code, errRefused
		}
	}
	return out, code, err
}

// execute runs a program to its end, in env or, when that is nil, in this
// program's own environment.
func execute(ctx context.Context, env []string, name string, args []string, stdin []byte, stderr io.Writer) ([]byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout limited
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	// Not killed outright: ssh may be asking for a password with the echo off.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second // a shared ssh connection keeps the pipes open
	_ = cmd.Run()                   // its state says whether it ran and how it ended
	switch {
	case ctx.Err() != nil:
		return nil, 0, errStopped
	case cmd.ProcessState != nil:
		return stdout.b.Bytes(), cmd.ProcessState.ExitCode(), nil
	}
	return nil, 0, fmt.Errorf("cannot start %s", name)
}

// thisMac says whether the keeper here is one that only root could have put
// there: a plain file in folders of its owner, no link, none writable by others.
func (a *app) thisMac() error {
	for path := a.keeperPath; ; path = filepath.Dir(path) {
		fi, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) && path == a.keeperPath {
			return errNotInstalled
		}
		if err == nil {
			st, ok := fi.Sys().(*syscall.Stat_t)
			plain := fi.IsDir()
			if path == a.keeperPath {
				plain = fi.Mode().IsRegular()
			}
			if ok && plain && st.Uid == a.keeperOwner && fi.Mode().Perm()&0o022 == 0 {
				if path == a.keeperTop || path == filepath.Dir(path) {
					return nil
				}
				continue
			}
		}
		return errors.New("the Find My keeper on this Mac lies where others than root can change it, so no login goes to it: run the installer's --find-my step again")
	}
}

// failure says in a sentence why a command of the keeper did not work.
func failure(host string, code int) error {
	switch {
	case code == sshFailed && host != "":
		return errUnreachable
	case code == shellNotFound || code == keeperNotThere:
		return errNotInstalled
	}
	return errors.New("the Find My keeper failed: run the command again, and if it still fails, read its log on the server's Mac with sudo cat /Library/Logs/icloud-mcp/find-my.log")
}

// keys is the file of the public keys kept, by host. A name that is not a
// server's is passed over.
func (a *app) keys() (map[string]string, error) {
	keys := map[string]string{}
	b, err := os.ReadFile(a.keyFile())
	if errors.Is(err, fs.ErrNotExist) {
		return keys, nil
	}
	if err != nil || json.Unmarshal(b, &keys) != nil || keys == nil {
		return nil, fmt.Errorf("cannot read %s: delete it and run the setup again from the guide with the code the installer prints", a.keyFile())
	}
	maps.DeleteFunc(keys, func(host, _ string) bool { return !properName(host) })
	return keys, nil
}

func (a *app) keyFile() string { return filepath.Join(a.support, "servers.json") }

// keepKey keeps host's key and, in the same write, forgets the replaced names.
func (a *app) keepKey(host, key string, replaced ...string) error {
	keys, err := a.keys()
	if err != nil {
		return err
	}
	for _, name := range replaced {
		delete(keys, name)
	}
	keys[host] = key
	b, err := json.MarshalIndent(keys, "", "  ")
	if err == nil {
		err = os.MkdirAll(a.support, 0o700)
	}
	if err == nil {
		err = atomicfile.Write(a.keyFile(), append(b, '\n'))
	}
	return err
}
