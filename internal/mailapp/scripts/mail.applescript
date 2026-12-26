use framework "Foundation"
use scripting additions

on listAccounts()
	with timeout of 30 seconds
		tell application "Mail"
			set out to {}
			repeat with a in accounts
				set end of out to {name of a, email addresses of a, id of a}
			end repeat
			return out
		end tell
	end timeout
end listAccounts

-- Both requests only queue the work and return at once. The first stands outside any try,
-- so that a missing permission is reported.
on syncAccounts()
	with timeout of 30 seconds
		tell application "Mail"
			check for new mail
			set n to 0
			repeat with a in accounts
				try
					if enabled of a then
						synchronize with (contents of a)
						set n to n + 1
					end if
				end try
			end repeat
			return n
		end tell
	end timeout
end syncAccounts

on composeMessage(pFrom, pTo, pCc, pBcc, pSubject, pBody, pAtts, pSend)
	with timeout of 120 seconds
		set earlier to missing value
		if pSend then set earlier to my draftsNow()
		set m to my buildMessage(pFrom, pSubject)
		return my deliver(m, pBody, pTo, pCc, pBcc, pAtts, pSend, earlier, false)
	end timeout
end composeMessage

on replyTo(pId, pAcct, pBox, pAll, pBody, pFrom, pAtts, pSend)
	with timeout of 120 seconds
		set orig to my findMsg(pId, pAcct, pBox)
		set earlier to missing value
		if pSend then set earlier to my draftsNow()
		tell application "Mail"
			set r to reply orig opening window false reply to all pAll
			set content of r to ""
			if pFrom is not "" then set sender of r to pFrom
		end tell
		return my deliver(r, pBody, {}, {}, {}, pAtts, pSend, earlier, false)
	end timeout
end replyTo

on forwardMessage(pId, pAcct, pBox, pTo, pBody, pFrom, pDir, pWithAtts, pSend, pAtts, pMails)
	with timeout of 300 seconds
		set orig to my findMsg(pId, pAcct, pBox)
		set paths to {}
		if pWithAtts then
			set paths to my saveAttachments(orig, pDir)
			my requireMails(paths, pMails)
		end if
		set paths to paths & pAtts
		set earlier to missing value
		if pSend then set earlier to my draftsNow()
		tell application "Mail"
			set r to forward orig opening window false
			set content of r to ""
			if pFrom is not "" then set sender of r to pFrom
		end tell
		return my deliver(r, pBody, pTo, {}, {}, paths, pSend, earlier, false)
	end timeout
end forwardMessage

on sendDraft(pId, pAcct, pBox, pDir, pMails, pOwn)
	with timeout of 300 seconds
		set dm to my findDraft(pId, pAcct, pBox)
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
		set ownSender to my requireOwnSender(theSender, pOwn)
		set paths to my saveAttachments(dm, pDir)
		my requireMails(paths, pMails)
		set earlier to my draftsNow()
		set theBody to my trimBlankLines(theBody)
		set m to my buildMessage(ownSender, theSubject)
		-- A draft's text already ends with the person's signature.
		set d to my deliver(m, theBody, toL, ccL, bccL, paths, true, earlier, true)
		set trashed to false
		try
			my toTrash(dm)
			set trashed to true
		on error number n
			set trashed to (n is 9006)
		end try
		set item 5 of d to trashed
		return d
	end timeout
end sendDraft

-- A new message carries the attachments Mail lists, so an attached mail it does not list
-- would be lost. pPaths are the files saved, pMails the mails attached by the message's own file.
on requireMails(pPaths, pMails)
	set n to 0
	repeat with p in pPaths
		ignoring case
			if (contents of p) ends with ".eml" then set n to n + 1
		end ignoring
	end repeat
	if n < pMails then error "Mail does not list an attached mail" number 9013
end requireMails

-- A draft is sent with its own sender, so that sender must be one of Mail's addresses.
-- pOwn holds those addresses as Mail lists them, and the draft's address is matched to one
-- ignoring case. Returns the draft's display name with the matching listed address, or that
-- address alone when the name is empty, the same as the address or not a plain name.
on requireOwnSender(pSender, pOwn)
	tell application "Mail"
		set a to extract address from pSender
		set n to extract name from pSender
	end tell
	ignoring case
		repeat with o in pOwn
			if a is not "" and a is (contents of o) then
				set listed to contents of o
				return my senderFor(n, listed)
			end if
		end repeat
	end ignoring
	error "sender is not one of Mail's addresses" number 9012
end requireOwnSender

