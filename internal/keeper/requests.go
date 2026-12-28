package keeper

import (
	"fmt"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
)

// record writes the line of a request before it is answered: when, which door,
// what kind, how it went and how much was given. No device, no place, and no
// word of the asker's. What tells where a device was is not given without it.
func (k *Keeper) record(door, ask string, a findmy.Answer) findmy.Answer {
	switch door {
	case findmy.Door:
		door = "app"
	case findmy.CommandDoor:
		door = "command"
	default:
		door = "unknown"
	}
	kind, located := "unknown", false
	switch ask {
	case findmy.AskDevices, findmy.AskLocate, findmy.AskHistory, findmy.AskLastVisit:
		kind, located = ask, true
	case findmy.AskHealth, findmy.AskStatus, findmy.AskSaveLogin, findmy.AskRemoveLogin, findmy.AskRecorded, findmy.AskDeleteHistory:
		kind = ask
	}
	outcome := string(a.Fault)
	if a.Fault == findmy.FaultNone {
		outcome = "ok"
	}
	n := len(a.Devices) + len(a.Recorded)
	if a.Timeline != nil {
		n += len(a.Timeline.Parts)
	}
	if a.Visit != nil && a.Visit.Found {
		n++
	}
	k.lines.Lock()
	defer k.lines.Unlock()
	if _, err := fmt.Fprintf(k.o.Requests, "%s %s %s %s %d\n", k.now().UTC().Format(time.RFC3339), door, kind, outcome, n); err != nil {
		k.o.Log.Error("the request log cannot be written", "error", err)
		if located {
			return findmy.Answer{Wire: a.Wire, Fault: findmy.FaultTrouble, Health: a.Health}
		}
	}
	return a
}
