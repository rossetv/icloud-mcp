on listAccounts()
	with timeout of 30 seconds
		tell application "Mail"
			set out to {}
			repeat with a in accounts
				set end of out to {name of a, email addresses of a}
			end repeat
			return out
		end tell
	end timeout
end listAccounts

on composeMessage(pFrom, pTo, pCc, pBcc, pSubject, pBody, pAtts, pSend)
	with timeout of 120 seconds
		set m to my buildMessage(pFrom, pTo, pCc, pBcc, pSubject, pBody, pAtts)
		return my finish(m, pSend)
	end timeout
end composeMessage

on replyTo(pId, pAcct, pBox, pAll, pBody, pFrom, pAtts, pSend)
	with timeout of 120 seconds
		set orig to my findMsg(pId, pAcct, pBox)
		tell application "Mail"
			set r to reply orig opening window false reply to all pAll
			set content of r to pBody
			if pFrom is not "" then set sender of r to pFrom
		end tell
		my attachFiles(r, pAtts)
		return my finish(r, pSend)
	end timeout
end replyTo

on forwardMessage(pId, pAcct, pBox, pTo, pBody, pFrom, pDir, pWithAtts, pSend)
	with timeout of 300 seconds
		set orig to my findMsg(pId, pAcct, pBox)
		set paths to {}
		if pWithAtts then set paths to my saveAttachments(orig, pDir)
		tell application "Mail"
			set r to forward orig opening window false
			set content of r to pBody
			if pFrom is not "" then set sender of r to pFrom
		end tell
		my addRecipients(r, pTo, {}, {})
		my attachFiles(r, paths)
		return my finish(r, pSend)
	end timeout
end forwardMessage

on sendDraft(pId, pAcct, pBox, pDir)
	with timeout of 300 seconds
		set dm to my findMsg(pId, pAcct, pBox)
		tell application "Mail"
			set theSubject to subject of dm
			set theBody to (content of dm) as text
			set theSender to sender of dm
			set toL to {}
			repeat with r in to recipients of dm
				set end of toL to address of r
			end repeat
			set ccL to {}
			repeat with r in cc recipients of dm
				set end of ccL to address of r
			end repeat
			set bccL to {}
			repeat with r in bcc recipients of dm
				set end of bccL to address of r
			end repeat
		end tell
		set paths to my saveAttachments(dm, pDir)
		set m to my buildMessage(theSender, toL, ccL, bccL, theSubject, theBody, paths)
		set d to my finish(m, true)
		set erased to false
		try
			set erased to my eraseMsg(dm)
		end try
		return {0, theSubject, "", "", erased}
	end timeout
end sendDraft

on setRead(pId, pAcct, pBox, pValue)
	with timeout of 60 seconds
		set m to my findMsg(pId, pAcct, pBox)
		tell application "Mail" to set read status of m to pValue
		return my describe(m)
	end timeout
end setRead

on setFlagged(pId, pAcct, pBox, pValue)
	with timeout of 60 seconds
		set m to my findMsg(pId, pAcct, pBox)
		tell application "Mail" to set flagged status of m to pValue
		return my describe(m)
	end timeout
end setFlagged

on moveMessage(pId, pAcct, pBox, pTarget)
	with timeout of 120 seconds
		set m to my findMsg(pId, pAcct, pBox)
		set d to my describe(m)
		tell application "Mail"
			set acct to account of (mailbox of m)
			set tgt to my findMailbox(acct, pTarget)
			if tgt is missing value then error "mailbox not found" number 9002
			move m to tgt
			set item 3 of d to my pathOf(tgt)
		end tell
		set item 1 of d to 0
		return d
	end timeout
end moveMessage

on archiveMessage(pId, pAcct, pBox)
	with timeout of 120 seconds
		set m to my findMsg(pId, pAcct, pBox)
		set d to my describe(m)
		tell application "Mail"
			set acct to account of (mailbox of m)
			set tgt to my findMailbox(acct, "Archive")
			if tgt is missing value then error "no archive mailbox" number 9003
			move m to tgt
			set item 3 of d to my pathOf(tgt)
		end tell
		set item 1 of d to 0
		return d
	end timeout
end archiveMessage

