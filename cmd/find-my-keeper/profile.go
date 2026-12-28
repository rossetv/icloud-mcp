package main

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/native/confine"
)

// profile is what the keeper may do: its folder and its request log, the
// setting and the certificates to read, names to look up and port 443 to reach.
// Nothing is started and nothing is listened to. Standard error is open before
// this holds, so the other log needs no rule.
const profile = `(version 1)
(deny default)
(import "system.sb")
(allow file-read-metadata)
(allow file-read* file-write* (subpath (param "DATA")))
(allow file-write-data file-write-mode (literal (param "REQUESTS")))
(allow file-read*
	(literal (param "REQUESTS"))
	(literal (param "CONFIG"))
	(subpath "/Library/Keychains")
	(subpath "/private/var/db/mds"))
(allow network-outbound
	(remote tcp "*:443")
	(literal "/private/var/run/mDNSResponder"))`

// settingsFunc reads the setting that serve goes by.
type settingsFunc = func() (findmy.Settings, error)

// confineSelf gives up, for good, what the keeper does not need, and returns the
// setting to serve by: read, or off where macOS cannot confine the keeper.
func confineSelf(self func(string, map[string]string) error, log *slog.Logger, dir, config, requests string, read settingsFunc) (settingsFunc, error) {
	err := self(profile, map[string]string{"DATA": dir, "CONFIG": config, "REQUESTS": requests})
	if errors.Is(err, confine.ErrMissing) {
		log.Error("Find My is treated as off and Apple is not contacted, because this macOS has no call to confine the keeper")
		return func() (findmy.Settings, error) { return findmy.Settings{}, nil }, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the keeper cannot be confined: %w", err)
	}
	return read, nil
}
