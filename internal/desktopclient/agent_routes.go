package desktopclient

import (
	"net/http"
	"sort"
)

// Keep route discovery attached to the actual registrations. Adding a UI API
// automatically makes it visible to an external agent on that same listener.
type RouteRegistrar interface {
	HandleFunc(string, func(http.ResponseWriter, *http.Request))
}
type DiscoverableMux struct {
	*http.ServeMux
	patterns []string
}

func NewDiscoverableMux() *DiscoverableMux { return &DiscoverableMux{ServeMux: http.NewServeMux()} }
func (m *DiscoverableMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.HandleFunc(pattern, handler)
}
func (m *DiscoverableMux) Routes() []string {
	patterns := append([]string(nil), m.patterns...)
	sort.Strings(patterns)
	return patterns
}
