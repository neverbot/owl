package host

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/neverbot/owl/internal/storage"
)

var errBoom = errors.New("boom")

type erroringAppender struct{ err error }

func (e *erroringAppender) Append(_ []storage.Sample) error { return e.err }

type fakeAppender struct {
	mu      sync.Mutex
	batches [][]storage.Sample
}

func (f *fakeAppender) Append(samples []storage.Sample) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]storage.Sample, len(samples))
	copy(cp, samples)
	f.batches = append(f.batches, cp)
	return nil
}

func (f *fakeAppender) all() []storage.Sample {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []storage.Sample
	for _, b := range f.batches {
		out = append(out, b...)
	}
	return out
}

func (f *fakeAppender) batchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.batches)
}

func TestCollectOnceEmitsSamplesFromAllParsers(t *testing.T) {
	app := &fakeAppender{}
	c := NewFromFS(app, makeProc(), time.Millisecond, func() int64 { return 1000 })
	c.CollectOnce()

	got := app.all()
	if app.batchCount() != 1 {
		t.Errorf("batchCount = %d, want 1 (one batch per CollectOnce)", app.batchCount())
	}

	want := []string{
		"node_cpu_seconds_total",
		"node_boot_time_seconds",
		"node_memory_MemTotal_bytes",
		"node_load1",
		"node_network_receive_bytes_total",
		"node_disk_read_bytes_total",
	}
	for _, metric := range want {
		found := false
		for _, s := range got {
			if s.Metric == metric {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("metric %q missing from batch", metric)
		}
	}
}

func TestHealthSnapshotIsPendingBeforeFirstTick(t *testing.T) {
	c := NewFromFS(&fakeAppender{}, makeProc(), 5*time.Second, func() int64 { return 1000 })
	h := c.HealthSnapshot()
	if !h.LastCollection.IsZero() {
		t.Errorf("LastCollection = %v, want zero", h.LastCollection)
	}
	if h.LastSamples != 0 || h.LastError != "" {
		t.Errorf("expected empty health, got %+v", h)
	}
	if h.Interval != 5*time.Second {
		t.Errorf("Interval = %v, want 5s", h.Interval)
	}
}

func TestHealthSnapshotRecordsSuccessfulCollection(t *testing.T) {
	c := NewFromFS(&fakeAppender{}, makeProc(), time.Millisecond, func() int64 { return 1000 })
	c.CollectOnce()

	h := c.HealthSnapshot()
	if h.LastCollection.IsZero() {
		t.Error("LastCollection should be set after CollectOnce")
	}
	if h.LastError != "" {
		t.Errorf("LastError = %q, want empty", h.LastError)
	}
	if h.LastSamples == 0 {
		t.Errorf("LastSamples = %d, want > 0", h.LastSamples)
	}
	if h.Duration <= 0 {
		t.Errorf("Duration = %v, want > 0", h.Duration)
	}
}

func TestHealthSnapshotRecordsAppendError(t *testing.T) {
	app := &erroringAppender{err: errBoom}
	c := NewFromFS(app, makeProc(), time.Millisecond, func() int64 { return 1000 })
	c.CollectOnce()

	h := c.HealthSnapshot()
	if h.LastError == "" {
		t.Error("LastError should be set when Append fails")
	}
	if h.LastSamples != 0 {
		t.Errorf("LastSamples = %d, want 0 on error", h.LastSamples)
	}
}

func TestRunStopsOnContextCancel(t *testing.T) {
	app := &fakeAppender{}
	c := NewFromFS(app, makeProc(), 10*time.Millisecond, func() int64 { return 1000 })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after ctx cancellation")
	}
	if app.batchCount() < 2 {
		t.Errorf("batchCount = %d, want at least 2 ticks in 50ms with 10ms interval", app.batchCount())
	}
}

func TestCollectOnceIncludesSysAndFilesystems(t *testing.T) {
	app := &fakeAppender{}
	c := NewFromFS(app, makeProc(), time.Millisecond, func() int64 { return 1000 })
	c.sys = makeSys()
	c.filesystems = newTestFilesystems(okStatfs, nil, nil)
	c.CollectOnce()

	seen := map[string]bool{}
	for _, s := range app.all() {
		seen[s.Metric] = true
	}
	for _, m := range []string{"node_cpu_seconds_total", "node_hwmon_temp_celsius", "node_thermal_zone_temp", "node_filesystem_avail_bytes"} {
		if !seen[m] {
			t.Errorf("metric %q missing", m)
		}
	}
	if app.batchCount() != 1 {
		t.Errorf("batchCount = %d, want 1", app.batchCount())
	}
}

func TestCollectOnceFailingSysParserKeepsProcSamples(t *testing.T) {
	app := &fakeAppender{}
	c := NewFromFS(app, makeProc(), time.Millisecond, func() int64 { return 1000 })
	c.sys = fstest.MapFS{"class/hwmon": {Data: []byte("not a dir")}}
	c.CollectOnce()

	seen := map[string]bool{}
	for _, s := range app.all() {
		seen[s.Metric] = true
	}
	if !seen["node_cpu_seconds_total"] {
		t.Error("proc samples lost when a sys parser fails")
	}
}

func TestNewWithEmptySysPathHasNoSys(t *testing.T) {
	c := New(&fakeAppender{}, Options{ProcPath: t.TempDir()})
	if c.sys != nil {
		t.Error("sys should be nil when SysPath is empty")
	}
}
