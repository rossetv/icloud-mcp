package main

// The app's environment. Whoever opens the app can set any variable in it
// (open --env), so the app makes its own.

import (
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// userRecord is this user as macOS records it. LookupId never looks at $HOME.
func userRecord() (*user.User, error) { return user.LookupId(strconv.Itoa(os.Getuid())) }

// environment is all the app runs with. It keeps no variable but the ssh agent's
// socket, which the person's key may need: ssh, Chrome and the keeper each act on
// many, such as ones that name a program or a library to run, or a file to write
// secrets to.
func environment(record func() (*user.User, error), sock string) ([]string, error) {
	u, err := record()
	if err != nil || !filepath.IsAbs(u.HomeDir) {
		return nil, errors.New("there is no home folder")
	}
	// The user's own temporary folder, where Chrome's profile goes.
	getconf := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR")
	getconf.Env = []string{}
	out, err := getconf.Output()
	tmp := strings.TrimSuffix(string(out), "\n")
	if err != nil || !filepath.IsAbs(tmp) {
		return nil, errors.New("there is no temporary folder")
	}
	env := []string{
		"HOME=" + u.HomeDir, "USER=" + u.Username, "LOGNAME=" + u.Username,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin", // what macOS gives an app
		"TMPDIR=" + tmp,
	}
	if sock != "" {
		env = append(env, "SSH_AUTH_SOCK="+sock)
	}
	return env, nil
}

// appsEnvironment is the app's environment as told from Terminal, where a shell
// may name another agent than the one macOS gives an app.
func appsEnvironment() ([]string, error) {
	// No answer is no socket.
	sock, _ := exec.Command("/bin/launchctl", "getenv", "SSH_AUTH_SOCK").Output()
	return environment(userRecord, strings.TrimSuffix(string(sock), "\n"))
}

// ownEnvironment replaces this program's environment with the app's.
func ownEnvironment(record func() (*user.User, error)) error {
	env, err := environment(record, os.Getenv("SSH_AUTH_SOCK"))
	if err != nil {
		return err
	}
	os.Clearenv()
	for _, v := range env {
		name, value, _ := strings.Cut(v, "=")
		if err := os.Setenv(name, value); err != nil {
			return errors.New("the environment cannot be set")
		}
	}
	return nil
}
