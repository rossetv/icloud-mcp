package main

import (
	"errors"
	"fmt"
	"log/slog"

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

// confineSelf gives up, for good, what the keeper does not need.
func confineSelf(log *slog.Logger, dir, config, requests string) error {
	err := confine.Self(profile, map[string]string{"DATA": dir, "CONFIG": config, "REQUESTS": requests})
	if errors.Is(err, confine.ErrMissing) {
		// The keeper's own user is the wall; this is the second one.
		log.Warn("the keeper runs unconfined", "error", err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("the keeper cannot be confined: %w", err)
	}
	return nil
}
