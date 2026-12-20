package desktopclient

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// hostGrants remembers what the user allowed for good: a plugin's tools, or
// commands in a project. A grant lasts until the user takes it back, the
// plugin is removed, or the plugin comes to declare a permission it did not
// have when the user agreed.
type HostGrants struct {
	Path string
	mu   sync.Mutex
	// loaded is false until the file has been read.
	loaded bool
	grants map[string]hostGrant
}

type hostGrant struct {
	// Permissions are those the plugin declared when the user agreed.
	Permissions []string  `json:"permissions,omitempty"`
	Granted     time.Time `json:"granted"`
}

const (
	HostGrantPlugin  = "plugin:"
	HostGrantProject = "project:"
	// A plugin shared with a remote host is agreed to separately from its use
	// by the assistant on this computer: neither answer stands for the other.
	hostGrantRemotePlugin = "remote-plugin:"
)

// load reads the file every time. More than one store can point at the same
// file, and a cached copy would write back over what the other one saved.
func (g *HostGrants) load() {
	g.loaded, g.grants = true, map[string]hostGrant{}
	data, err := os.ReadFile(g.Path)
	if err != nil {
		return
	}
	var file struct {
		Grants map[string]hostGrant `json:"grants"`
	}
	// A file that cannot be read grants nothing.
	if json.Unmarshal(data, &file) == nil && file.Grants != nil {
		g.grants = file.Grants
	}
}

func (g *HostGrants) save() error {
	return WritePrivate(g.Path, struct {
		Version int                  `json:"version"`
		Grants  map[string]hostGrant `json:"grants"`
	}{1, g.grants})
}

// allowed reports whether key was granted and still covers permissions.
func (g *HostGrants) Allowed(key string, permissions []string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.load()
	grant, found := g.grants[key]
	if !found {
		return false
	}
	for _, permission := range permissions {
		if !slices.Contains(grant.Permissions, permission) {
			return false
		}
	}
	return true
}

func (g *HostGrants) Grant(key string, permissions []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.load()
	g.grants[key] = hostGrant{Permissions: slices.Clone(permissions), Granted: time.Now().UTC().Truncate(time.Second)}
	return g.save()
}

// revoke takes back the grant for key.
func (g *HostGrants) Revoke(key string) error {
	return g.remove(func(name string) bool { return name == key })
}

// revokePlugin takes back every grant for a plugin, local and remote.
func (g *HostGrants) RevokePlugin(name string) error {
	return g.remove(func(key string) bool { return key == HostGrantPlugin+name || key == hostGrantRemotePlugin+name })
}

// revokeProjects takes back every project's grant for commands.
func (g *HostGrants) RevokeProjects() error {
	return g.remove(func(name string) bool { return strings.HasPrefix(name, HostGrantProject) })
}

func (g *HostGrants) remove(match func(string) bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.load()
	changed := false
	for name := range g.grants {
		if match(name) {
			delete(g.grants, name)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return g.save()
}

// projects are the folders in which commands are always allowed.
func (g *HostGrants) Projects() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.load()
	projects := []string{}
	for name := range g.grants {
		if project, found := strings.CutPrefix(name, HostGrantProject); found {
			projects = append(projects, project)
		}
	}
	sort.Strings(projects)
	return projects
}
