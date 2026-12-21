on sendtexttochat(guid, msg)
	with timeout of 30 seconds
		tell application "Messages" to send msg to chat id guid
	end timeout
	return true
end sendtexttochat

on sendtexttohandle(handle, msg)
	with timeout of 30 seconds
		tell application "Messages"
			set svc to first account whose service type = iMessage
			send msg to participant handle of svc
		end tell
	end timeout
	return true
end sendtexttohandle

on sendfiletochat(guid, path)
	with timeout of 60 seconds
		set f to POSIX file path
		tell application "Messages" to send f to chat id guid
	end timeout
	return true
end sendfiletochat

on sendfiletohandle(handle, path)
	with timeout of 60 seconds
		set f to POSIX file path
		tell application "Messages"
			set svc to first account whose service type = iMessage
			send f to participant handle of svc
		end tell
	end timeout
	return true
end sendfiletohandle
