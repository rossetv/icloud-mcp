on sendtexttochat(pGuid, pText)
	with timeout of 30 seconds
		tell application "Messages" to send pText to chat id pGuid
	end timeout
	return true
end sendtexttochat

on sendtexttohandle(pHandle, pText)
	with timeout of 30 seconds
		tell application "Messages"
			set svc to first account whose service type = iMessage
			send pText to participant pHandle of svc
		end tell
	end timeout
	return true
end sendtexttohandle

on sendfiletochat(pGuid, pPath)
	with timeout of 60 seconds
		set f to POSIX file pPath
		tell application "Messages" to send f to chat id pGuid
	end timeout
	return true
end sendfiletochat

on sendfiletohandle(pHandle, pPath)
	with timeout of 60 seconds
		set f to POSIX file pPath
		tell application "Messages"
			set svc to first account whose service type = iMessage
			send f to participant pHandle of svc
		end tell
	end timeout
	return true
end sendfiletohandle
