package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// findMy is a whole configuration with the given find_my object, or none.
func (e env) findMy(object string) string {
	body := e.cf(nil)
	if object == "" {
		return body
	}
	return strings.TrimSuffix(body, "}") + `,"find_my":` + object + "}"
}

func TestLoadFindMy(t *testing.T) {
	e := newEnv(t)
	writeReq(t, e, "identifier \"x\"\n", 0o644)
	for _, object := range []string{"", `{}`, `{"on":false}`} {
		cfg, err := e.load(t, e.findMy(object))
		if err != nil || cfg.FindMy.On || cfg.FindMy.Family || cfg.FindMyKeeper != "" {
			t.Errorf("%q: got %+v, %q, %v; want off and no requirement", object, cfg.FindMy, cfg.FindMyKeeper, err)
		}
	}
	cfg, err := e.load(t, e.findMy(`{"on":true,"family_history_days":7}`))
	if err != nil || !cfg.FindMy.On || cfg.FindMy.Family || cfg.FindMy.FamilyHistoryDays != 7 || cfg.FindMyKeeper != `identifier "x"` {
		t.Errorf("got %+v, %q, %v", cfg.FindMy, cfg.FindMyKeeper, err)
	}
	for _, object := range []string{`{"family_history_days":36501}`, `{"on":true,"other":1}`} {
		if _, err := e.load(t, e.findMy(object)); err == nil || !strings.Contains(err.Error(), "find_my") {
			t.Errorf("%q: got %v, want a refusal naming find_my", object, err)
		}
	}
}

func TestBadKeeperRequirementStillLoads(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, e env)
		// owner is who the file must belong to, where that is not this test's user.
		otherOwner bool
	}{
		{"missing", func(*testing.T, env) {}, false},
		{"empty", func(t *testing.T, e env) { writeReq(t, e, "\n", 0o644) }, false},
		{"writable by others", func(t *testing.T, e env) { writeReq(t, e, "identifier x", 0o646) }, false},
		{"link", func(t *testing.T, e env) {
			target := filepath.Join(t.TempDir(), "req")
			if err := os.WriteFile(target, []byte("identifier x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(e.dir, keeperReqName)); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"another user's", func(t *testing.T, e env) { writeReq(t, e, "identifier x", 0o644) }, true},
	}
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var log strings.Builder
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			e := newEnv(t)
			tc.setup(t, e)
			fc := e.check()
			if tc.otherOwner {
				// The config is root's, so only the requirement is asked about here.
				fc.configUID++
				if got := fc.keeperRequirement(); got != "" {
					t.Errorf("requirement %q taken", got)
				}
			} else {
				cfg, err := e.load(t, e.findMy(`{"on":true}`))
				if err != nil || !cfg.FindMy.On || cfg.FindMyKeeper != "" || cfg.GatewaySecret.Reveal() != secretB {
					t.Errorf("got %+v, %q, %v", cfg.FindMy, cfg.FindMyKeeper, err)
				}
			}
			if !strings.Contains(log.String(), keeperReqName) {
				t.Errorf("reason not logged: %q", log.String())
			}
		})
	}
}

func writeReq(t *testing.T, e env, text string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(e.dir, keeperReqName)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}
