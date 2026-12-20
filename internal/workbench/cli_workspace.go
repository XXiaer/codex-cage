package workbench

import "strings"

// A UNC mount keeps its //server/share spelling on the host. Linux reports
// /server/share from getcwd, but older transcripts can contain either form.
func cliWorkspacePath(p string) string {
	if strings.HasPrefix(p, "//") {
		return "/" + strings.TrimLeft(p, "/")
	}
	return p
}

// cliWorkspaceWithin reports whether a guest path is root or lies beneath it.
func cliWorkspaceWithin(path, root string) bool {
	path, root = cliWorkspacePath(path), cliWorkspacePath(root)
	if root == "" || strings.Contains(path, "/../") || strings.HasSuffix(path, "/..") {
		return false
	}
	return path == root || strings.HasPrefix(path, strings.TrimRight(root, "/")+"/")
}
