package apple

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy/login"
)

// Fix is where a device was, and when.
type Fix struct {
	At                            time.Time
	Latitude, Longitude, Accuracy float64
}

// Device is one of Find My's. ID is Apple's; Owner is empty for one's own.
type Device struct {
	ID, Name, Model, Kind, Owner string
	Family                       bool
	Fix                          *Fix
}

// List is what Find My lists; Partial when Apple is still fetching the family's.
type List struct {
	Devices []Device
	Partial bool
}

type listAnswer struct {
	Content *[]struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Display  string `json:"deviceDisplayName"`
		Model    string `json:"modelDisplayName"`
		Class    string `json:"deviceClass"`
		Shared   bool   `json:"fmlyShare"`
		Person   string `json:"prsId"`
		Location *struct {
			Latitude  *float64 `json:"latitude"`
			Longitude *float64 `json:"longitude"`
			Accuracy  float64  `json:"horizontalAccuracy"`
			Millis    float64  `json:"timeStamp"`
		} `json:"location"`
	} `json:"content"`
	User struct {
		Members map[string]struct {
			First  string `json:"firstName"`
			Last   string `json:"lastName"`
			Status string `json:"deviceFetchStatus"`
		} `json:"membersInfo"`
	} `json:"userInfo"`
}

// Devices lists what Apple already has, without waking any device.
func (c *Client) Devices(ctx context.Context) (List, error) {
	status, b, err := c.find(ctx, login.InitPath, "")
	switch {
	case err != nil:
		return List{}, err
	case status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusMisdirectedRequest || status == 450:
		return List{}, ErrLapsed
	case status != http.StatusOK:
		return List{}, ErrBusy
	}
	var r listAnswer
	if json.Unmarshal(b, &r) != nil || r.Content == nil {
		return List{}, ErrBusy
	}
	var l List
	for _, d := range *r.Content {
		family := d.Shared || d.Person != ""
		if d.ID == "" || family && !c.family {
			continue
		}
		x := Device{ID: d.ID, Name: d.Name, Model: d.Display, Kind: d.Class, Family: family}
		if x.Model == "" {
			x.Model = d.Model
		}
		if family {
			m := r.User.Members[d.Person]
			x.Owner = strings.TrimSpace(m.First + " " + m.Last)
			if x.Owner == "" {
				x.Owner = "a family member"
			}
		}
		if p := d.Location; p != nil && p.Latitude != nil && p.Longitude != nil && p.Millis > 0 &&
			*p.Latitude >= -90 && *p.Latitude <= 90 && *p.Longitude >= -180 && *p.Longitude <= 180 {
			x.Fix = &Fix{At: time.UnixMilli(int64(p.Millis)).UTC(), Latitude: *p.Latitude, Longitude: *p.Longitude, Accuracy: p.Accuracy}
		}
		l.Devices = append(l.Devices, x)
	}
	for _, m := range r.User.Members {
		l.Partial = l.Partial || c.family && m.Status == "LOADING"
	}
	return l, nil
}
