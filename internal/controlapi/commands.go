package controlapi

// Empty fields request a random value; WebGL defaults to native behavior.
type GuestOptions struct {
	Hostname         string `json:"hostname"`
	Username         string `json:"username"`
	WorkHome         string `json:"work_home,omitempty"`
	BrowserHome      string `json:"browser_home,omitempty"`
	GraphicsBackend  string `json:"graphics_backend,omitempty"`
	GPUBackend       string `json:"gpu_backend,omitempty"`
	AudioModel       string `json:"audio_model,omitempty"`
	BrowserUsername  string `json:"browser_username"`
	AudioName        string `json:"audio_name"`
	AudioDescription string `json:"audio_description"`
	DisplayWidth     int    `json:"display_width"`
	DisplayHeight    int    `json:"display_height"`
	BrowserWidth     int    `json:"browser_width"`
	BrowserHeight    int    `json:"browser_height"`
	ExtensionName    string `json:"extension_name"`
	WebGL            string `json:"webgl"`
	Canvas           string `json:"canvas"`
}

// BrowserCookieInput is one cookie to add or edit. Value is sensitive: it is
// forwarded to the guest only and never logged or echoed in errors.
type BrowserCookieInput struct {
	Name        string  `json:"name"`
	Value       string  `json:"value"`
	Domain      string  `json:"domain"`
	Path        string  `json:"path"`
	Secure      bool    `json:"secure,omitempty"`
	HTTPOnly    bool    `json:"httpOnly,omitempty"`
	SameSite    string  `json:"sameSite,omitempty"`
	Expires     float64 `json:"expires,omitempty"`
	Partitioned bool    `json:"partitioned,omitempty"`
}

type BrowserInput struct {
	Incognito      bool                `json:"incognito,omitempty"`
	Enabled        *bool               `json:"enabled,omitempty"`
	CookieKey      string              `json:"cookieKey,omitempty"`
	CookieKeys     []string            `json:"cookieKeys,omitempty"`
	Cookie         *BrowserCookieInput `json:"cookie,omitempty"`
	Scope          string              `json:"scope,omitempty"`
	Query          string              `json:"query,omitempty"`
	Page           int                 `json:"page,omitempty"`
	Limit          int                 `json:"limit,omitempty"`
	Range          string              `json:"range,omitempty"`
	StartTime      float64             `json:"startTime,omitempty"`
	EndTime        float64             `json:"endTime,omitempty"`
	Left           string              `json:"left,omitempty"`
	Right          string              `json:"right,omitempty"`
	ID             string              `json:"id"`
	URL            string              `json:"url"`
	X              int                 `json:"x,omitempty"`
	Y              int                 `json:"y,omitempty"`
	DeltaX         int                 `json:"deltaX,omitempty"`
	DeltaY         int                 `json:"deltaY,omitempty"`
	Width          int                 `json:"width,omitempty"`
	Height         int                 `json:"height,omitempty"`
	Scale          float64             `json:"scale,omitempty"`
	Workspace      string              `json:"workspace,omitempty"`
	ProjectID      string              `json:"project_id,omitempty"`
	ProjectGrant   string              `json:"grant,omitempty"`
	Text           string              `json:"text,omitempty"`
	Mode           string              `json:"mode,omitempty"`
	Target         string              `json:"target,omitempty"`
	Session        string              `json:"session,omitempty"`
	Context        string              `json:"context,omitempty"`
	Sequence       int                 `json:"sequence"`
	SelectionStart int                 `json:"selectionStart,omitempty"`
	SelectionEnd   int                 `json:"selectionEnd,omitempty"`
}

// Each control submits only the field it changed. In particular, an older
// client omitting manual_usage_only must not re-enable automatic queries.
type ClaudeSchedulingUpdate struct {
	Mode            *string `json:"mode,omitempty"`
	SwitchPolicy    *string `json:"switch_policy,omitempty"`
	ManualUsageOnly *bool   `json:"manual_usage_only,omitempty"`
}

type ClaudeAccountInput struct {
	ImportDesktopHistory    bool                   `json:"import_desktop_history,omitempty"`
	ProxyNodeID             *string                `json:"proxy_node_id,omitempty"`
	DesktopDedicatedNetwork *bool                  `json:"desktop_dedicated_network,omitempty"`
	Action                  string                 `json:"action"`
	Identity                string                 `json:"identity"`
	ID                      string                 `json:"id"`
	Name                    *string                `json:"name,omitempty"`
	Label                   string                 `json:"label"`
	Enabled                 *bool                  `json:"enabled"`
	HandoffGroup            *string                `json:"handoff_group"`
	Scheduling              ClaudeSchedulingUpdate `json:"scheduling"`
	Order                   []string               `json:"order"`
}

type FavoriteChange struct {
	Action   string `json:"action"`
	ID       string `json:"id"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	FolderID string `json:"folder_id"`
}

// Workspace is the stable default directory and preserves transcript identity.
// Paths remain the individual host grants; groups only associate those grants.
type ProjectGroup struct {
	Workspace string   `json:"workspace"`
	Name      string   `json:"name"`
	Folders   []string `json:"folders"`
}

type StorageChangeRequest struct {
	Directory string `json:"directory"`
	Previous  string `json:"previous"`
	Migrate   bool   `json:"migrate"`
	Missing   bool   `json:"missing"`
}

type VaultEntry struct {
	ID       string `json:"id"`
	Origin   string `json:"origin"`
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
	Updated  string `json:"updated"`
}

type VaultBrowserInput struct {
	Action    string   `json:"action"`
	Tab       string   `json:"tab"`
	ID        string   `json:"id"`
	Candidate string   `json:"candidate"`
	Document  string   `json:"document"`
	Origin    string   `json:"origin"`
	Lease     string   `json:"lease,omitempty"`
	Username  string   `json:"username,omitempty"`
	Password  string   `json:"password,omitempty"`
	Blocked   []string `json:"blocked,omitempty"`
}

type TerminalRequest struct {
	BackgroundLogin bool    `json:"background_login,omitempty"`
	LoginProxyNode  *string `json:"login_proxy_node,omitempty"`
	Workspace       string  `json:"workspace"`
	Kind            string  `json:"kind"`
	ClaudeAccountID string  `json:"claude_account_id"`
	AutoHandoff     *bool   `json:"auto_handoff,omitempty"`
	// Worktree opts a new official Claude Code terminal into its own Git
	// worktree. Absent means none; "" asks for a generated local name.
	Worktree *string `json:"worktree,omitempty"`
}

type GuestInstallRequest struct {
	GuestProfile *GuestOptions `json:"guest_profile,omitempty"`
	EditorTerms  bool          `json:"editor_terms"`
	System       string        `json:"guest_system"`
	Media        string        `json:"media"`
	SHA256       string        `json:"sha256"`
}
