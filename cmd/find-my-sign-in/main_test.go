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
		{"server.example.com --key abc --set-up", command{name: "set-up", host: "server.example.com", key: "abc"}},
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
		{[]string{"-oProxyCommand=x"}, exitUsage, "", "usage:"},
		{[]string{"server.example.com;id"}, exitUsage, "", "usage:"},
		{[]string{"a b"}, exitUsage, "", "usage:"},
		{[]string{""}, exitUsage, "", "usage:"},
		{[]string{"one", "two"}, exitUsage, "", "usage:"},
		{[]string{"--key"}, exitUsage, "", "usage:"},
		{[]string{"--key", "a", "--status"}, exitUsage, "", "usage:"},
		{[]string{"--status", "--remove-login"}, exitUsage, "", "usage:"},
		{[]string{"--help"}, exitUsage, "", "usage:"},
		{[]string{"--key", "a", "--set-up"}, exitUsage, "", "usage:"},
		{[]string{"server.example.com", "--set-up"}, exitUsage, "", "usage:"},
	} {
		var stdout, stderr strings.Builder
		got := run(tc.args, &stdout, &stderr)
		if got != tc.exit || stdout.String() != tc.out || !strings.Contains(stderr.String(), tc.err) {
			t.Errorf("%q: exit %d, out %q, err %q", tc.args, got, stdout.String(), stderr.String())
		}
	}
}

func TestWhichNamesAreAServers(t *testing.T) {
	for name, want := range map[string]bool{
		"server.example.com": true, "sam@server.example.com": true, "server_1:2222": true,
		"192.0.2.7": true, "sam@192.0.2.7": true, "2001:db8::7": true, "::1": true, "sam@::1": true,
		strings.Repeat("a", 255): true,
		"":                       false, "-oProxyCommand=x": false, "sam@-x": false, "-sam@server": false, ".server": false,
		"a@b@c": false, "@server": false, "sam@": false, "a b": false, "server;id": false, "a/b": false,
		"server\n": false, strings.Repeat("a", 256): false,
	} {
		if properName(name) != want {
			t.Errorf("%q: want %v", name, want)
		}
	}
}
