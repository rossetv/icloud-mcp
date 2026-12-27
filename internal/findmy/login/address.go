package login

import (
	"net/url"
	"regexp"
)

// The paths of Apple's that a login is ever used on.
const (
	LoginPath   = "/setup/ws/1/accountLogin"
	InitPath    = "/fmipservice/client/web/initClient"
	RefreshPath = "/fmipservice/client/web/refreshClient"
)

const setupHost = "setup.icloud.com"

var findHost = regexp.MustCompile(`^p[0-9]+-fmipweb\.icloud\.com$`)

// AllowedHost reports whether a login may be taken to the host at all.
func AllowedHost(host string) bool {
	return host == setupHost || findHost.MatchString(host)
}

// Allowed is the whole list of the addresses a login may be sent to.
func Allowed(u *url.URL) bool {
	if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") || u.User != nil || u.Opaque != "" || u.RawPath != "" {
		return false
	}
	if u.Hostname() == setupHost {
		return u.Path == LoginPath
	}
	return findHost.MatchString(u.Hostname()) && (u.Path == InitPath || u.Path == RefreshPath)
}
