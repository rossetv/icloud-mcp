// Package findmy is what the app, the keeper and the keeper's commands say to each
// other about Find My: the setting, the messages and the line of status.
package findmy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// The keeper's two doors, as Mach service names: the first is the app's, the
// second the keeper's own commands'.
const Door, CommandDoor = "io.github.rossetv.icloud-mcp.find-my", "io.github.rossetv.icloud-mcp.find-my.commands"

// Wire is the version of Request, Answer and Status.
const Wire = 1

// What a Request asks. The app may ask the first five; saveLogin, removeLogin and
// status are the commands', recorded and deleteHistory theirs as root.
const (
	AskDevices       = "devices"
	AskLocate        = "locate"
	AskHistory       = "history"
	AskLastVisit     = "lastVisit"
	AskHealth        = "health"
	AskStatus        = "status"
	AskSaveLogin     = "saveLogin"
	AskRemoveLogin   = "removeLogin"
	AskRecorded      = "recorded"
	AskDeleteHistory = "deleteHistory"
)

// Request is one question to the keeper. Only the fields its Ask uses are set.
type Request struct {
	Wire      int       `json:"wire"`
	Ask       string    `json:"ask"`
	Device    string    `json:"device,omitempty"` // our id, never Apple's
	From      time.Time `json:"from,omitzero"`
	To        time.Time `json:"to,omitzero"`
	Latitude  float64   `json:"latitude,omitempty"`
	Longitude float64   `json:"longitude,omitempty"`
	Radius    float64   `json:"radius,omitempty"` // metres
	Sealed    []byte    `json:"sealed,omitempty"` // a login, sealed to the keeper's public key
	All       bool      `json:"all,omitempty"`    // deleteHistory: every device
}

// Answer is what the keeper says to a Request.
type Answer struct {
	Wire      int        `json:"wire"`
	Fault     Fault      `json:"fault,omitempty"`
	Until     time.Time  `json:"until,omitzero"` // when a pause or a used-up limit ends
	Health    Health     `json:"health"`         // in every answer
	Devices   []Device   `json:"devices,omitempty"`
	Partial   bool       `json:"partial,omitempty"` // Apple had not finished the list
	Fresh     bool       `json:"fresh,omitempty"`   // locate: the location is new
	Recorded  []Recorded `json:"recorded,omitempty"`
	Timeline  *Timeline  `json:"timeline,omitempty"`
	Visit     *Visit     `json:"visit,omitempty"`
	On        bool       `json:"on,omitempty"`        // status only
	PublicKey string     `json:"publicKey,omitempty"` // status only
	History   Fault      `json:"history,omitempty"`   // status only
	Unchecked bool       `json:"unchecked,omitempty"` // saveLogin: kept, but Apple could not be asked
}

// Fault says why an Answer does not hold what was asked for.
type Fault string

// The faults.
const (
	FaultNone        Fault = ""
	FaultNotSignedIn Fault = "notSignedIn"
	FaultEnded       Fault = "ended"
	FaultPaused      Fault = "paused"
	FaultTrouble     Fault = "trouble"
	FaultNoNetwork   Fault = "noNetwork"
	FaultNoDevice    Fault = "noDevice"
	FaultLimit       Fault = "limit"
	FaultTooLong     Fault = "tooLong"
	FaultOtherKey    Fault = "otherKey"
	FaultNewer       Fault = "newer"
	FaultDamaged     Fault = "damaged"
	FaultOff         Fault = "off"
	FaultWire        Fault = "wire"
	FaultBadLogin    Fault = "badLogin"
	FaultOldLogin    Fault = "oldLogin"
	FaultRefused     Fault = "refused"    // saveLogin: Apple refused it
	FaultNotAllowed  Fault = "notAllowed" // that door or user may not ask this
)

// Health is how the login is doing; a zero time means never, or not now.
type Health struct {
	SignedIn    time.Time `json:"signedIn,omitzero"`
	LastGood    time.Time `json:"lastGood,omitzero"`
	PausedUntil time.Time `json:"pausedUntil,omitzero"`
	Ended       time.Time `json:"ended,omitzero"`
}

