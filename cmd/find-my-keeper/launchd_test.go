package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/native/confine"
)

// The keeper as launchd runs it, confined and behind its real doors, needs a
// service of launchd's: with ICLOUD_MCP_DOOR=1 a throwaway agent goes into this
// user's own domain, without root, and comes out again.

// With this in the environment the test binary is that agent, over the folder.
const agentIn = "FIND_MY_KEEPER_AGENT"

const agentLabel = "test.icloud-mcp.keeper-throwaway"

func serveAsAgent(root string) {
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	data, config, requests := filepath.Join(root, "data"), filepath.Join(root, "config.json"), filepath.Join(root, "requests.log")
	settings, err := confineSelf(confine.Self, log, data, config, requests,
		func() (findmy.Settings, error) { return findmy.Settings{On: true}, nil })
	if err == nil {
		err = serve(stop, serving{
			userID: uint32(os.Getuid()), app: os.Getenv("APP_REQUIREMENT"), commands: os.Getenv("COMMANDS_REQUIREMENT"),
			dir: data, requests: requests, transport: &fakeApple{},
			settings: settings,
			// The test's own names, not the ones an installed keeper holds.
			listen: func(name, requirement string, uids func(uint32) bool, handle func(context.Context, uint32, []byte) []byte) (closer, error) {
				return listenDoor(strings.Replace(name, findmy.Door, agentLabel, 1), requirement, uids, handle)
			},
			log: log,
		})
	}
	if err != nil {
		log.Error("the agent failed", "error", err)
		os.Exit(1)
	}
}

func TestTheKeeperRunByLaunchdAnswersItsProgramsAndEnds(t *testing.T) {
	if os.Getenv("ICLOUD_MCP_DOOR") != "1" {
		t.Skip("set ICLOUD_MCP_DOOR=1 to put a throwaway agent into this user's launchd domain")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		return string(out)
	}
	if err := os.Mkdir(filepath.Join(root, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.json", "requests.log", "keeper.log"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	client, agent := filepath.Join(root, "ask"), filepath.Join(root, "keeper")
	run("clang", "-fobjc-arc", "-framework", "Foundation", "testdata/ask.m", "-o", client)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run("cp", self, agent)
	cdhash := regexp.MustCompile(`CDHash=([0-9a-f]{40})`)
	requirement := func(path, identifier string) string {
		t.Helper()
		run("codesign", "--force", "--sign", "-", "--identifier", identifier, path)
		m := cdhash.FindStringSubmatch(run("codesign", "-dvvv", path))
		if m == nil {
			t.Fatal("no cdhash")
		}
		return `identifier "` + identifier + `" and cdhash H"` + m[1] + `"`
	}
	asker, keeper := requirement(client, "test.keeper-asker"), requirement(agent, "test.keeper-agent")

	domain := "gui/" + strconv.Itoa(os.Getuid())
	bootout := func() {
		_ = exec.Command("launchctl", "bootout", domain+"/"+agentLabel).Run()
		for range 100 {
			if exec.Command("launchctl", "print", domain+"/"+agentLabel).Run() != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Error("the agent is still there")
	}
	bootout()
	t.Cleanup(bootout)
	text := strings.NewReplacer(`&`, "&amp;", `<`, "&lt;").Replace
	plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>` + agentLabel +
		`</string><key>ProgramArguments</key><array><string>` + agent + `</string></array>` +
		`<key>StandardErrorPath</key><string>` + root + `/keeper.log</string><key>EnvironmentVariables</key><dict>`
	for k, v := range map[string]string{agentIn: root, "APP_REQUIREMENT": asker, "COMMANDS_REQUIREMENT": asker} {
		plist += "<key>" + k + "</key><string>" + text(v) + "</string>"
	}
	plist += `</dict><key>MachServices</key><dict><key>` + agentLabel + `</key><true/><key>` + agentLabel + `.commands</key><true/></dict></dict></plist>`
	path := filepath.Join(root, agentLabel+".plist")
	if err := os.WriteFile(path, []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	run("launchctl", "bootstrap", domain, path)

	ask := func(service, request string) string {
		t.Helper()
		out, err := exec.Command(client, service, keeper, request).Output()
		if err != nil {
			logged, _ := os.ReadFile(filepath.Join(root, "keeper.log"))
			t.Fatalf("%s: %v\n%s", request, err, logged)
		}
		return string(out)
	}
	if got := ask(agentLabel+".commands", `{"wire":1,"ask":"status"}`); !strings.Contains(got, `"publicKey"`) {
		t.Errorf("status: %s", got)
	}
	if got := ask(agentLabel, `{"wire":1,"ask":"health"}`); !strings.Contains(got, `"notSignedIn"`) {
		t.Errorf("health: %s", got)
	}
	// It ends on its own, and the next caller starts it again.
	ended := func() bool {
		return strings.Contains(run("launchctl", "print", domain+"/"+agentLabel), "state = not running")
	}
	for range 40 {
		if ended() {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !ended() {
		t.Error("still running long after the last request")
	}
	if got := ask(agentLabel, `{"wire":1,"ask":"health"}`); !strings.Contains(got, `"notSignedIn"`) {
		t.Errorf("after it ended: %s", got)
	}
}
