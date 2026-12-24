package mcp

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const errCursor = Problem("invalid cursor: one goes on only with the tool that gave it and with the same other arguments, written the same way; call again without a cursor to start from the beginning")

// cursorKey ties a cursor to what gave it: the tool, and a hash of the call's arguments but for
// cursor and limit. With another search a store would go on in the wrong place, and find nothing.
type cursorKey string

func cursorOf(tool string, in any) cursorKey {
	var args map[string]json.RawMessage
	b, err := json.Marshal(in)
	if err == nil {
		err = json.Unmarshal(b, &args)
	}
	if err != nil {
		panic(err) // the input was read from JSON
	}
	delete(args, "cursor")
	delete(args, "limit")
	for name, v := range args {
		var ids []string // the lists are of ids, whose order says nothing
		if json.Unmarshal(v, &ids) == nil && len(ids) > 1 {
			slices.Sort(ids)
			args[name], _ = json.Marshal(ids)
		}
	}
	b, _ = json.Marshal(args) // in the order of its keys
	return cursorKey(fmt.Sprintf("%s:%.6x:", tool, sha256.Sum256(b)))
}

// give makes the cursor for Claude from the store's; none stays none.
func (k cursorKey) give(next string) string {
	if next == "" {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString([]byte(string(k) + next))
}

// take gives back the store's cursor.
func (k cursorKey) take(cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	b, _ := base64.RawURLEncoding.DecodeString(cursor)
	next, ok := strings.CutPrefix(string(b), string(k))
	if !ok || next == "" {
		return "", errCursor
	}
	return next, nil
}
