package findmy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// Settings is the find_my object of config.json. Everything is off until set.
type Settings struct {
	On     bool `json:"on"`
	Family bool `json:"family"` // false: Apple is not even asked for family devices
	// FamilyHistoryDays is how long family history is kept; 0 records none.
	FamilyHistoryDays int `json:"family_history_days"`
	// SendFreelyTo are the addresses and numbers a send may go to without a question.
	SendFreelyTo []string `json:"send_freely_to"`
}

const (
	defaultFamilyHistoryDays = 90
	maxFamilyHistoryDays     = 36500
	maxConfigBytes           = 1 << 20
)

// phoneRe is a number with its country code, however it is spaced.
var phoneRe = regexp.MustCompile(`^\+[0-9 ().-]+$`)

// ParseSettings reads the find_my object; an absent one is off.
func ParseSettings(raw json.RawMessage) (Settings, error) {
	s := Settings{FamilyHistoryDays: defaultFamilyHistoryDays}
	if len(raw) == 0 || string(raw) == "null" {
		return s, nil
	}
	if !strict(raw, &s) {
		return Settings{}, errors.New("find_my: must be an object with on, family, family_history_days and send_freely_to, and nothing else")
	}
	if s.FamilyHistoryDays < 0 || s.FamilyHistoryDays > maxFamilyHistoryDays {
		return Settings{}, fmt.Errorf("find_my.family_history_days: must be between 0 and %d", maxFamilyHistoryDays)
	}
	for i, to := range s.SendFreelyTo {
		if !validRecipient(to) {
			return Settings{}, fmt.Errorf("find_my.send_freely_to[%d]: must be an email address or a number with +", i)
		}
	}
	return s, nil
}

func validRecipient(v string) bool {
	if strings.Contains(v, "@") {
		a, err := mail.ParseAddress(v)
		return err == nil && a.Address == v
	}
	digits := 0
	for _, r := range v {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	return phoneRe.MatchString(v) && digits >= 6 && digits <= 15
}

// ReadSettings takes find_my out of the config.json at path: root's file in root's
// folder, no link, and neither writable by others.
func ReadSettings(path string) (Settings, error) { return readSettings(path, 0) }

func readSettings(path string, owner uint32) (Settings, error) {
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || !rootsAlone(dir, owner) {
		return Settings{}, errors.New("config file: its folder cannot be trusted")
	}
	f, err := os.OpenFile(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Settings{}, errors.New("config file: cannot be read")
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !rootsAlone(fi, owner) {
		return Settings{}, errors.New("config file: cannot be trusted")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil || len(b) > maxConfigBytes {
		return Settings{}, errors.New("config file: cannot be read")
	}
	// The rest of the file is the app's to check.
	var cfg struct {
		FindMy json.RawMessage `json:"find_my"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return Settings{}, errors.New("config file: is not a JSON object")
	}
	return ParseSettings(cfg.FindMy)
}

// rootsAlone reports whether only owner can change what fi describes.
func rootsAlone(fi fs.FileInfo, owner uint32) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == owner && fi.Mode().Perm()&0o022 == 0
}
