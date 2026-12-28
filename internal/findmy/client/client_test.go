package client

import (
	"context"
	"errors"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/native/door"
)

func TestCall(t *testing.T) {
	good, err := findmy.EncodeAnswer(findmy.Answer{Wire: findmy.Wire, Fresh: true})
	if err != nil {
		t.Fatal(err)
	}
	other := errors.New("something else")
	for name, tc := range map[string]struct {
		requirement string
		errs        []error // one for each try, then it answers
		calls       int
		want        error
	}{
		"answered":                {"req", nil, 1, nil},
		"asked again after a cut": {"req", []error{door.ErrCut}, 2, nil},
		"cut twice":               {"req", []error{door.ErrCut, door.ErrCut}, 2, door.ErrCut},
		"nobody there":            {"req", []error{door.ErrNotThere}, 1, findmy.ErrNoKeeper},
		"the wrong program":       {"req", []error{door.ErrRefused}, 1, findmy.ErrTurnedAway},
		"no requirement":          {"", nil, 0, findmy.ErrNoKeeper},
		"any other failure":       {"req", []error{other}, 1, other},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			c := caller{tc.requirement, func(_ context.Context, service, requirement string, request []byte) ([]byte, error) {
				calls++
				if r, err := findmy.DecodeRequest(request); err != nil || r.Ask != findmy.AskDevices || service != findmy.Door || requirement != tc.requirement {
					t.Errorf("sent %+v (%v) to %q held to %q", r, err, service, requirement)
				}
				if calls <= len(tc.errs) {
					return nil, tc.errs[calls-1]
				}
				return good, nil
			}}
			a, err := c.Call(context.Background(), findmy.Request{Ask: findmy.AskDevices})
			if !errors.Is(err, tc.want) || calls != tc.calls || (tc.want == nil && !a.Fresh) {
				t.Errorf("%d calls, %+v, %v; want %d calls, %v", calls, a, err, tc.calls, tc.want)
			}
		})
	}
}
