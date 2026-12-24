package mcp

import "strings"

// searchOn belongs in the description of a search that can stop before its end.
const searchOn = "While a page has a next there is more to search, even if the page is empty: pass it back as cursor, with the same other arguments, to go on. "

// searchNote says what a page of a search leaves open, so that it does not read as "no results".
// soFar is where nothing was found yet, and unread what could not be searched.
func searchNote(found int, cursor, next, soFar, unread string) string {
	var says []string
	switch {
	case next != "" && found == 0:
		says = append(says, "the search is not finished: nothing was found yet "+soFar+", and the rest was not searched; pass next as cursor to go on")
	case next != "":
		says = append(says, "the search is not finished; pass next as cursor to go on")
	case cursor != "" && found == 0:
		says = append(says, "nothing more was found after the earlier pages")
	}
	if unread != "" {
		says = append(says, unread)
	}
	return strings.Join(says, ". Also, ")
}
