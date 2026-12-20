package controlapi

// PackageManagerBusyRecovery identifies a job blocked on the guest package manager.
const PackageManagerBusyRecovery = "package-manager-busy"

// Detailed node diagnostics stay in proxy.status, out of every status poll.
type ProxyImportResult struct {
	SourceID string `json:"source_id"`
	Imported int    `json:"imported"`
	Skipped  int    `json:"skipped"`
}

type SetupProgress struct {
	Phase          string  `json:"phase"`
	Label          string  `json:"label"`
	Received       *int64  `json:"received,omitempty"`
	Total          int64   `json:"total,omitempty"`
	System         string  `json:"system,omitempty"`
	Operation      string  `json:"operation,omitempty"`
	BytesPerSecond float64 `json:"bytes_per_second,omitempty"`
}

type Job struct {
	ProxyImport        *ProxyImportResult `json:"proxy_import,omitempty"`
	ProxyCheckPending  bool               `json:"proxy_check_pending,omitempty"`
	Canceled           bool               `json:"canceled,omitempty"`
	NetworkCheckFailed bool               `json:"network_check_failed,omitempty"`
	SettingsSaved      bool               `json:"settings_saved,omitempty"`
	SetupProgress      *SetupProgress     `json:"setup_progress,omitempty"`
	ID                 string             `json:"id"`
	Kind               string             `json:"kind"`
	Target             string             `json:"target,omitempty"`
	Initiator          string             `json:"initiator,omitempty"`
	Running            bool               `json:"running"`
	Message            string             `json:"message"`
	Error              string             `json:"error,omitempty"`
	Recovery           string             `json:"recovery,omitempty"`
	Workspace          string             `json:"workspace,omitempty"`
	Log                string             `json:"log,omitempty"`
	// SupersededBy names the job that replaced this one; a running job
	// replaced by a stop is recorded as canceled.
	SupersededBy string `json:"superseded_by,omitempty"`
	// CanceledBy names the initiator ("agent", "desktop", "setup") that
	// canceled or superseded this job.
	CanceledBy string `json:"canceled_by,omitempty"`
	// A failed core start rolls back to this revision. Only its stopped
	// proxy may use this job's error to explain why it is offline.
	StoppedProxyRevision string `json:"-"`
}
