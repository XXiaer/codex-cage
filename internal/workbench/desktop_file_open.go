package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

// Resolve a guest path against one host root, never against the host filesystem root.
// Both lexical traversal and a host-side symlink/junction out of the root are denied.
func resolveFileWithinRoot(guest, rootHost, outsideErr, typeErr string) (string, bool, error) {
	if !pathpkg.IsAbs(guest) || pathpkg.Clean(guest) != guest || strings.ContainsAny(guest, "\x00\\") {
		return "", false, errors.New("文件位置无效")
	}
	root := strings.TrimRight(guestPath(rootHost), "/")
	if guest != root && !strings.HasPrefix(guest, root+"/") {
		return "", false, nil
	}
	hostRoot, err := paths.Resolve(rootHost)
	if err != nil {
		return "", false, nil
	}
	target, err := paths.Resolve(filepath.Join(hostRoot, filepath.FromSlash(strings.TrimPrefix(guest, root))))
	if err != nil {
		return "", true, errors.New("文件已移动、删除或无法访问")
	}
	relative, err := filepath.Rel(hostRoot, target)
	_, inside := paths.In(paths.Host(target), paths.Host(hostRoot))
	if err != nil || !inside || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", true, errors.New(outsideErr)
	}
	info, err := os.Stat(target)
	if err != nil || (!info.Mode().IsRegular() && !info.IsDir()) {
		return "", true, errors.New(typeErr)
	}
	return target, true, nil
}

// Resolve a guest path against directory grants, never against the host root.
// Both lexical traversal and a host-side symlink out of the project are denied.
func resolveProjectFilePath(guest string, projects []string) (string, error) {
	if !pathpkg.IsAbs(guest) || pathpkg.Clean(guest) != guest || strings.ContainsAny(guest, "\x00\\") {
		return "", errors.New("文件位置无效")
	}
	for _, project := range projects {
		if isClientMountPath(project) {
			continue
		}
		target, matched, err := resolveFileWithinRoot(
			guest,
			project,
			"文件指向 Cage 项目目录之外，无法打开",
			"请选择 Cage 项目中的普通文件或文件夹",
		)
		if matched {
			return target, err
		}
	}
	return "", errors.New("只能打开 Cage 项目目录中的文件和文件夹")
}

func resolveDownloadDirFilePath(guest, envDir string) (string, bool, error) {
	if envDir == "" || !pathpkg.IsAbs(guest) || pathpkg.Clean(guest) != guest || strings.ContainsAny(guest, "\x00\\") {
		return "", false, nil
	}
	physical, err := paths.Resolve(envDir)
	if err != nil {
		return "", false, nil
	}
	root := filepath.Join(physical, "Downloads")
	for _, spelling := range []string{filepath.Join(envDir, "Downloads"), root} {
		guestRoot := guestPath(spelling)
		if guest != guestRoot && !strings.HasPrefix(guest, guestRoot+"/") {
			continue
		}
		target, err := paths.Resolve(filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(guest, guestRoot))))
		if err != nil {
			return "", true, errors.New("文件已移动、删除或无法访问")
		}
		// Anchor the grant to the environment. Downloads itself is guest-writable
		// and can have been replaced since the file was published.
		relative, err := filepath.Rel(root, target)
		if err != nil || (relative != "." && !filepath.IsLocal(relative)) {
			return "", true, errors.New("文件指向下载目录之外，无法打开")
		}
		return target, true, nil
	}
	return "", false, nil
}

func safeOpenTarget(target string) (string, string, error) {
	info, err := os.Stat(target)
	if err != nil || (!info.Mode().IsRegular() && !info.IsDir()) {
		return "", "", errors.New("文件已移动、删除或无法访问")
	}
	if info.IsDir() {
		return target, "open", nil
	}
	// Never let a guest-initiated open execute a regular file on the host.
	// Reveal it in the host file manager instead; the user can then open it
	// deliberately. This applies to downloads and shared project files alike.
	return target, "reveal", nil
}