on deleteMessage(pId, pAcct, pBox)
	with timeout of 120 seconds
		set m to my findMsg(pId, pAcct, pBox)
		set d to my describe(m)
		set tgt to my trashOf(m)
		tell application "Mail"
			move m to tgt
			set item 3 of d to my pathOf(tgt)
		end tell
		set item 1 of d to 0
		return d
	end timeout
end deleteMessage

on eraseMessage(pId, pAcct, pBox)
	with timeout of 180 seconds
		set m to my findMsg(pId, pAcct, pBox)
		set d to my describe(m)
		set item 3 of d to my pathOf(my trashOf(m))
		set erased to my eraseMsg(m)
		set item 1 of d to 0
		return d & {erased}
	end timeout
end eraseMessage

-- Calls run one at a time, so this returns only once the call before it has ended.
on settle()
	return 0
end settle

-- helpers

on findMsg(pId, pAcct, pBox)
	tell application "Mail"
		try
			set ms to (messages of mailbox pBox of account pAcct whose id is pId)
			if (count of ms) > 0 then return item 1 of ms
		end try
		repeat with a in accounts
			repeat with b in mailboxes of a
				try
					set ms to (messages of b whose id is pId)
					if (count of ms) > 0 then return item 1 of ms
				end try
			end repeat
		end repeat
	end tell
	error "message not found" number 9001
end findMsg

on describe(m)
	tell application "Mail"
		set b to mailbox of m
		return {id of m, subject of m, my pathOf(b), name of account of b}
	end tell
end describe

-- A mailbox's path as the mail store names it, e.g. "[Gmail]/Spam".
on pathOf(b)
	tell application "Mail"
		set p to name of b
		try
			set c to container of b
			repeat while class of c is container
				set p to (name of c) & "/" & p
				set c to container of c
			end repeat
		end try
	end tell
	return p
end pathOf

-- Mail finds a path ("[Gmail]/Spam") and its own names for an account's special
-- mailboxes ("Junk" is Gmail's "[Gmail]/Spam"), in exact case only; failing that,
-- the one mailbox whose name or path matches in any case.
on findMailbox(acct, pName)
	set b to my namedMailbox(acct, {my specialName(pName), pName})
	if b is not missing value then return b
	tell application "Mail"
		set boxes to mailboxes of acct
		set names to name of mailboxes of acct
	end tell
	set paths to names
	if pName contains "/" then
		set paths to {}
		repeat with x in boxes
			set end of paths to my pathOf(contents of x)
		end repeat
	end if
	set i to my pickMailbox(pName, names, paths)
	if i is 0 then return missing value
	return item i of boxes
end findMailbox

-- Mail's own name for a special mailbox, in the case Mail needs.
on specialName(pName)
	repeat with n in {"INBOX", "Drafts", "Sent", "Junk", "Trash", "Archive"}
		if pName is (contents of n) then return contents of n
	end repeat
	return pName
end specialName

-- The index of the one mailbox whose name or path is pName, in any case; 0 for none or several.
on pickMailbox(pName, names, paths)
	set found to 0
	repeat with i from 1 to count of names
		if (item i of names) is pName or (item i of paths) is pName then
			if found is not 0 then return 0
			set found to i
		end if
	end repeat
	return found
end pickMailbox

on namedMailbox(acct, names)
	tell application "Mail"
		repeat with n in names
			try
				set b to mailbox (contents of n) of acct
				set dummy to name of b
				return b
			end try
		end repeat
	end tell
	return missing value
end namedMailbox

-- The application's trash mailbox spans every account, so only the account's own will do.
-- Its mailboxes are each account's trash, wherever the account keeps it (Gmail's is "[Gmail]/Bin").
on trashOf(m)
	tell application "Mail"
		set acct to account of (mailbox of m)
		set acctName to name of acct
		set perAccount to mailboxes of trash mailbox
		repeat with b in perAccount
			if (name of (account of b)) is acctName then return contents of b
		end repeat
	end tell
	set b to my namedMailbox(acct, {"Deleted Messages", "Trash", "Bin"})
	if b is missing value then error "no trash mailbox" number 9005
	return b
end trashOf

