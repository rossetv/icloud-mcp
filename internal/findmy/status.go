package findmy

import (
	"encoding/json"
	"errors"
	"strings"
)

// StatusMark starts the one line of status that programs read.
const StatusMark = "find-my-status: "

// The values of Status.Login.
const (
	LoginNone       = "none"
	LoginGood       = "good"
	LoginTrouble    = "trouble"
	LoginPaused     = "paused"
	LoginEnded      = "ended"
	LoginUnreadable = "unreadable"
)

// The values of Status.History.
const (
	HistoryNone     = "none"
	HistoryGood     = "good"
	HistoryOtherKey = "otherKey"
	HistoryNewer    = "newer"
	HistoryDamaged  = "damaged"
)

// Status is what the laptop and the installer read from the keeper's status.
type Status struct {
	Wire      int    `json:"wire"`
	On        bool   `json:"on"`
	PublicKey string `json:"publicKey"`
	Login     string `json:"login"`
	History   string `json:"history"`
	// Page: the server shows the status page. The keeper knows nothing of it.
	Page bool `json:"page,omitempty"`
}

// Line gives StatusMark, the JSON and a newline.
func (s Status) Line() string {
	b, _ := json.Marshal(s) // strings, bools and an int cannot fail
	return StatusMark + string(b) + "\n"
}

// ErrNoStatus: the output holds no line of status.
var ErrNoStatus = errors.New("no Find My status in the output")

// FindStatus reads the last marked line; what a shell prints around it is passed
// over. A field it does not know is passed over too, so that the Wire of a newer
// keeper can still be read.
func FindStatus(output []byte) (Status, error) {
	lines := strings.Split(string(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		text, marked := strings.CutPrefix(lines[i], StatusMark)
		if !marked {
			continue
		}
		var s Status
		if json.Unmarshal([]byte(text), &s) != nil || s.Wire == 0 {
			break
		}
		return s, nil
	}
	return Status{}, ErrNoStatus
}