func (s *Server) resolveDesktopDownloadOpen(downloadID, guest string, directory bool) (string, string, error) {
	if !desktopclient.BrowserFileID.MatchString(downloadID) {
		return "", "", errors.New("下载标识无效")
	}
	if saved, err := desktopclient.ReadSavedDownload(s.profile, downloadID); err == nil {
		if file, openErr := desktopclient.OpenDownloadedFile(saved.Path); openErr == nil {
			file.Close()
			return saved.Path, "reveal", nil
		}
		if directory {
			parent := filepath.Dir(saved.Path)
			if resolved, err := paths.Resolve(parent); err == nil && paths.Equal(paths.Host(resolved), paths.Host(parent)) {
				if info, err := os.Stat(resolved); err == nil && info.IsDir() {
					return resolved, "open", nil
				}
			}
		}
	}
	// The publishing Desktop already supplied its staged path in the claim.
	// This also works before the first downloads poll creates a local receipt.
	target, matched, err := resolveDownloadDirFilePath(guest, s.environmentDir())
	if err != nil {
		return "", "", err
	}
	if !matched {
		return "", "", errors.New("文件已移动、删除或无法访问")
	}
	return safeOpenTarget(target)
}

// resolveGuestOpenAction decides the host action from the guest's open claim.
// Kept separate from the HTTP handler so the project branch is testable with
// the real download and project resolution logic.
func (s *Server) resolveGuestOpenAction(guest, action, downloadID string, directory bool, projects []string) (string, string, error) {
	if action != "open" && action != "reveal" {
		return "", "", errors.New("文件打开操作无效")
	}
	if downloadID != "" {
		return s.resolveDesktopDownloadOpen(downloadID, guest, directory)
	}
	if resolved, matched, err := resolveDownloadDirFilePath(guest, s.environmentDir()); matched {
		if err != nil {
			return "", "", err
		}
		return safeOpenTarget(resolved)
	}
	target, err := resolveProjectFilePath(guest, projects)
	if err != nil {
		return "", "", err
	}
	// The guest may request action=open, but a project directory is
	// guest-writable: any regular file in it could be a script placed there
	// by the agent. Only directories may be opened; regular files are
	// revealed for the host user to open deliberately.
	return safeOpenTarget(target)
}

func (s *Server) desktopFileOpenAction(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ID    string `json:"id"`
		Stage string `json:"stage"`
		Error string `json:"error"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if !desktopclient.BrowserFileID.MatchString(input.ID) || (input.Stage != "claim" && input.Stage != "complete") {
		http.Error(w, "文件打开请求无效", 400)
		return
	}
	if !s.fileTargetReady("desktop", "") {
		http.Error(w, "环境尚未就绪", 409)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()
	desktopID := s.desktopFileOwner(input.ID)
	body, _ := json.Marshal(input)
	result, err := s.guestFilesForDesktop(ctx, desktopID, "desktop", "POST", "/open-"+input.Stage, bytes.NewReader(body), "")
	if err != nil {
		requestError(w, err)
		return
	}
	if input.Stage == "complete" || result["handled"] == true {
		jsonReply(w, result)
		return
	}
	guest, _ := result["path"].(string)
	action, _ := result["action"].(string)
	downloadID, _ := result["download_id"].(string)
	directory, _ := result["directory"].(bool)
	var target string
	if message, _ := result["error"].(string); message != "" {
		err = errors.New(message)
	} else {
		var projects []string
		if downloadID == "" {
			projects, err = s.projectPaths()
		}
		if err == nil {
			target, action, err = s.resolveGuestOpenAction(guest, action, downloadID, directory, projects)
		}
	}
	if err != nil {
		body, _ = json.Marshal(map[string]string{"id": input.ID, "error": err.Error()})
		cleanup, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancelCleanup()
		_, _ = s.guestFilesForDesktop(cleanup, desktopID, "desktop", "POST", "/open-complete", bytes.NewReader(body), "")
		requestError(w, err)
		return
	}
	jsonReply(w, desktopclient.DesktopFileOpen{ID: input.ID, Path: target, Action: action})
}
