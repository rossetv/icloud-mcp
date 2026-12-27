package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// With this in the environment the test binary is the keeper itself.
const asKeeper = "FIND_MY_KEEPER_TEST"

func TestMain(m *testing.M) {
	if root := os.Getenv(measuredIn); root != "" {
		measureStart(root)
		os.Exit(0)
	}
	if root := os.Getenv(agentIn); root != "" {
		serveAsAgent(root)
		os.Exit(0)
	}
	if root := os.Getenv(confinedIn); root != "" {
		tryConfined(root)
		os.Exit(0)
	}
	if args := os.Getenv(asKeeper); args != "" {
		os.Exit(run(strings.Fields(args), os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func TestParseArgs(t *testing.T) {
	serve := []string{"serve", "--user-id", "501", "--app", "a", "--commands", "c"}
	for _, tc := range []struct {
		args []string
		want command
	}{
		{serve, command{name: "serve", userID: 501, app: "a", ownCaller: "c"}},
		{[]string{"delete-history"}, command{name: "delete-history"}},
		{[]string{"delete-history", "--all"}, command{name: "delete-history", all: true}},
		{[]string{"delete-history", "0123456789ab"}, command{name: "delete-history", device: "0123456789ab"}},
		{[]string{"save-login"}, command{name: "save-login"}},
	} {
		if got, err := parseArgs(tc.args); err != nil || got != tc.want {
			t.Errorf("%q: got %+v, %v", tc.args, got, err)
		}
	}
}

func TestExitStatuses(t *testing.T) {
	for _, tc := range []struct {
		args string
		exit int
		out  string
		err  string
	}{
		{"version", exitDone, "dev\n", ""},
		{"", exitUsage, "", "usage:"},
		{"login", exitUsage, "", "usage:"},
		{"status now", exitUsage, "", "usage:"},
		{"version -v", exitUsage, "", "usage:"},
		{"serve", exitUsage, "", "usage:"},
		{"serve --app a --user-id 501 --commands c", exitUsage, "", "usage:"},
		{"serve --user-id -1 --app a --commands c", exitUsage, "", "usage:"},
		{"serve --user-id 501 --app a --commands c --dir /x", exitUsage, "", "usage:"},
		{"delete-history a b", exitUsage, "", "usage:"},
		{"delete-history --every", exitUsage, "", "usage:"},
	} {
		var stdout, stderr strings.Builder
		got := run(strings.Fields(tc.args), strings.NewReader(""), &stdout, &stderr)
		if got != tc.exit || stdout.String() != tc.out || !strings.Contains(stderr.String(), tc.err) {
			t.Errorf("%q: exit %d, out %q, err %q", tc.args, got, stdout.String(), stderr.String())
		}
	}
}

func TestItServesNeitherAsRootNorAsTheUserItAnswers(t *testing.T) {
	for _, tc := range []struct {
		uid, euid int
		served    uint32
		refused   bool
	}{
		{498, 498, 501, false},
		{0, 0, 501, true},
		{498, 0, 501, true},
		{501, 501, 501, true},
		{498, 501, 501, true},
	} {
		if err := mayServe(tc.uid, tc.euid, tc.served); (err != nil) != tc.refused {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	// And serve asks, before anything else: in a process of its own, since what
	// comes after it cannot be undone.
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), asKeeper+"=serve --user-id "+strconv.Itoa(os.Getuid())+" --app a --commands c")
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState.ExitCode() != exitFailed || !strings.Contains(string(out), "does not serve as") {
		t.Errorf("%v: %s", err, out)
	}
}
