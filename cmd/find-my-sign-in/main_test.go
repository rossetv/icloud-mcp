package main

import (
	"strings"
	"testing"
)

func TestParseArgs(t *testing.T) {
	for _, tc := range []struct {
		args string
		want command
	}{
		{"", command{}},
		{"server.example.com", command{host: "server.example.com"}},
		{"sam@server.example.com --key abc", command{host: "sam@server.example.com", key: "abc"}},
		{"--key -abc server.example.com", command{host: "server.example.com", key: "-abc"}},
		{"server.example.com --status", command{name: "status", host: "server.example.com"}},
		{"--remove-login", command{name: "remove-login"}},
	} {
		if got, err := parseArgs(strings.Fields(tc.args)); err != nil || got != tc.want {
			t.Errorf("%q: got %+v, %v", tc.args, got, err)
		}
	}
}

func TestExitStatuses(t *testing.T) {
	for _, tc := range []struct {
		args []string
		exit int
		out  string
		err  string
	}{
		{[]string{"version"}, exitDone, "dev\n", ""},
		{nil, exitFailed, "", "not built yet"},
		{[]string{"server.example.com", "--status"}, exitFailed, "", "not built yet"},
		{[]string{"-oProxyCommand=x"}, exitUsage, "", "usage:"},
		{[]string{"server.example.com;id"}, exitUsage, "", "usage:"},
		{[]string{"a b"}, exitUsage, "", "usage:"},
		{[]string{""}, exitUsage, "", "usage:"},
		{[]string{"one", "two"}, exitUsage, "", "usage:"},
		{[]string{"--key"}, exitUsage, "", "usage:"},
		{[]string{"--key", "a", "--status"}, exitUsage, "", "usage:"},
		{[]string{"--status", "--remove-login"}, exitUsage, "", "usage:"},
		{[]string{"--help"}, exitUsage, "", "usage:"},
	} {
		var stdout, stderr strings.Builder
		got := run(tc.args, &stdout, &stderr)
		if got != tc.exit || stdout.String() != tc.out || !strings.Contains(stderr.String(), tc.err) {
			t.Errorf("%q: exit %d, out %q, err %q", tc.args, got, stdout.String(), stderr.String())
		}
	}
}
