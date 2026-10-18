package host

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"sort"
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
	return &Filesystems{opt: opt, stuck: map[string]bool{}}
}

// Collect returns one set of node_filesystem_* samples per distinct
// filesystem. Entries that cannot be statted (error, hung mount) are
// skipped for this tick.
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

	seen := map[string]bool{}
	var out []storage.Sample
	for _, t := range targets {
		lbl, key := f.labels(t.path, t.name, hostMounts, selfMounts)
		if seen[key] {
			continue
		}
		st, ok := f.stat(t.path)
		if !ok {
			continue
		}
		seen[key] = true
		out = append(out, fsSamples(lbl, st, now)...)
	}
	return out
}

// labels resolves the host device / fstype / mountpoint of p and
// returns them with a dedup key (the device id when resolved).
func (f *Filesystems) labels(p, name string, host, self []mountEntry) (map[string]string, string) {
	var e mountEntry
	ok := false
	if p == "/" {
		if se, found := findMountpoint(self, "/"); found && se.FSType == "overlay" {
			if up := se.SuperOpts["upperdir"]; up != "" {
				e, ok = findByPath(host, up)
			}
		} else if mm, err := f.opt.DevOf(p); err == nil {
			e, ok = findByDev(host, mm)
		}
	} else if mm, err := f.opt.DevOf(p); err == nil {
		e, ok = findByDev(host, mm)
	}

	lbl := map[string]string{"job": "host"}
	var key string
	if ok {
		lbl["device"], lbl["fstype"], lbl["mountpoint"] = e.Source, e.FSType, e.Mountpoint
		key = e.MajorMinor
	} else {
		lbl["device"], lbl["fstype"], lbl["mountpoint"] = "unknown", "unknown", p
		if se, found := findMountpoint(self, p); found {
			lbl["device"], lbl["fstype"] = se.Source, se.FSType
		}
		key = "path:" + p
	}
	if name != "" {
		lbl["name"] = name
	}
	return lbl, key
}

// stat runs statfs on p with a timeout. A path whose previous call is
// still blocked (hung NFS/CIFS mount) is skipped rather than piling up
// goroutines; it is retried once that call returns.
func (f *Filesystems) stat(p string) (fsStats, bool) {
	f.mu.Lock()
	if f.stuck[p] {
		f.mu.Unlock()
		return fsStats{}, false
	}
	f.stuck[p] = true
	f.mu.Unlock()

	type result struct {
		st  fsStats
		err error
	}
	ch := make(chan result, 1)
	go func() {
		st, err := f.opt.Statfs(p)
		f.mu.Lock()
		delete(f.stuck, p)
		f.mu.Unlock()
		ch <- result{st, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			slog.Debug("host filesystems: statfs failed", "path", p, "err", r.err)
			return fsStats{}, false
		}
		return r.st, true
	case <-time.After(f.opt.Timeout):
		slog.Warn("host filesystems: statfs timed out, skipping until it returns", "path", p, "timeout", f.opt.Timeout)
		return fsStats{}, false
	}
}

// fsSamples renders st as the six node_filesystem_* samples sharing lbl.
func fsSamples(lbl map[string]string, st fsStats, now int64) []storage.Sample {
	ro := 0.0
	if st.ReadOnly {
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
		if e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
			out = append(out, e.Name())
		}
	}
	return out, nil
}
