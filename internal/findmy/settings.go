package findmy

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Settings is the find_my object of config.json. Everything is off until set.
type Settings struct {
	On     bool `json:"on"`
	Family bool `json:"family"` // false: Apple is not even asked for family devices
}

const maxConfigBytes = 1 << 20

var errConfigJSON = errors.New("config file: is not a JSON object")

// ParseSettings reads the find_my object; an absent one is off.
func ParseSettings(raw json.RawMessage) (Settings, error) {
	var s Settings
	if len(raw) == 0 || string(raw) == "null" {
		return s, nil
	}
	if !strict(raw, &s) {
		return Settings{}, errors.New("find_my: must be an object with on and family, and nothing else")
	}
	return s, nil
}

// ReadSettings takes find_my out of the config.json at path: root's file in root's
// folder, no link, and neither writable by others.
func ReadSettings(path string) (Settings, error) { return readSettings(path, 0) }

// PageOn reports whether the config.json at path turns the status page on, with
// the same distrust of the file as ReadSettings; anything wrong is off.
func PageOn(path string) bool { return pageOn(path, 0) }

func pageOn(path string, owner uint32) bool {
	b, err := readConfig(path, owner)
	if err != nil {
		return false
	}
	var cfg struct {
		Auth struct {
			Mode       string `json:"mode"`
			Cloudflare struct {
				PageAudience string `json:"page_audience"`
			} `json:"cloudflare"`
		} `json:"auth"`
	}
	return json.Unmarshal(b, &cfg) == nil && cfg.Auth.Mode == "cloudflare" && strings.TrimSpace(cfg.Auth.Cloudflare.PageAudience) != ""
}

func readSettings(path string, owner uint32) (Settings, error) {
	b, err := readConfig(path, owner)
	if err != nil {
		return Settings{}, err
	}
	// The rest of the file is the app's to check.
	var cfg struct {
		FindMy json.RawMessage `json:"find_my"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return Settings{}, errConfigJSON
	}
	return ParseSettings(cfg.FindMy)
}

func readConfig(path string, owner uint32) ([]byte, error) {
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || !rootsAlone(dir, owner) {
		return nil, errors.New("config file: its folder cannot be trusted")
	}
	f, err := os.OpenFile(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("config file: cannot be read")
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !rootsAlone(fi, owner) {
		return nil, errors.New("config file: cannot be trusted")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil || len(b) > maxConfigBytes {
		return nil, errors.New("config file: cannot be read")
	}
	return b, nil
}

// rootsAlone reports whether only owner can change what fi describes.
func rootsAlone(fi fs.FileInfo, owner uint32) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == owner && fi.Mode().Perm()&0o022 == 0
}
