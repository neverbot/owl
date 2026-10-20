// Package dashboards reads Grafana-format dashboard JSON files from a
// directory and exposes them in memory. Unknown fields are silently ignored;
// only the subset documented in the Owl architecture spec is extracted.
package dashboards

import "time"

// Capabilities describes which PromQL expressions the query engine supports.
// The loader uses it to annotate panels with a PanelSupport status.
// internal/query's *Engine will satisfy this interface at wire-up time;
// tests use a local fake.
type Capabilities interface {
	// IsSupported reports whether the given PromQL expression is supported.
	// If not, reason is a short human-readable explanation.
	IsSupported(expr string) (supported bool, reason string)
}

// Dashboard is Owl's in-memory representation of one Grafana dashboard.
type Dashboard struct {
	ID      string // filename slug (e.g., "cluster-overview")
	Title   string
	Panels  []Panel
	Time    TimeRange     // default time range (may be zero)
	Refresh time.Duration // default refresh interval (zero if not set or unparseable)
	Source  string        // absolute path of the source JSON file
}

// EventTarget filters the events shown in an events-type panel.
// An empty target list means "all events in the window".
type EventTarget struct {
	Source string
	Kind   string
}

// Annotation is one filter on a timeseries panel's annotations
// field. Multiple annotations are OR'd at render time on the
// client.
type Annotation struct {
	Source string
	Kind   string
}

// Panel is one panel extracted from a Grafana dashboard.
type Panel struct {
	ID           string // Grafana panel id coerced to string
	Title        string
	Type         string // raw type from JSON ("timeseries", "stat", "gauge", "events", or other)
	GridPos      GridPos
	Targets      []Target
	Unit         string        // fieldConfig.defaults.unit
	Decimals     *int          // fieldConfig.defaults.decimals; nil when unset
	Min          *float64      // fieldConfig.defaults.min; hard lower Y bound, nil when unset
	Max          *float64      // fieldConfig.defaults.max; hard upper Y bound, nil when unset
	Calc         string        // options.reduceOptions.calcs[0]; "lastNotNull" when unset
	GraphMode    string        // options.graphMode; "" when unset (no sparkline)
	Support      PanelSupport  // result of consulting Capabilities
	EventTargets []EventTarget // panels of type=events; empty means all events in window
	Annotations  []Annotation  // event overlays on timeseries panels
}

// GridPos holds the Grafana grid position of a panel.
type GridPos struct {
	X, Y, W, H int
}

// Target is one PromQL query target inside a panel.
type Target struct {
	Expr         string
	LegendFormat string
	RefID        string
}

// TimeRange holds a Grafana time-range pair like {"from":"now-1h","to":"now"}.
type TimeRange struct {
	From, To string
}

// PanelSupport describes whether a panel can be rendered by this Owl instance.
type PanelSupport struct {
	// Status is one of "supported", "unsupported", or "partial".
	// "partial" is reserved for future use; the MVP only emits
	// "supported" and "unsupported".
	Status string
	// Reason is non-empty when Status is not "supported".
	Reason string
}

// supportedPanelTypes is the set of Grafana panel types Owl honours in the MVP.
var supportedPanelTypes = map[string]bool{
	"timeseries": true,
	"stat":       true,
	"gauge":      true,
	"events":     true,
}
