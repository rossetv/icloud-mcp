package login

// keptCookies names the cookies of a login that are kept, on the laptop and in
// the keeper; every other one is dropped, also when Apple sets it later. Find My
// lists with LOGIN and USER alone; Apple sets the other three again as a session
// goes on, and the two were not shown to outlive the idle limit without them.
var keptCookies = []string{
	"X-APPLE-WEBAUTH-LOGIN",
	"X-APPLE-WEBAUTH-USER",
	"X-APPLE-WEBAUTH-TOKEN",
	"X-APPLE-WEBAUTH-FMIP",
	"X-APPLE-WEBAUTH-VALIDATE",
}

// keepRenewal says whether the token that renews a lapsed login is kept.
const keepRenewal = true