-- A name is sent only when it is plain: letters of any script, digits, spaces and . - ' alone.
-- Anything else (a comma, quote, @, <, >, brackets, a control character) could read as a
-- second address, so the listed address is sent on its own.
on senderFor(pName, pListed)
	if pName is "" or pName is pListed then return pListed
	set allowed to current application's NSCharacterSet's letterCharacterSet()'s mutableCopy()
	allowed's formUnionWithCharacterSet:(current application's NSCharacterSet's decimalDigitCharacterSet())
	allowed's addCharactersInString:" .-'"
	set s to current application's NSString's stringWithString:pName
	set r to s's rangeOfCharacterFromSet:(allowed's invertedSet())
	if (r's |length|) is not 0 then return pListed
	return pName & " <" & pListed & ">"
end senderFor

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
			my refuseSame(item 3 of d, my pathOf(tgt), 9007)
			my refuseTrash(m, my pathOf(tgt))
			my refuseDrafts(m, my pathOf(tgt))
			move m to tgt
			set item 3 of d to my pathOf(tgt)
		end tell
		set item 1 of d to 0
		return d
	end timeout
end moveMessage

-- Filing into the Trash is for deleteMessage, whatever language the account names it in.
-- Only an account with no Trash (9005) has nothing to compare with; any other failure stops the move.
on refuseTrash(m, pTargetPath)
	try
		set p to my pathOf(my trashOf(m))
	on error number n
		if n is not 9005 then error number n
		return
	end try
	my refuseSame(pTargetPath, p, 9010)
end refuseTrash

-- A message is not filed into Drafts, where mail_send_draft would send it as its own.
on refuseDrafts(m, pTargetPath)
	tell application "Mail"
		set acct to account of (mailbox of m)
		set acctId to id of acct
		set boxes to mailboxes of drafts mailbox
	end tell
	set owners to {}
	repeat with b in boxes
		set end of owners to my accountIdOf(contents of b)
	end repeat
	set i to my pickOwned(acctId, owners)
	if i is not 0 then my refuseSame(pTargetPath, my pathOf(item i of boxes), 9011)
	set b to my namedMailbox(acct, {"Drafts"})
	if b is not missing value then my refuseSame(pTargetPath, my pathOf(b), 9011)
end refuseDrafts

on archiveMessage(pId, pAcct, pBox)
	with timeout of 120 seconds
		set m to my findMsg(pId, pAcct, pBox)
		set d to my describe(m)
		tell application "Mail"
			set acct to account of (mailbox of m)
			-- Only Mail's own name for it: a search by name could find a folder of the user's inside another.
			set tgt to my namedMailbox(acct, {"Archive"})
			if tgt is missing value then error "no archive mailbox" number 9003
			my refuseSame(item 3 of d, my pathOf(tgt), 9007)
			move m to tgt
			set item 3 of d to my pathOf(tgt)
		end tell
		set item 1 of d to 0
		return d
	end timeout
end archiveMessage

-- A message already in its target is left alone.
on refuseSame(pPath, pTargetPath, pNumber)
	considering case
		if pPath is pTargetPath then error "already in the mailbox" number pNumber
	end considering
end refuseSame

on deleteMessage(pId, pAcct, pBox)
	with timeout of 120 seconds
		return my toTrash(my findMsg(pId, pAcct, pBox))
	end timeout
end deleteMessage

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

-- Mail's drafts mailbox holds every account's drafts, wherever the account keeps them.
on findDraft(pId, pAcct, pBox)
	tell application "Mail"
		set ms to (messages of drafts mailbox whose id is pId)
		if (count of ms) > 0 then return item 1 of ms
	end tell
	my findMsg(pId, pAcct, pBox)
	error "not a draft" number 9008
end findDraft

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
		set acctId to id of acct
		set boxes to mailboxes of trash mailbox
	end tell
	set owners to {}
	repeat with b in boxes
		set end of owners to my accountIdOf(contents of b)
	end repeat
	set i to my pickOwned(acctId, owners)
	if i is not 0 then return item i of boxes
	set b to my namedMailbox(acct, {"Deleted Messages", "Trash", "Bin"})
	if b is missing value then error "no trash mailbox" number 9005
	return b
end trashOf

-- The id of a mailbox's account; empty for a local mailbox, which has none.
on accountIdOf(b)
	tell application "Mail"
		try
			set a to account of b
			return id of a
		end try
	end tell
	return ""
end accountIdOf

-- The index of the first mailbox owned by the account, matched by id since two accounts may share a name; 0 for none.
on pickOwned(pAcctId, owners)
	if pAcctId is "" then return 0
	repeat with i from 1 to count of owners
		if (item i of owners) is pAcctId then return i
	end repeat
	return 0
end pickOwned

-- Moving is the only safe way to remove mail: Mail crashes when a script marks a message
-- as deleted. What is already in Trash is left alone.
on toTrash(m)
	set d to my describe(m)
	set tgt to my trashOf(m)
	set p to my pathOf(tgt)
	my refuseSame(item 3 of d, p, 9006)
	tell application "Mail" to move m to tgt
	set item 1 of d to 0
	set item 3 of d to p
	return d
end toTrash

on buildMessage(pFrom, pSubject)
	tell application "Mail"
		set m to make new outgoing message with properties {subject:pSubject, visible:false}
		if pFrom is not "" then set sender of m to pFrom
	end tell
	return m
end buildMessage

property sigPrefix : "icloud-mcp body "

-- Puts the body, recipients and files into a new message, then saves or sends it. The body's
-- signature has to last until then: attaching a file rebuilds the message, and Mail loses a
-- body whose signature is gone. It must not stay among the person's own, on failure either.
on deliver(m, pBody, pTo, pCc, pBcc, pAtts, pSend, pEarlier, pSigned)
	set {sigName, asQuote} to my prepareBody(m, pBody, pSigned)
	try
		my addRecipients(m, pTo, pCc, pBcc)
		my attachFiles(m, pAtts)
		set d to my finish(m, sigName, pSend, pEarlier)
	on error msg number n
		my removeSignature(sigName)
		error msg number n
	end try
	if asQuote then set end of d to "quoted"
	return d
end deliver

-- Mail marks text set as content as a quotation, so the body goes in as a signature made for
-- it. Returns that signature's name, or missing value, and whether the body had to go in as
-- content after all: before anything is attached, since content set later could drop the files.
on prepareBody(m, pBody, pSigned)
	my removeLeftSignatures()
	if pBody is "" then
		if pSigned then my dropSignature(m)
		return {missing value, false}
	end if
	set sigName to sigPrefix & ((current application's NSUUID's |UUID|()'s UUIDString()) as text)
	try
		set theText to pBody
		tell application "Mail"
			if not pSigned then
				set own to message signature of m
				if own is not missing value then set theText to pBody & linefeed & linefeed & (content of own)
			end if
			make new signature with properties {name:sigName, content:theText}
			set got to content of signature sigName
		end tell
		if my sameText(got, theText) then return {sigName, false}
	end try
	my removeSignature(sigName)
	if pSigned then my dropSignature(m)
	tell application "Mail" to set content of m to pBody
	return {missing value, true}
end prepareBody

-- Takes off the signature Mail gave a message, where the text already ends with one.
on dropSignature(m)
	try
		tell application "Mail" to set message signature of m to missing value
	end try
end dropSignature

-- Mail can refuse a signature without an error, which would send an empty mail. Content is no
-- way out here: the text could go twice, and the files could be dropped.
on applySignature(m, pName)
	if pName is missing value then return
	tell application "Mail"
		set message signature of m to signature pName
		set got to name of message signature of m
	end tell
	if got is not pName then error "Mail did not take the text"
end applySignature

on removeSignature(pName)
	if pName is missing value then return
	try
		tell application "Mail" to delete signature pName
	end try
end removeSignature

-- Calls run one at a time, so one of ours found here was left by a call that was killed.
on removeLeftSignatures()
	try
		tell application "Mail" to set sigNames to name of signatures
		repeat with n in sigNames
			if my isOurs(contents of n) then my removeSignature(contents of n)
		end repeat
	end try
end removeLeftSignatures

on isOurs(pName)
	considering case
		return pName starts with sigPrefix
	end considering
end isOurs

-- Mail reads a signature back with other line breaks and spaces, so only the rest is compared.
on sameText(pGot, pWanted)
	set a to my withoutSpace(pGot)
	return (a's isEqualToString:(my withoutSpace(pWanted))) as boolean
end sameText

on withoutSpace(pText)
	set s to current application's NSString's stringWithString:pText
	return (s's componentsSeparatedByCharactersInSet:(my blankSet()))'s componentsJoinedByString:""
end withoutSpace

-- White space, and what stands for an attachment.
on blankSet()
	set blanks to current application's NSCharacterSet's whitespaceAndNewlineCharacterSet()'s mutableCopy()
	blanks's addCharactersInString:((character id 160) & (character id 65532))
	return blanks
end blankSet

-- A draft's text comes back between blank lines, which would pile up each time it is made anew.
-- They are found by searching from each end, since a pattern anchored at the end takes minutes
-- over many blank lines, and no time-out stops it.
on trimBlankLines(pText)
	set s to current application's NSString's stringWithString:pText
	set total to s's |length|()
	set inked to my blankSet()'s invertedSet()
	set lineEnds to current application's NSCharacterSet's newlineCharacterSet()
	set backwards to current application's NSBackwardsSearch
	set firstInk to s's rangeOfCharacterFromSet:inked
	if (firstInk's |length|) is 0 then return ""
	set lastInk to s's rangeOfCharacterFromSet:inked options:backwards
	set afterInk to (lastInk's location) + (lastInk's |length|)
	set headCut to 0
	set r to s's rangeOfCharacterFromSet:lineEnds options:backwards range:{0, firstInk's location}
	if (r's |length|) is not 0 then set headCut to (r's location) + (r's |length|)
	set tailCut to total
	set r to s's rangeOfCharacterFromSet:lineEnds options:0 range:{afterInk, total - afterInk}
	if (r's |length|) is not 0 then set tailCut to r's location
	return (s's substringWithRange:{headCut, tailCut - headCut}) as text
end trimBlankLines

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

-- After a send the result also carries what tells Mail's own copy from other drafts: the
-- sender and recipients sent, and the drafts there before, pEarlier. The fifth item says
-- whether the draft being sent was trashed, which only sendDraft sets. The body's signature,
-- pSig, is set last before the send or save and removed right after it.
on finish(m, pSig, pSend, pEarlier)
	tell application "Mail" to set subj to subject of m
	if pSend then
		set details to missing value
		try
			with timeout of 30 seconds
				set details to my addressesOf(m)
			end timeout
		end try
		my applySignature(m, pSig)
		tell application "Mail"
			if not (send m) then error "send failed" number 9004
		end tell
		my removeSignature(pSig)
		return {0, subj, "", "", true, details, pEarlier}
	end if
	tell application "Mail" to set known to id of (messages of drafts mailbox whose subject is subj)
	my applySignature(m, pSig)
	tell application "Mail" to save m
	my removeSignature(pSig)
	return my savedDraft(subj, known)
end finish

-- A message's sender and its To, Cc and Bcc addresses.
on addressesOf(m)
	tell application "Mail"
		set theSender to extract address from (sender of m)
		set toL to {}
		repeat with r in to recipients of m
			set end of toL to address of r
		end repeat
		set ccL to {}
		repeat with r in cc recipients of m
			set end of ccL to address of r
		end repeat
		set bccL to {}
		repeat with r in bcc recipients of m
			set end of bccL to address of r
		end repeat
	end tell
	return {theSender, toL, ccL, bccL}
end addressesOf

-- The ids and subjects of every draft, or missing value when they cannot be read. The ids are
-- read again after the subjects, so that the two lists are of the same drafts.
on draftsNow()
	try
		with timeout of 15 seconds
			tell application "Mail"
				set ids to id of messages of drafts mailbox
				set subjects to subject of messages of drafts mailbox
				set again to id of messages of drafts mailbox
			end tell
		end timeout
		if ids is not again then return missing value
		return {ids, subjects}
	on error
		return missing value
	end try
end draftsNow

on draftsLike(pSubject)
	with timeout of 15 seconds
		set out to {}
		tell application "Mail"
			repeat with x in (messages of drafts mailbox whose subject is pSubject)
				set d to contents of x
				set end of out to {id of d, subject of d, my addressesOf(d)}
			end repeat
		end tell
		return out
	end timeout
end draftsLike

-- Only a draft can be trashed as Mail's copy, so the id is looked for in drafts alone.
on trashCopy(pId)
	with timeout of 30 seconds
		tell application "Mail"
			set ms to (messages of drafts mailbox whose id is pId)
			if (count of ms) is 0 then error "message not found" number 9001
			set dm to item 1 of ms
		end tell
		return my toTrash(dm)
	end timeout
end trashCopy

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

-- Every attachment goes along or none does: one that is not downloaded stops the call before anything is made.
on saveAttachments(m, pDir)
	set out to {}
	set used to {}
	tell application "Mail"
		set i to 0
		repeat with a in mail attachments of m
			if not (downloaded of a) then error "attachment not downloaded" number 9009
			set i to i + 1
			set n to my safeName(name of a)
			set n to my freeName(n, used, i)
			set end of used to n
			set p to pDir & "/" & n
			save a in (POSIX file p)
			set end of out to p
		end repeat
	end tell
	return out
end saveAttachments

-- A name no earlier file has; the comparison ignores case, as the disk does, and a renamed file is checked again.
on freeName(n, used, i)
	set base to n
	set k to i
	repeat while used contains n
		set n to (k as text) & "-" & base
		set k to k + 1
	end repeat
	return n
end freeName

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