// Device is one device as Find My lists it. Name and Owner are strangers' text.
type Device struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Model  string `json:"model,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Owner  string `json:"owner,omitempty"` // empty for one's own
	Family bool   `json:"family,omitempty"`
	Fix    *Fix   `json:"fix,omitempty"` // nil: no location
}

// Fix is a location and when Apple got it.
type Fix struct {
	At        time.Time `json:"at"`
	Latitude  float64   `json:"latitude"`
	Longitude float64   `json:"longitude"`
	Accuracy  float64   `json:"accuracy"` // metres
}

// Recorded is a device the history holds.
type Recorded struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Owner  string    `json:"owner,omitempty"`
	Family bool      `json:"family,omitempty"`
	Since  time.Time `json:"since"`
}

// Timeline is one device's recorded past over a period.
type Timeline struct {
	Since time.Time `json:"since,omitzero"` // where this device's record begins
	Parts []Part    `json:"parts,omitempty"`
}

// The kinds of Part.
const (
	PartStay     = "stay"
	PartSeen     = "seen"
	PartMoving   = "moving"
	PartNoRecord = "noRecord"
)

// Part is one stretch of a Timeline.
type Part struct {
	Kind      string    `json:"kind"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Latitude  float64   `json:"latitude,omitempty"`
	Longitude float64   `json:"longitude,omitempty"`
	Accuracy  float64   `json:"accuracy,omitempty"`
}

// Visit is the last time a device was at a place.
type Visit struct {
	Found     bool      `json:"found,omitempty"`
	Seen      bool      `json:"seen,omitempty"`
	Latest    bool      `json:"latest,omitempty"` // the newest record is at the place, and is recent
	From      time.Time `json:"from,omitzero"`
	To        time.Time `json:"to,omitzero"`
	Since     time.Time `json:"since,omitzero"` // where this device's record begins
	Latitude  float64   `json:"latitude,omitempty"`
	Longitude float64   `json:"longitude,omitempty"`
	Accuracy  float64   `json:"accuracy,omitempty"`
}

// Caller asks the keeper: the app's and the commands' side.
type Caller interface {
	Call(ctx context.Context, r Request) (Answer, error)
}

var (
	// ErrNoKeeper: the keeper is not set up, or not there.
	ErrNoKeeper = errors.New("the Find My keeper is not set up or not there")
	// ErrTurnedAway: the check of who asks failed.
	ErrTurnedAway = errors.New("the Find My keeper turned this program away")
	// ErrMessage: a message that is too large or not of this shape.
	ErrMessage = errors.New("a Find My message that cannot be read")
	// ErrWire: a message of another Wire version.
	ErrWire = errors.New("a Find My message of another version")
)

// The most a message may hold as JSON.
const (
	MaxRequestBytes = 64 << 10
	MaxAnswerBytes  = 1 << 20
)

// EncodeRequest gives r as it goes through a door.
func EncodeRequest(r Request) ([]byte, error) { return encode(r, MaxRequestBytes) }

// DecodeRequest reads what came through a door: ErrMessage or ErrWire.
func DecodeRequest(b []byte) (Request, error) { return decode[Request](b, MaxRequestBytes) }

// EncodeAnswer gives a as it goes through a door.
func EncodeAnswer(a Answer) ([]byte, error) { return encode(a, MaxAnswerBytes) }

// DecodeAnswer reads the keeper's answer: ErrMessage or ErrWire.
func DecodeAnswer(b []byte) (Answer, error) { return decode[Answer](b, MaxAnswerBytes) }

// The errors are ours alone: a decoder's text can quote what it was given.
func encode(v any, max int) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil || len(b) > max {
		return nil, ErrMessage
	}
	return b, nil
}

func decode[T Request | Answer](b []byte, max int) (T, error) {
	var v, zero T
	if len(b) > max {
		return zero, ErrMessage
	}
	// The version first, since another one may have fields this one refuses.
	var head struct {
		Wire int `json:"wire"`
	}
	if json.Unmarshal(b, &head) != nil {
		return zero, ErrMessage
	}
	if head.Wire != Wire {
		return zero, ErrWire
	}
	if !strict(b, &v) {
		return zero, ErrMessage
	}
	return v, nil
}

// strict decodes one JSON value into v, with no unknown field and nothing after it.
func strict(b []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return false
	}
	_, err := dec.Token()
	return errors.Is(err, io.EOF)
}
