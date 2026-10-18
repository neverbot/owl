package host

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/neverbot/owl/internal/storage"
)

// fsStats holds the figures statfs reports for one filesystem, already
// converted to bytes / inode counts.
type fsStats struct {
	Size, Free, Avail, Files, FilesFree float64
	ReadOnly                            bool
}

// FilesystemsOptions configures a Filesystems source. Zero-valued
// function fields default to the real platform implementations.
type FilesystemsOptions struct {
	// HostProc is the host's procfs (reads 1/mountinfo for labels).
	HostProc fs.FS
	// SelfProc is owl's own procfs (reads self/mountinfo to see what
	// the container's / is).
	SelfProc fs.FS
	// Dir holds one bind-mounted folder per extra disk to measure.
	Dir string
	// Timeout bounds each statfs call. Defaults to 5 s.
	Timeout time.Duration
	// Statfs, DevOf and ListDir are injectable for tests.
	Statfs  func(path string) (fsStats, error)
	DevOf   func(path string) (string, error)
	ListDir func(dir string) ([]string, error)
}

// Filesystems measures free and used space of the filesystem holding
// owl's own / (the disk Docker stores containers on) plus every entry
// under Dir, and emits node_exporter-compatible node_filesystem_*
// samples labelled with the real host device, fstype and mountpoint.
type Filesystems struct {
	opt   FilesystemsOptions
	mu    sync.Mutex
	stuck map[string]bool
	// timedOut holds paths already warned about, cleared on recovery.
	timedOut map[string]bool
}

// NewFilesystems returns a Filesystems source with defaults applied.
func NewFilesystems(opt FilesystemsOptions) *Filesystems {
	if opt.Timeout <= 0 {
		opt.Timeout = 5 * time.Second
	}
	if opt.Statfs == nil {
		opt.Statfs = sysStatfs
	}
	if opt.DevOf == nil {
		opt.DevOf = sysDevOf
	}
	if opt.ListDir == nil {
		opt.ListDir = listSubdirs
	}
	return &Filesystems{opt: opt, stuck: map[string]bool{}, timedOut: map[string]bool{}}
}

// probeResult is the outcome of one guarded probe of a path.
type probeResult struct {
	dev     string
	devErr  error
	st      fsStats
	statErr error
}

// Collect returns one set of node_filesystem_* samples per distinct
// filesystem. Entries that cannot be probed (error, hung mount) are
// skipped for this tick. All targets are probed concurrently, so a tick
// takes at most one timeout; results are consumed in target order (root
// first, then lexical) so deduplication is deterministic.
func (f *Filesystems) Collect(now int64) []storage.Sample {
	hostMounts := readMountinfo(f.opt.HostProc, "1/mountinfo")
	selfMounts := readMountinfo(f.opt.SelfProc, "self/mountinfo")

	type target struct{ path, name string }
	targets := []target{{path: "/"}}
	if f.opt.Dir != "" {
		names, err := f.opt.ListDir(f.opt.Dir)
		if err != nil {
			slog.Warn("host filesystems: list failed", "dir", f.opt.Dir, "err", err)
		}
		sort.Strings(names)
		for _, n := range names {
			targets = append(targets, target{path: path.Join(f.opt.Dir, n), name: n})
		}
	}

	chans := make([]<-chan probeResult, len(targets))
	for i, t := range targets {
		chans[i] = f.start(t.path)
	}
	timeout := time.NewTimer(f.opt.Timeout)
	defer timeout.Stop()
	expired := false

	seen := map[string]bool{}
	var out []storage.Sample
	for i, t := range targets {
		if chans[i] == nil {
			continue // previous probe still stuck
		}
		var r probeResult
		select {
		case r = <-chans[i]:
		default:
			if expired {
				f.markTimedOut(t.path)
				continue
			}
			select {
			case r = <-chans[i]:
			case <-timeout.C:
				expired = true
				f.markTimedOut(t.path)
				continue
			}
		}
		if r.statErr != nil {
			slog.Debug("host filesystems: statfs failed", "path", t.path, "err", r.statErr)
			continue
		}
		lbl, key, ro, resolved := f.labels(t.path, t.name, r, hostMounts, selfMounts)
		if seen[key] {
			continue
		}
		seen[key] = true
		if !resolved {
			ro = r.st.ReadOnly
		}
		out = append(out, fsSamples(lbl, r.st, ro, now)...)
	}
	return out
}

