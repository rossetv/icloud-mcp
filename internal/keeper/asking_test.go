package keeper

import (
	"testing"

	"github.com/rossetv/icloud-mcp/internal/findmy"
)

// An ask follows a list that has just worked, so its refusal says nothing
// about the login.
func TestAnAskRefusedAsALapseLeavesTheLogin(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"401": 401, "403": 403, "421": 421, "450": 450} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := makeWorld(t)
			w.signIn()
			w.apple.set(func(a *fakeApple) { a.asks = map[string]outcome{"own": {status: status}} })
			w.check()
			st, _ := w.k.load()
			if w.apple.count("ask:own") != 1 || w.apple.count("renew") != 0 {
				t.Error("asked", w.apple.count("ask:own"), "times,", w.apple.count("renew"), "renewals")
			}
			if a := w.ask(findmy.AskDevices); a.Fault != "" || !st.Ended.IsZero() || len(st.Login) == 0 {
				t.Error("the login did not stay:", a.Fault)
			}
		})
	}
}
