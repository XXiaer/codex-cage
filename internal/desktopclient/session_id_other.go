//go:build (!darwin || !cgo) && !windows

package desktopclient

func currentDesktopSessionID() string {
	return ""
}
