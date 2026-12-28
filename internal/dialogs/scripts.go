package dialogs

import (
	"strconv"
	"strings"
	"time"
)

const title = "Find My Sign-In"

// serverMark stands for the server's name in a window's words. The script takes
// the name from its arguments: it is never part of the script itself.
const serverMark = "{server}"

// dialog is one window of display dialog. Its words are fixed.
type dialog struct {
	text    string
	buttons []string // left to right
	def     string   // the button Enter presses
	cancel  string   // where named, pressing it ends the script with an error
	icon    string
	seconds int // the window ends by itself
}

var (
	question = dialog{
		text: "Sign in to Find My on {server}?\n\n" +
			"Chrome opens on www.icloud.com. Type your Apple password only there.\n\n" +
			"If you didn't ask for this, press Cancel.",
		buttons: []string{"Cancel", "Remove login", "Sign in"},
		def:     "Cancel", cancel: "Cancel", seconds: 120,
	}
	removal = dialog{
		text: "Remove the Find My login from {server}?\n\n" +
			"The login is deleted, and recording stops until you sign in again.\n\n" +
			"The history stays.",
		buttons: []string{"Cancel", "Remove login"},
		def:     "Cancel", cancel: "Cancel", icon: "caution", seconds: 120,
	}
	waiting = dialog{
		text: "Connecting to {server}.\n\n" +
			"If your security key is blinking, touch it.",
		buttons: []string{"Cancel"},
		def:     "Cancel", cancel: "Cancel", seconds: 60,
	}
)

// note is a window with nothing to choose.
func note(seconds int, icon, text string) dialog {
	return dialog{text: text, buttons: []string{"OK"}, def: "OK", icon: icon, seconds: seconds}
}

var messages = [...]dialog{
	Removed:      note(10, "", "The login is removed. The history is kept."),
	SignedIn:     note(10, "", "Signed in."),
	SignedInPage: note(10, "", "Signed in.\n\nThe page shows it within a minute, or when you reload it."),
	NoServer: note(120, "", "The server can't be reached.\n\n"+
		"See that it is on and that this Mac is on its network. Then try again."),
	SSHAsks: note(120, "", "ssh needs an answer from you first.\n\n"+
		"Connect to the server once with ssh in Terminal and answer what it asks. Then try again."),
	TooSlow: note(120, "", "The sign-in was not finished in time.\n\n"+
		"Nothing was changed. Try again when you are ready."),
	OtherKey: note(600, "stop", "Stopped: this server's key is not the one you set up.\n\n"+
		"Your login was not sent.\n\n"+
		"If you did not set the server up again yourself, someone may have broken into it. "+
		"The project's docs/find-my.md says what to do."),
	NotSetUp: note(120, "", "This Mac is not set up yet.\n\nThe project's docs/find-my.md says how."),
	NoChrome: note(120, "", "Google Chrome is not on this Mac.\n\nInstall it in Applications. Then try again."),
	Failed:   note(120, "", "It did not work.\n\nThe project's docs/find-my.md says what to do."),
	MayBeDone: note(120, "", "Cancelled, but it may have gone through.\n\n"+
		"Look at the page to see. Where the server has no page, look with --status; "+
		"the project's docs/find-my.md says how."),
	FindMyOff: note(120, "", "Find My is off on the server.\n\n"+
		"Turn it on on the server's Mac; the project's docs/find-my.md says how. Then try again."),
	NoKeeper: note(120, "", "The Find My keeper does not answer.\n\n"+
		"It may be stopped or not set up. On the server's Mac, run the installer's --find-my step again."),
}

// limit is when the process is ended, should the window not end by itself.
func (d dialog) limit() time.Duration {
	return time.Duration(d.seconds+5) * time.Second
}

func (d dialog) script() string {
	text := strings.NewReplacer("\n", `" & linefeed & "`, serverMark, `" & item 1 of argv & "`).Replace(d.text)
	options := `buttons {"` + strings.Join(d.buttons, `", "`) + `"} default button "` + d.def + `"`
	if d.cancel != "" {
		options += ` cancel button "` + d.cancel + `"`
	}
	if d.icon != "" {
		options += " with icon " + d.icon
	}
	return "on run argv\n" +
		"\tset t to \"" + text + "\"\n" +
		"\treturn button returned of (display dialog t with title \"" + title + "\" " + options +
		" giving up after " + strconv.Itoa(d.seconds) + ")\n" +
		"end run"
}

// The list has no time limit of its own. An activate here keeps it from showing.
const (
	listLimit  = 120 * time.Second
	listScript = `on run argv
	set r to choose from list argv with title "` + title + `" with prompt "Which server?" OK button name "Choose" cancel button name "Cancel"
	if r is false then return ""
	return item 1 of r
end run`
)
