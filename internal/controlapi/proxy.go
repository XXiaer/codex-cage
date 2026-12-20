package controlapi

// RelayGroup defines an automatic relay pool for a non-exit hop.
// Exactly one of SourceID (dynamic source pool) or NodeIDs (explicit ordered
// node pool) is set.
type RelayGroup struct {
	Strategy string   `json:"strategy"`
	SourceID string   `json:"source_id,omitempty"`
	NodeIDs  []string `json:"node_ids,omitempty"`
}

// RouteHop is one persisted hop in an explicit multi-hop route.
// Exactly one of NodeID or Relay is set. The final hop is always a fixed node
// matching Store.Selected.
type RouteHop struct {
	NodeID string      `json:"node_id,omitempty"`
	Relay  *RelayGroup `json:"relay,omitempty"`
}

type ProxyInput struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	URL          string     `json:"url"`
	Content      string     `json:"content"`
	Interval     int        `json:"interval_hours"`
	HostDownload bool       `json:"host_download"`
	NodeID       string     `json:"node_id"`
	NodeIDs      []string   `json:"node_ids"`
	Hops         []RouteHop `json:"hops"`
	Port         int        `json:"port"`
	Server       string     `json:"server"`
	ServerPort   int        `json:"server_port"`
	RealityMLKEM string     `json:"reality_mlkem"`
	// Action may repeat the operation named by the request path, which
	// scripted callers tend to send (#763); a different value is rejected.
	Action string `json:"action"`
	// ConfirmRefresh identifies the failed job whose subscription was reviewed.
	ConfirmRefresh string `json:"confirm_refresh"`
}