-- Mail gives a moved message a new id, so the copy in Trash is found as the one
-- new id with the same Message-ID; any other copy there is left alone.
on eraseMsg(m)
	tell application "Mail"
		set mid to message id of m
		if mid is missing value or mid is "" then error "no message id" number 9006
		set tb to my trashOf(m)
		set cur to mailbox of m
		-- Mail object references can differ in form, so mailboxes are compared by name and account.
		if (name of cur) is (name of tb) and (name of (account of cur)) is (name of (account of tb)) then
			set target to id of m
		else
			set known to id of (messages of tb whose message id is mid)
			move m to tb
			set target to 0
			repeat 20 times
				delay 0.5
				set fresh to {}
				set inTrash to id of (messages of tb whose message id is mid)
				repeat with x in inTrash
					if known does not contain (contents of x) then set end of fresh to (contents of x)
				end repeat
				if (count of fresh) > 1 then return false
				if (count of fresh) is 1 then
					set target to item 1 of fresh
					exit repeat
				end if
			end repeat
			if target is 0 then return false
		end if
		repeat with attempt from 1 to 3
			set ms to (messages of tb whose id is target)
			if (count of ms) is 0 then return true
			try
				if attempt is 2 then
					set deleted status of (item 1 of ms) to true
				else
					delete (item 1 of ms)
				end if
			end try
			delay 1
		end repeat
		return ((count of (messages of tb whose id is target)) is 0)
	end tell
end eraseMsg

on buildMessage(pFrom, pTo, pCc, pBcc, pSubject, pBody, pAtts)
	tell application "Mail"
		set m to make new outgoing message with properties {subject:pSubject, content:pBody, visible:false}
		if pFrom is not "" then set sender of m to pFrom
	end tell
	my addRecipients(m, pTo, pCc, pBcc)
	my attachFiles(m, pAtts)
	return m
end buildMessage

on addRecipients(m, pTo, pCc, pBcc)
	tell application "Mail"
		tell m
			repeat with a in pTo
				make new to recipient at end of to recipients with properties {address:(contents of a)}
			end repeat
			repeat with a in pCc
				make new cc recipient at end of cc recipients with properties {address:(contents of a)}
			end repeat
			repeat with a in pBcc
				make new bcc recipient at end of bcc recipients with properties {address:(contents of a)}
			end repeat
		end tell
	end tell
end addRecipients

on attachFiles(m, pPaths)
	tell application "Mail"
		repeat with p in pPaths
			tell content of m to make new attachment with properties {file name:(POSIX file (contents of p))} at after the last paragraph
		end repeat
	end tell
end attachFiles

on finish(m, pSend)
	tell application "Mail"
		set subj to subject of m
		if pSend then
			if not (send m) then error "send failed" number 9004
			return {0, subj, "", ""}
		end if
		set known to id of (messages of drafts mailbox whose subject is subj)
		save m
	end tell
	return my savedDraft(subj, known)
end finish

-- The saved draft is the one new id with its subject; with none or several, its id is unknown.
on savedDraft(pSubject, pKnown)
	repeat 20 times
		delay 0.5
		set fresh to {}
		tell application "Mail"
			repeat with x in (messages of drafts mailbox whose subject is pSubject)
				if pKnown does not contain (id of x) then set end of fresh to (contents of x)
			end repeat
		end tell
		if (count of fresh) is 1 then return my describe(item 1 of fresh)
		if (count of fresh) > 1 then exit repeat
	end repeat
	return {0, pSubject, "", ""}
end savedDraft

on saveAttachments(m, pDir)
	set out to {}
	set used to {}
	tell application "Mail"
		set i to 0
		repeat with a in mail attachments of m
			if downloaded of a then
				set i to i + 1
				set n to my safeName(name of a)
				if used contains n then set n to (i as text) & "-" & n
				set end of used to n
				set p to pDir & "/" & n
				save a in (POSIX file p)
				set end of out to p
			end if
		end repeat
	end tell
	return out
end saveAttachments

on safeName(n)
	set n to my replaceText(my replaceText(n, "/", "_"), ":", "_")
	if n is "" then return "attachment"
	if (text 1 thru 1 of n) is "." then set n to "_" & n
	return n
end safeName

on replaceText(t, a, b)
	set od to AppleScript's text item delimiters
	set AppleScript's text item delimiters to a
	set parts to text items of t
	set AppleScript's text item delimiters to b
	set r to parts as text
	set AppleScript's text item delimiters to od
	return r
end replaceText
