package main

import (
	"strings"
	"testing"
)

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
		{"status", exitFailed, "", "not built yet"},
		{"save-login", exitFailed, "", "not built yet"},
		{"remove-login", exitFailed, "", "not built yet"},
		{"delete-history", exitFailed, "", "not built yet"},
		{"serve --user-id 501 --app a --commands c", exitFailed, "", "not built yet"},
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
		got := run(strings.Fields(tc.args), &stdout, &stderr)
		if got != tc.exit || stdout.String() != tc.out || !strings.Contains(stderr.String(), tc.err) {
			t.Errorf("%q: exit %d, out %q, err %q", tc.args, got, stdout.String(), stderr.String())
		}
	}
}