// labels resolves the host device / fstype / mountpoint of p and
// returns them with a dedup key (the device id whenever it is known),
// the resolved mount's read-only flag, and whether a host mount matched.
func (f *Filesystems) labels(p, name string, r probeResult, host, self []mountEntry) (lbl map[string]string, key string, ro, resolved bool) {
	var e mountEntry
	ok := false
	overlayRoot := false
	if p == "/" {
		if se, found := findMountpoint(self, "/"); found && se.FSType == "overlay" {
			overlayRoot = true
			if up := se.SuperOpts["upperdir"]; up != "" {
				e, ok = findByPath(host, up)
			}
		}
	}
	// An overlay root's own device matches the container's "merged"
	// mount, which changes on every recreate: never resolve it by device.
	if !ok && !overlayRoot && r.devErr == nil {
		e, ok = findByDev(host, r.dev)
	}
	if ok && e.FSType == "overlay" {
		ok = false
	}

	lbl = map[string]string{"job": "host"}
	switch {
	case ok:
		lbl["device"], lbl["fstype"], lbl["mountpoint"] = e.Source, e.FSType, e.Mountpoint
		key, ro = e.MajorMinor, e.readOnly()
	default:
		lbl["device"], lbl["fstype"], lbl["mountpoint"] = "unknown", "unknown", p
		if se, found := findMountpoint(self, p); found {
			lbl["device"], lbl["fstype"] = se.Source, se.FSType
		}
		key = "path:" + p
		if r.devErr == nil {
			key = r.dev
		}
	}
	if name != "" {
		lbl["name"] = name
	}
	return lbl, key, ro, ok
}

// start launches a guarded probe (device id + statfs) of p. It returns
// nil when the previous probe of p is still blocked (hung NFS/CIFS
// mount), so goroutines never pile up; p is retried once that probe
// returns.
func (f *Filesystems) start(p string) <-chan probeResult {
	f.mu.Lock()
	if f.stuck[p] {
		f.mu.Unlock()
		return nil
	}
	f.stuck[p] = true
	f.mu.Unlock()

	ch := make(chan probeResult, 1)
	go func() {
		var r probeResult
		r.dev, r.devErr = f.opt.DevOf(p)
		r.st, r.statErr = f.opt.Statfs(p)
		f.mu.Lock()
		delete(f.stuck, p)
		recovered := f.timedOut[p]
		delete(f.timedOut, p)
		f.mu.Unlock()
		if recovered {
			slog.Info("host filesystems: path responded again", "path", p)
		}
		ch <- r
	}()
	return ch
}

// markTimedOut records that p's probe exceeded the timeout, warning only
// on the transition into that state.
func (f *Filesystems) markTimedOut(p string) {
	f.mu.Lock()
	first := !f.timedOut[p]
	f.timedOut[p] = true
	f.mu.Unlock()
	if first {
		slog.Warn("host filesystems: probe timed out, skipping until it returns", "path", p, "timeout", f.opt.Timeout)
	}
}

// fsSamples renders st as the six node_filesystem_* samples sharing lbl.
func fsSamples(lbl map[string]string, st fsStats, readOnly bool, now int64) []storage.Sample {
	ro := 0.0
	if readOnly {
		ro = 1
	}
	return []storage.Sample{
		{Metric: "node_filesystem_size_bytes", Labels: lbl, TS: now, Value: st.Size},
		{Metric: "node_filesystem_free_bytes", Labels: lbl, TS: now, Value: st.Free},
		{Metric: "node_filesystem_avail_bytes", Labels: lbl, TS: now, Value: st.Avail},
		{Metric: "node_filesystem_files", Labels: lbl, TS: now, Value: st.Files},
		{Metric: "node_filesystem_files_free", Labels: lbl, TS: now, Value: st.FilesFree},
		{Metric: "node_filesystem_readonly", Labels: lbl, TS: now, Value: ro},
	}
}

// listSubdirs returns the names of directories (or symlinks) in dir.
// A missing dir is not an error: it just means no extra disks.
func listSubdirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
			out = append(out, e.Name())
		}
	}
	return out, nil
}
