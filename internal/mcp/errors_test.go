package mcp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/drive"
	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/mail"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
	"github.com/rossetv/icloud-mcp/internal/messages"
	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/door"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/notes"
	"github.com/rossetv/icloud-mcp/internal/transcribe"
	"github.com/rossetv/icloud-mcp/internal/upload"
)

const (
	fakePath = "/Users/example/secret.txt"
	fakeText = "Dear Alex"
)

// Every condition a tool group reports, with the words Claude must get.
var sentinelWords = map[string]map[error]string{
	"mail": {
		mailapp.ErrSendUnknown:    "the send was cut short: it may have been sent; check Sent before trying again",
		mailapp.ErrNotSent:        "not sent: Mail was busy; try again",
		mailapp.ErrSendFailed:     "Mail could not send it; check Sent before trying again",
		mailapp.ErrNotDraft:       "that message is not a draft, so nothing was sent; use mail_send_forward to send it to someone",
		mailapp.ErrNotDownloaded:  "an attachment of that message is not downloaded, so nothing was saved or sent; open the message in Mail first",
		mailapp.ErrNoTrash:        "this account has no Trash mailbox, so nothing was moved",
		mailapp.ErrInTrash:        "already in Trash, so nothing was changed; it can be erased there, in the Mail app",
		mailapp.ErrIsDrafts:       errMoveToDraftsText,
		mailapp.ErrNotOwnSender:   errNotOwnSenderText,
		mailapp.ErrMailNotCarried: "a mail is attached that Mail does not hand on, so nothing was saved or sent; forward with skip_attachments, which leaves out the attachments, that mail too, or send a new mail with attach_message, which sends a whole mail as a file; a draft can be sent from the Mail app",
		mailapp.ErrIsTrash:        "mail_move does not file into the Trash; to remove a message use mail_move_to_trash",
		mailapp.ErrInMailbox:      "already in that mailbox, so nothing was changed",
		mailapp.ErrNoMailbox:      "no such mailbox in this message's account; list the mailboxes first",
		mailapp.ErrNoArchive:      "this account has no Archive mailbox",
		mailapp.ErrNotFound:       "message not found: it may have been moved or deleted; search again",
		mailapp.ErrBadAddress:     "not a valid email address",
		mailapp.ErrNoRecipient:    "no recipient",
		mail.ErrNotFound:          "message not found: it may have been moved or deleted; search again",
		mail.ErrNotDownloaded:     "message is not downloaded; open it in Mail first",
		mail.ErrNoAttachment:      "no such attachment",
		mail.ErrCursor:            "invalid cursor; search again from the start",
	},
	"notes": {
		notes.ErrLocked:      "That note is locked.",
		notes.ErrRich:        "this note has attachments, checklists, tables or drawings that a change would lose",
		notes.ErrInTrash:     "that note is in Recently Deleted, so nothing was done; it can be restored or erased there, in the Notes app",
		notes.ErrTrashFolder: "that folder is Recently Deleted, which is left out here; pick another with notes_list_folders",
		notes.ErrNoTrash:     "this note's account keeps no Recently Deleted folder, so it could be lost for good: nothing was done; change it in the Notes app",
		notes.ErrShared:      "that note or its folder is shared, so nothing was done; change, delete or create it in the Notes app itself",
		notes.ErrChanged:     "the note was edited meanwhile, so nothing was done; read it again first",
		notes.ErrCopyMade:    "the note was not changed, but a copy of it named \"Previous version of ...\" may be in its folder or in Recently Deleted",
		notes.ErrUnfinished:  "the change did not finish: the note may or may not be changed, and a copy of its old version named \"Previous version of ...\" may be in its folder or in Recently Deleted; read the note before trying again",
	},
	"drive": {
		drive.ErrLinks:         "links aren't followed",
		drive.ErrBadPath:       "path must be relative to iCloud Drive, without '..'",
		drive.ErrNotFound:      "not found in iCloud Drive; list or search again",
		drive.ErrExists:        "already exists; pick another path, or use drive_replace_file to replace a file",
		drive.ErrFolderExists:  "already exists",
		drive.ErrIsFolder:      "that is a folder",
		drive.ErrNotFolder:     "the parent is not a folder",
		drive.ErrTooBig:        "file is larger than 30 MB",
		drive.ErrRoot:          "that is a top-level folder and cannot be changed",
		drive.ErrCross:         "moving between Desktop, Documents and the rest of iCloud Drive isn't supported",
		drive.ErrDownload:      "still downloading from iCloud; try again shortly",
		drive.ErrNotFile:       "not a regular file",
		drive.ErrNotFetched:    "that is only in iCloud and could not be fetched now; try again in a minute, or the owner can open it once on the Mac",
		drive.ErrChanged:       "the path changed while in use; try again",
		drive.ErrBadCursor:     "invalid cursor; list again from the start",
		drive.ErrNoExclusive:   "this disk can't save a file without the risk of overwriting another, so nothing was changed",
		drive.ErrNoName:        "give part of a name to look for",
		drive.ErrNotAFolder:    "that is a file, not a folder",
		drive.ErrIntoItself:    "a folder cannot be moved into itself",
		drive.ErrNoTrashFolder: "iCloud Drive has no Trash folder on this Mac, so nothing was changed; ask the owner to move the file to the Trash in Finder",
		drive.ErrNoTrash:       "the old file could not be moved to the Trash, so nothing was changed; save under another name with drive_create_file, or ask the owner to move the old file to the Trash in Finder",
		drive.ErrTrashRefused:  "macOS refused to move that to the Trash, so nothing was changed; ask the owner to move it to the Trash in Finder",
		drive.ErrTaken:         "the old file is in the Trash, but something else appeared at that path and the new content was not saved",
		drive.ErrNotPlaced:     "the old file is in the Trash, and the new content could not be saved in its place",
	},
	"messages": {
		messages.ErrNoTarget:     "give either a chat or a handle",
		messages.ErrBadChat:      "invalid chat id",
		messages.ErrBadHandle:    "invalid handle: use a phone number like +15555550123 or an email address",
		messages.ErrEmptyText:    "message text is empty",
		messages.ErrBadFilePath:  "could not prepare the file",
		messages.ErrNoFile:       "could not prepare the file",
		messages.ErrOutside:      "attachment is outside the Messages attachments folder",
		messages.ErrNoAttachment: "no such attachment",
		messages.ErrNotOnMac:     "that attachment is not on this Mac; open the conversation in Messages to download it",
		messages.ErrCursor:       "invalid cursor; list again from the start",
		messages.ErrNotFile:      "attachment is not a regular file",
		messages.ErrEmptySearch:  "text is required",

		transcribe.ErrTooLong:     "the voice message is too long to transcribe",
		transcribe.ErrRefused:     "the transcription service could not read this voice message",
		transcribe.ErrUnavailable: "the transcription service did not answer; try again later",
	},
	"upload": {
		upload.ErrNotSent: "nothing was sent: that app could not be reached or was not ready. Wait a minute, then try the same link again; if that fails too, skip this file and report it",
	},
	"calendar": {
		eventkit.ErrNotFound:        "not found; list or search again",
		eventkit.ErrReadOnly:        "that calendar is read-only",
		eventkit.ErrNoCalendar:      "no such calendar; list the calendars first",
		eventkit.ErrNeedsOccurrence: "this event repeats: ask the owner when the occurrence starts, then pass that time as occurrence",
	},
	"contacts": {
		contacts.ErrNotFound: "contact not found; search again",
	},
	"find my": {
		findmy.ErrNoKeeper:   noKeeperWords,
		findmy.ErrTurnedAway: noKeeperWords,
		door.ErrCut:          "the Find My keeper did not answer: it turned this app away or stopped midway. Try again in a minute; if it lasts, the owner has to run the installer's --find-my step (docs/find-my.md)",
		findmy.ErrWire:       "the Find My keeper is another version than this app: the owner has to run the installer again",
		findmy.ErrMessage:    "the Find My keeper gave an answer that cannot be read: the owner has to run the installer again",
	},
}

