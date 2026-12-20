package desktopclient

import (
	"path/filepath"
)

// Plugin pages are shown in a frame that may run scripts but is no origin of
// this workbench: it carries no cookie, so its files cannot be served behind
// the session. They are served under a path only the workbench is told.
const HostViewPrefix = "/plugin-views/"

// hostViewFileLimit is the largest file served for a page.
const HostViewFileLimit = 20 << 20

var HostViewTypes = map[string]string{
	".html": "text/html; charset=utf-8", ".htm": "text/html; charset=utf-8",
	".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
	".css": "text/css; charset=utf-8", ".json": "application/json", ".txt": "text/plain; charset=utf-8",
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp", ".ico": "image/x-icon",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
	".wasm": "application/wasm",
}

// hostViewProfile is the configuration folder the plugins are in. The
// window of the desktop application is served by a process of its own, with
// its own folder; the pages it shows are those of this computer's
// environment, whose folder holds the plugins.
func (s *Endpoint) HostViewProfile() string {
	if s.DesktopEntry && s.AppUpdateConfigPath != "" {
		return filepath.Dir(s.AppUpdateConfigPath)
	}
	return s.Profile
}

// HostCommandsPlugin is the name of the built-in plugin that runs commands.
const HostCommandsPlugin = "commands"

const (
	HostPluginIconPath = "/api/host-tools/icon"
	HostPluginIconCSP  = "default-src 'none'; style-src 'unsafe-inline'; sandbox"
)
