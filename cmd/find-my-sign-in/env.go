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

// ownEnvironment drops every variable but SSH_AUTH_SOCK, which the person's key
// may need: ssh, Chrome and the keeper each act on many, such as ones that name
// a program or a library to run, or a file to write secrets to.
func ownEnvironment(record func() (*user.User, error)) error {
	u, err := record()
	if err != nil || !filepath.IsAbs(u.HomeDir) {
		return errors.New("there is no home folder")
	}
	// The user's own temporary folder, where Chrome's profile goes.
	getconf := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR")
	getconf.Env = []string{}
	out, err := getconf.Output()
	tmp := strings.TrimSuffix(string(out), "\n")
	if err != nil || !filepath.IsAbs(tmp) {
		return errors.New("there is no temporary folder")
	}
	sock := os.Getenv("SSH_AUTH_SOCK")
	os.Clearenv()
	own := map[string]string{
		"HOME": u.HomeDir, "USER": u.Username, "LOGNAME": u.Username,
		"PATH":   "/usr/bin:/bin:/usr/sbin:/sbin", // what macOS gives an app
		"TMPDIR": tmp,
	}
	if sock != "" {
		own["SSH_AUTH_SOCK"] = sock
	}
	for name, value := range own {
		if err := os.Setenv(name, value); err != nil {
			return errors.New("the environment cannot be set")
		}
	}
	return nil
}