func TestEveryKnownConditionReachesClaudeInPlainWords(t *testing.T) {
	listed := 0
	for group, words := range sentinelWords {
		for sentinel, want := range words {
			listed++
			t.Run(group+"/"+sentinel.Error(), func(t *testing.T) {
				// The Go-side error may carry a name or a path; Claude never sees it.
				err := fmt.Errorf("%w: %s %s", sentinel, fakePath, fakeText)
				for _, changes := range []bool{false, true} {
					if got := message(err, changes); got != want {
						t.Errorf("changes=%v: got %q, want %q", changes, got, want)
					}
				}
				if _, ok := problemOf(err); !ok {
					t.Error("not refused as a plain problem")
				}
			})
		}
	}
	if listed != len(knownErrors) {
		t.Errorf("%d conditions listed, %d known to the tools: list every one", listed, len(knownErrors))
	}
}

func TestInvalidInputReachesClaudeAsItsFixedWords(t *testing.T) {
	cases := map[string]error{
		"span must be this or all": fmt.Errorf("update: %w", eventkit.Invalid("span must be this or all")),
		"not a phone number":       fmt.Errorf("update: %w", contacts.Invalid("not a phone number")),
	}
	for want, err := range cases {
		if got := message(err, true); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestADeniedICloudDriveNamesFullDiskAccess(t *testing.T) {
	got := message(fmt.Errorf("open: %w", &drive.PermissionError{}), false)
	if !strings.Contains(got, "Full Disk Access") {
		t.Errorf("got %q", got)
	}
}

func TestNoErrorTextReachesClaudeUnlessKnownToBePlain(t *testing.T) {
	leaks := map[string]error{
		"sentence":   errors.New(fakeText),
		"path error": fmt.Errorf("read: %w", &fs.PathError{Op: "open", Path: fakePath, Err: syscall.EIO}),
		"joined":     errors.Join(errors.New(fakePath), errors.New(fakeText)),
		"wrapped":    fmt.Errorf("%s: %w", fakeText, errors.New(fakePath)),
	}
	type tool struct {
		reg   func(t *testing.T, err error) Register
		name  string
		args  any
		write bool
	}
	tools := map[string]tool{
		"notes read": {func(_ *testing.T, err error) Register { return NoteTools(&fakeNotes{err: err}) }, "notes_list_folders", map[string]any{}, false},
		"notes write": {func(_ *testing.T, err error) Register { return NoteTools(&fakeNotes{err: err}) },
			"notes_move_to_trash", map[string]any{"id": "n1"}, true},
		"drive read": {func(_ *testing.T, err error) Register { return DriveTools(&fakeDrive{err: err}, nil) },
			"drive_list", map[string]any{}, false},
		"drive write": {func(_ *testing.T, err error) Register { return DriveTools(&fakeDrive{err: err}, nil) },
			"drive_move_to_trash", map[string]any{"path": "a.txt"}, true},
		"messages read": {func(t *testing.T, err error) Register {
			r := newMessagesRig(t)
			r.store.err = err
			return MessageTools(r.store, r.sender, r.markers, r.stage.stage, nil)
		}, "messages_list_chats", map[string]any{}, false},
		"messages write": {func(t *testing.T, err error) Register {
			r := newMessagesRig(t)
			r.sender.err = err
			return MessageTools(r.store, r.sender, r.markers, r.stage.stage, nil)
		}, "messages_send_text", map[string]any{"to": "+15555550123", "text": "hi"}, true},
		"contacts read": {func(t *testing.T, err error) Register { return ContactTools(&fakeContacts{err: err}, testBook(t)) },
			"contact_read", map[string]any{"id": "c1"}, false},
		"contacts write": {func(t *testing.T, err error) Register { return ContactTools(&fakeContacts{err: err}, testBook(t)) },
			"contact_delete", map[string]any{"id": "c1"}, true},
		"calendar read": {func(_ *testing.T, err error) Register {
			return CalendarTools(&fakeCalendar{err: err}, noPlaces, EventFiles{})
		},
			"calendar_list_calendars", map[string]any{}, false},
		"calendar write": {func(_ *testing.T, err error) Register {
			return CalendarTools(&fakeCalendar{err: err}, noPlaces, EventFiles{})
		},
			"calendar_delete_event", map[string]any{"id": "e1"}, true},
		"reminders read": {func(_ *testing.T, err error) Register { return ReminderTools(&fakeReminders{err: err}, noPlaces) },
			"reminder_list_lists", map[string]any{}, false},
		"reminders write": {func(_ *testing.T, err error) Register { return ReminderTools(&fakeReminders{err: err}, noPlaces) },
			"reminder_delete", map[string]any{"id": "r1"}, true},
		"mail read": {func(t *testing.T, err error) Register {
			r := newMailRig(t)
			r.store.err = err
			return MailTools(r.store, r.app, r.markers, r.stage, testCopies())
		}, "mail_list_mailboxes", map[string]any{}, false},
		"mail write": {func(t *testing.T, err error) Register {
			r := newMailRig(t)
			r.app.err = err
			return MailTools(r.store, r.app, r.markers, r.stage, testCopies())
		}, "mail_mark_read", map[string]any{"id": 1, "read": true}, true},
	}
	for tname, tl := range tools {
		for lname, leak := range leaks {
			t.Run(tname+"/"+lname, func(t *testing.T) {
				res, _ := callWith(t, tl.reg(t, leak), tl.name, tl.args)
				want := "failed; try again"
				if tl.write {
					want = "failed; check whether it was done before trying again"
				}
				if !res.IsError || res.text() != want {
					t.Errorf("got %+v, want error %q", res, want)
				}
			})
		}
	}
}

func TestAMissingScriptItemReachesClaudeAsNotFound(t *testing.T) {
	// -1728 is "no such object"; -1719 is what "first note whose id is …" gives for an unknown id.
	for _, num := range []int{-1728, -1719} {
		err := fmt.Errorf("read: %w", &osa.Error{Kind: osa.KindScript, App: "Notes", Number: num})
		if got := message(err, false); got != "that item no longer exists; list or search again" {
			t.Errorf("%d: got %q", num, got)
		}
	}
}

func TestATimedOutScriptCallMentionsThePermissionPrompt(t *testing.T) {
	err := errors.Join(context.DeadlineExceeded, fmt.Errorf("%w: %w", &osa.Error{Kind: osa.KindTimeout, App: "Notes"}, context.DeadlineExceeded))
	for _, changes := range []bool{false, true} {
		got := message(err, changes)
		if !strings.Contains(got, "waiting for permission on the Mac") || changes != strings.Contains(got, "check whether it was done") {
			t.Errorf("changes=%v: got %q", changes, got)
		}
	}
	if got := message(context.DeadlineExceeded, false); strings.Contains(got, "permission") {
		t.Errorf("a call that drives no app mentions permission: %q", got)
	}
}
