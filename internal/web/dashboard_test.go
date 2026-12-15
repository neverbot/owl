package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/neverbot/owl/internal/dashboards"
)

func TestDashboardViewRendersHTML(t *testing.T) {
	loader := buildTestLoader(t)
	s := NewServer(Options{Loader: loader})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/d/alpha", nil)
	s.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.Bytes()

	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("content-type = %q", ct)
	}

	checks := [][]byte{
		[]byte(`class="page-title">Alpha</h1>`),
		[]byte(`class="panel`),
		[]byte(`data-queries='[{&#34;expr&#34;:&#34;metric_a&#34;,&#34;legend&#34;:&#34;&#34;}]'`),
		[]byte(`data-status="supported"`),
		[]byte(`data-unit=`),
		[]byte(`data-panel-id=`),
		[]byte(`data-refresh=`),
		[]byte(`class="panel__chart"`),
		[]byte(`class="panel__value`),
		[]byte(`data-theme-toggle`),
	}
	for _, want := range checks {
		if !bytes.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

func TestDashboardViewNotFound(t *testing.T) {
	loader := buildTestLoader(t)
	s := NewServer(Options{Loader: loader})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/d/nope", nil)
	s.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestDashboardViewGridPos(t *testing.T) {
	loader := buildTestLoader(t)
	s := NewServer(Options{Loader: loader})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/d/beta", nil)
	s.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.Bytes()

	// beta has two panels:
	// P1: gridPos x=0 y=0 w=12 h=8 → grid-column:1/span 12; grid-row:1/span 8
	// P2: gridPos x=12 y=0 w=12 h=8 → grid-column:13/span 12; grid-row:1/span 8
	if !bytes.Contains(body, []byte("grid-column:1/span 12")) {
		t.Error("body missing grid-column:1/span 12")
	}
	if !bytes.Contains(body, []byte("grid-column:13/span 12")) {
		t.Error("body missing grid-column:13/span 12")
	}
}

func TestDashboardViewNoLoader(t *testing.T) {
	s := NewServer(Options{})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/d/anything", nil)
	s.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestDashboardViewRefreshAttribute(t *testing.T) {
	loader := buildTestLoader(t)
	s := NewServer(Options{Loader: loader})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/d/alpha", nil)
	s.ServeHTTP(rec, req)

	body := rec.Body.Bytes()
	// alpha has refresh "5s" → 5000 ms
	if !bytes.Contains(body, []byte(`data-refresh="5000"`)) {
		t.Errorf("body missing data-refresh=5000, got:\n%s", body)
	}
}

func TestBuildDashboardData_StatPanelFlags(t *testing.T) {
	dec := 2
	d := &dashboards.Dashboard{
		ID:    "x",
		Title: "X",
		Panels: []dashboards.Panel{
			{
				ID:        "1",
				Type:      "stat",
				Title:     "Scans",
				Unit:      "none",
				Calc:      "max",
				Decimals:  &dec,
				GraphMode: "area",
				Targets:   []dashboards.Target{{Expr: "up"}},
				Support:   dashboards.PanelSupport{Status: "supported"},
			},
		},
	}
	got := buildDashboardData(d)
	if len(got.Panels) != 1 {
		t.Fatalf("got %d panels, want 1", len(got.Panels))
	}
	p := got.Panels[0]
	if !p.IsStat {
		t.Error("IsStat = false, want true")
	}
	if p.Calc != "max" {
		t.Errorf("Calc = %q, want max", p.Calc)
	}
	if p.Decimals != "2" {
		t.Errorf("Decimals = %q, want \"2\"", p.Decimals)
	}
	if p.GraphMode != "area" {
		t.Errorf("GraphMode = %q, want area", p.GraphMode)
	}
}

func TestBuildDashboardData_GaugePanelIsStat(t *testing.T) {
	d := &dashboards.Dashboard{
		Panels: []dashboards.Panel{
			{ID: "1", Type: "gauge", Calc: "lastNotNull", Support: dashboards.PanelSupport{Status: "supported"}},
		},
	}
	got := buildDashboardData(d)
	if !got.Panels[0].IsStat {
		t.Error("gauge should set IsStat = true")
	}
}

func TestBuildDashboardData_TimeseriesIsNotStat(t *testing.T) {
	d := &dashboards.Dashboard{
		Panels: []dashboards.Panel{
			{ID: "1", Type: "timeseries", Support: dashboards.PanelSupport{Status: "supported"}},
		},
	}
	got := buildDashboardData(d)
	if got.Panels[0].IsStat {
		t.Error("timeseries should set IsStat = false")
	}
}

func TestBuildDashboardData_MultiTargetEmitsQueriesJSON(t *testing.T) {
	d := &dashboards.Dashboard{
		Panels: []dashboards.Panel{
			{
				ID:    "1",
				Type:  "timeseries",
				Title: "Updates & failures",
				Targets: []dashboards.Target{
					{Expr: "watchtower_containers_updated_count_total", LegendFormat: "updated"},
					{Expr: "watchtower_containers_failed_total", LegendFormat: "failed"},
				},
				Support: dashboards.PanelSupport{Status: "supported"},
			},
		},
	}
	got := buildDashboardData(d)
	if len(got.Panels) != 1 {
		t.Fatalf("got %d panels, want 1", len(got.Panels))
	}
	var parsed []map[string]string
	if err := json.Unmarshal([]byte(got.Panels[0].Queries), &parsed); err != nil {
		t.Fatalf("Queries is not JSON: %v (raw: %q)", err, got.Panels[0].Queries)
	}
	if len(parsed) != 2 {
		t.Fatalf("got %d queries, want 2", len(parsed))
	}
	if parsed[0]["expr"] != "watchtower_containers_updated_count_total" || parsed[0]["legend"] != "updated" {
		t.Errorf("queries[0] = %+v, want {expr: updated_count_total, legend: updated}", parsed[0])
	}
	if parsed[1]["expr"] != "watchtower_containers_failed_total" || parsed[1]["legend"] != "failed" {
		t.Errorf("queries[1] = %+v, want {expr: failed_total, legend: failed}", parsed[1])
	}
}

func TestBuildDashboardData_SingleTargetStillEmitsArray(t *testing.T) {
	d := &dashboards.Dashboard{
		Panels: []dashboards.Panel{
			{
				ID:      "1",
				Type:    "timeseries",
				Targets: []dashboards.Target{{Expr: "up", LegendFormat: ""}},
				Support: dashboards.PanelSupport{Status: "supported"},
			},
		},
	}
	got := buildDashboardData(d)
	var parsed []map[string]string
	if err := json.Unmarshal([]byte(got.Panels[0].Queries), &parsed); err != nil {
		t.Fatalf("Queries is not JSON: %v", err)
	}
	if len(parsed) != 1 || parsed[0]["expr"] != "up" {
		t.Fatalf("queries = %+v, want single up entry", parsed)
	}
}

func TestBuildDashboardData_NoTargetsEmitsEmptyArray(t *testing.T) {
	d := &dashboards.Dashboard{
		Panels: []dashboards.Panel{
			{ID: "1", Type: "timeseries", Support: dashboards.PanelSupport{Status: "supported"}},
		},
	}
	got := buildDashboardData(d)
	if got.Panels[0].Queries != "[]" {
		t.Errorf("Queries = %q, want %q", got.Panels[0].Queries, "[]")
	}
}

// TestBuildDashboardDataEventsPanel asserts an events panel emits
// IsEvents=true and a populated EventTargetsJSON.
func TestBuildDashboardDataEventsPanel(t *testing.T) {
	d := &dashboards.Dashboard{
		Title: "x",
		Panels: []dashboards.Panel{{
			ID:           "1",
			Type:         "events",
			Title:        "ev",
			GridPos:      dashboards.GridPos{W: 24, H: 8},
			EventTargets: []dashboards.EventTarget{{Source: "a", Kind: "k"}},
			Support:      dashboards.PanelSupport{Status: "supported"},
		}},
	}
	data := buildDashboardData(d)
	if !data.Panels[0].IsEvents {
		t.Fatal("IsEvents false")
	}
	if data.Panels[0].EventTargetsJSON == "" || data.Panels[0].EventTargetsJSON == "null" {
		t.Fatalf("EventTargetsJSON=%q", data.Panels[0].EventTargetsJSON)
	}
}

// TestBuildDashboardData_EmptyAnnotationsEmitEmptyString asserts a
// panel without annotations emits "" (not "null") so the template
// can skip the data-annotations attribute. Regression: emitting
// "null" made drawAnnotations throw on null.length and silently
// swallowed the renderLegend call that runs right after.
func TestBuildDashboardData_EmptyAnnotationsEmitEmptyString(t *testing.T) {
	d := &dashboards.Dashboard{
		Title: "x",
		Panels: []dashboards.Panel{{
			ID:      "1",
			Type:    "timeseries",
			Title:   "ts",
			GridPos: dashboards.GridPos{W: 12, H: 8},
			Targets: []dashboards.Target{{Expr: "up"}},
			Support: dashboards.PanelSupport{Status: "supported"},
		}},
	}
	data := buildDashboardData(d)
	if got := data.Panels[0].AnnotationsJSON; got != "" {
		t.Fatalf("AnnotationsJSON=%q, want empty string", got)
	}
	if got := data.Panels[0].EventTargetsJSON; got != "" {
		t.Fatalf("EventTargetsJSON=%q, want empty string", got)
	}
}

func TestDashboardViewMinMaxAttributes(t *testing.T) {
	dir := t.TempDir()
	dash := []byte(`{"title":"Bounds","panels":[
		{"id":1,"type":"timeseries","title":"Bounded","gridPos":{"x":0,"y":0,"w":12,"h":8},
		 "fieldConfig":{"defaults":{"unit":"percent","min":0,"max":1}},
		 "targets":[{"expr":"metric_a"}]},
		{"id":2,"type":"timeseries","title":"MinOnly","gridPos":{"x":12,"y":0,"w":12,"h":8},
		 "fieldConfig":{"defaults":{"min":-2.5}},
		 "targets":[{"expr":"metric_b"}]},
		{"id":3,"type":"timeseries","title":"Free","gridPos":{"x":0,"y":8,"w":12,"h":8},
		 "targets":[{"expr":"metric_c"}]}
	]}`)
	if err := os.WriteFile(dir+"/bounds.json", dash, 0o644); err != nil {
		t.Fatal(err)
	}
	loader := dashboards.NewLoader(dir, fakeCaps{})
	if err := loader.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	s := NewServer(Options{Loader: loader})

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/d/bounds", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()

	for _, want := range []string{`data-min="0"`, `data-max="1"`, `data-min="-2.5"`} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %s", want)
		}
	}
	if n := strings.Count(body, "data-min="); n != 2 {
		t.Errorf("data-min appears %d times, want 2 (unbounded panel must omit it)", n)
	}
	if n := strings.Count(body, "data-max="); n != 1 {
		t.Errorf("data-max appears %d times, want 1", n)
	}
}

// TestBuildDashboardData_EventFiltersUseLowercaseKeys asserts the
// events-panel targets and timeseries annotations are emitted with the
// lowercase source/kind keys chart.js reads. Regression: marshaling
// the untagged dashboards structs produced "Source"/"Kind", so the
// client never sent a filter and every panel showed all events.
func TestBuildDashboardData_EventFiltersUseLowercaseKeys(t *testing.T) {
	d := &dashboards.Dashboard{
		Title: "x",
		Panels: []dashboards.Panel{
			{
				ID:           "1",
				Type:         "events",
				Title:        "ev",
				GridPos:      dashboards.GridPos{W: 24, H: 8},
				EventTargets: []dashboards.EventTarget{{Source: "watchtower", Kind: "image-updated"}},
				Support:      dashboards.PanelSupport{Status: "supported"},
			},
			{
				ID:          "2",
				Type:        "timeseries",
				Title:       "ts",
				GridPos:     dashboards.GridPos{W: 12, H: 8},
				Targets:     []dashboards.Target{{Expr: "up"}},
				Annotations: []dashboards.Annotation{{Source: "watchtower", Kind: ""}},
				Support:     dashboards.PanelSupport{Status: "supported"},
			},
		},
	}
	data := buildDashboardData(d)
	if got, want := data.Panels[0].EventTargetsJSON, `[{"source":"watchtower","kind":"image-updated"}]`; got != want {
		t.Errorf("EventTargetsJSON=%s, want %s", got, want)
	}
	if got, want := data.Panels[1].AnnotationsJSON, `[{"source":"watchtower","kind":""}]`; got != want {
		t.Errorf("AnnotationsJSON=%s, want %s", got, want)
	}
}
