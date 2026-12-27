// Package client is how the app asks the Find My keeper, through its door.
package client

import (
	"context"
	"errors"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/native/door"
)

type caller struct {
	requirement string
	call        func(ctx context.Context, name, requirement string, request []byte) ([]byte, error)
}

// New asks the keeper that meets the code requirement. With none there is no
// keeper to trust, and every call gives findmy.ErrNoKeeper.
func New(requirement string) findmy.Caller { return caller{requirement, door.Call} }

// Call sends r on a connection of its own. A lookup may be asked again when the
// connection was cut, which is all a caller learns of being turned away, too.
func (c caller) Call(ctx context.Context, r findmy.Request) (findmy.Answer, error) {
	if c.requirement == "" {
		return findmy.Answer{}, findmy.ErrNoKeeper
	}
	r.Wire = findmy.Wire
	request, err := findmy.EncodeRequest(r)
	if err != nil {
		return findmy.Answer{}, err
	}
	answer, err := c.call(ctx, findmy.Door, c.requirement, request)
	if errors.Is(err, door.ErrCut) {
		answer, err = c.call(ctx, findmy.Door, c.requirement, request)
	}
	switch {
	case errors.Is(err, door.ErrNotThere):
		return findmy.Answer{}, findmy.ErrNoKeeper
	case errors.Is(err, door.ErrRefused):
		return findmy.Answer{}, findmy.ErrTurnedAway
	case err != nil:
		return findmy.Answer{}, err
	}
	return findmy.DecodeAnswer(answer)
}
