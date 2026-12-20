package desktopclient

import (
	"regexp"
)

var terminalFileID = regexp.MustCompile(`^[a-f0-9]{16}$`)

func ValidFileTargetID(target, id string) bool {
	if target == "terminal" {
		return terminalFileID.MatchString(id)
	}
	return BrowserFileID.MatchString(id)
}
