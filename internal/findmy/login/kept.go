package login

// keptCookies names the cookies of a login that are kept, on the laptop and in
// the keeper; every other one is dropped, also when Apple sets it later. A name
// ending in * stands for every name that starts so.
var keptCookies = []string{
	"X-APPLE-WEBAUTH-*",
	"X-APPLE-DS-WEB-SESSION-TOKEN",
	"X-APPLE-UNIQUE-CLIENT-ID",
	"X-APPLE-WEB-ID",
	"X_APPLE_WEB_KB-*",
}

// keepRenewal says whether the token that renews a lapsed login is kept.
const keepRenewal = true
