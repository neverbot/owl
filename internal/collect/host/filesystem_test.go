package host

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/neverbot/owl/internal/storage"
)

const selfOverlay = "1 0 0:50 / / rw - overlay overlay rw,lowerdir=/l,upperdir=/var/lib/docker/overlay2/abc/diff,workdir=/w\n" +
	"2 1 8:17 / /host/fs/disk1 ro - ext4 /dev/sdb1 rw\n" +
	"3 1 8:65 / /host/fs/ghost ro - ext4 /dev/sde1 rw\n"

func newTestFilesystems(statfs func(string) (fsStats, error), devs map[string]string, names []string) *Filesystems {
	return NewFilesystems(FilesystemsOptions{
		HostProc: fstest.MapFS{"1/mountinfo": {Data: []byte(hostMountinfo)}},
		SelfProc: fstest.MapFS{"self/mountinfo": {Data: []byte(selfOverlay)}},
		Dir:      "/host/fs",
		Timeout:  50 * time.Millisecond,
		Statfs:   statfs,
		DevOf: func(p string) (string, error) {
			if mm, ok := devs[p]; ok {
				return mm, nil
			}
			return "", errors.New("no dev")
		},
		ListDir: func(string) ([]string, error) { return names, nil },
	})
}

func okStatfs(string) (fsStats, error) {
	return fsStats{Size: 100, Free: 40, Avail: 30, Files: 10, FilesFree: 5}, nil
}

func byMountpoint(samples []storage.Sample, metric string) map[string]storage.Sample {
	out := map[string]storage.Sample{}
	for _, s := range samples {
		if s.Metric == metric {
			out[s.Labels["mountpoint"]] = s
		}
	}
	return out
}

func TestFilesystemsRootResolvesViaUpperdir(t *testing.T) {
	f := newTestFilesystems(okStatfs, nil, nil)
	got := byMountpoint(f.Collect(1000), "node_filesystem_avail_bytes")
	s, ok := got["/"]
	if !ok {
		t.Fatalf("no root sample; got %v", got)
	}
	if s.Labels["device"] != "/dev/sda1" || s.Labels["fstype"] != "ext4" || s.Value != 30 {
		t.Errorf("root sample = %+v", s)
	}
	if _, has := s.Labels["name"]; has {
		t.Error("root sample must not carry a name label")
	}
}

func TestFilesystemsMountedDiskResolvesByDev(t *testing.T) {
	f := newTestFilesystems(okStatfs, map[string]string{"/host/fs/disk1": "8:17"}, []string{"disk1"})
	s, ok := byMountpoint(f.Collect(1000), "node_filesystem_size_bytes")["/srv/disk1"]
	if !ok {
		t.Fatal("disk1 not reported under its host mountpoint")
	}
	if s.Labels["name"] != "disk1" || s.Labels["device"] != "/dev/sdb1" {
		t.Errorf("labels = %v", s.Labels)
	}
}

func TestFilesystemsFallbackLabels(t *testing.T) {
	f := newTestFilesystems(okStatfs, nil, []string{"ghost"})
	s, ok := byMountpoint(f.Collect(1000), "node_filesystem_size_bytes")["/host/fs/ghost"]
	if !ok {
		t.Fatal("unresolvable disk must still be reported, under its container path")
	}
	if s.Labels["device"] != "/dev/sde1" || s.Labels["fstype"] != "ext4" {
		t.Errorf("fallback labels from self mountinfo = %v", s.Labels)
	}
}

func TestFilesystemsDedupSameDevice(t *testing.T) {
	// disk1 folder lives on the root fs (8:1) -> one series only.
	f := newTestFilesystems(okStatfs, map[string]string{"/host/fs/disk1": "8:1"}, []string{"disk1"})
	n := 0
	for _, s := range f.Collect(1000) {
		if s.Metric == "node_filesystem_size_bytes" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("size samples = %d, want 1 (deduped)", n)
	}
}

func TestFilesystemsMetricSet(t *testing.T) {
	f := newTestFilesystems(func(string) (fsStats, error) {
		return fsStats{Size: 1, ReadOnly: true}, nil
	}, nil, nil)
	got := map[string]float64{}
	for _, s := range f.Collect(1000) {
		got[s.Metric] = s.Value
	}
	for _, m := range []string{
		"node_filesystem_size_bytes", "node_filesystem_free_bytes", "node_filesystem_avail_bytes",
		"node_filesystem_files", "node_filesystem_files_free", "node_filesystem_readonly",
	} {
		if _, ok := got[m]; !ok {
			t.Errorf("missing %s", m)
		}
	}
	if got["node_filesystem_readonly"] != 0 {
		t.Errorf("readonly = %v, want 0 (mount is rw; statfs flag ignored when resolved)", got["node_filesystem_readonly"])
	}
}

func TestFilesystemsStatfsErrorSkipsEntry(t *testing.T) {
	f := newTestFilesystems(func(p string) (fsStats, error) {
		if p == "/" {
			return fsStats{}, errors.New("boom")
		}
		return fsStats{Size: 1}, nil
	}, map[string]string{"/host/fs/disk1": "8:17"}, []string{"disk1"})
	got := byMountpoint(f.Collect(1000), "node_filesystem_size_bytes")
	if _, ok := got["/"]; ok {
		t.Error("root should be skipped on statfs error")
	}
	if _, ok := got["/srv/disk1"]; !ok {
		t.Error("disk1 should still be reported")
	}
}

func TestFilesystemsHungStatfsTimesOutAndIsNotRestarted(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	count := func() int { mu.Lock(); defer mu.Unlock(); return calls }
	f := newTestFilesystems(func(string) (fsStats, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		<-release
		return fsStats{Size: 1}, nil
	}, nil, nil)
	start := time.Now()
	if got := f.Collect(1000); len(got) != 0 {
		t.Errorf("hung statfs should yield no samples, got %d", len(got))
	}
	if time.Since(start) > time.Second {
		t.Error("Collect did not honour the timeout")
	}
	f.Collect(2000) // path still stuck: must not start a second call
	if n := count(); n != 1 {
		t.Errorf("statfs calls = %d, want 1 while stuck", n)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.mu.Lock()
		n := len(f.stuck)
		f.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stuck set never cleared after release")
		}
		time.Sleep(time.Millisecond)
	}
	f.Collect(3000)
	if n := count(); n != 2 {
		t.Errorf("statfs calls = %d, want 2 after release", n)
	}
}

func sizeNames(samples []storage.Sample) []string {
	var out []string
	for _, s := range samples {
		if s.Metric == "node_filesystem_size_bytes" {
			out = append(out, s.Labels["mountpoint"]+"|"+s.Labels["name"])
		}
	}
	sort.Strings(out)
	return out
}

func TestFilesystemsHungDevOfTimesOut(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	f := newTestFilesystems(okStatfs, nil, nil)
	f.opt.DevOf = func(string) (string, error) { <-release; return "", nil }
	start := time.Now()
	if got := f.Collect(1000); len(got) != 0 {
		t.Errorf("hung DevOf should yield no samples, got %d", len(got))
	}
	if time.Since(start) > time.Second {
		t.Error("Collect did not honour the timeout for DevOf")
	}
}

func TestFilesystemsReadonlyFromMountOptions(t *testing.T) {
	ro := func(string) (fsStats, error) { return fsStats{Size: 1, ReadOnly: true}, nil }
	rw := func(string) (fsStats, error) { return fsStats{Size: 1}, nil }
	value := func(f *Filesystems, mp string) float64 {
		return byMountpoint(f.Collect(1), "node_filesystem_readonly")[mp].Value
	}

	// Resolved + rw mount, container sees :ro bind -> 0.
	f := newTestFilesystems(ro, map[string]string{"/host/fs/disk1": "8:17"}, []string{"disk1"})
	if v := value(f, "/srv/disk1"); v != 0 {
		t.Errorf("rw host mount reported readonly=%v", v)
	}
	// Resolved + ro mount, statfs says rw -> 1.
	f = newTestFilesystems(rw, map[string]string{"/host/fs/disk1": "8:17"}, []string{"disk1"})
	f.opt.HostProc = fstest.MapFS{"1/mountinfo": {Data: []byte(
		"22 1 8:1 / / rw - ext4 /dev/sda1 rw\n23 22 8:17 / /srv/disk1 ro,relatime - ext4 /dev/sdb1 rw\n")}}
	if v := value(f, "/srv/disk1"); v != 1 {
		t.Errorf("ro host mount reported readonly=%v", v)
	}
	// Unresolved -> statfs flag.
	f = newTestFilesystems(ro, nil, []string{"ghost"})
	if v := value(f, "/host/fs/ghost"); v != 1 {
		t.Errorf("unresolved fallback should use statfs flag, got %v", v)
	}
}

func TestFilesystemsDedupKeyIsDeviceWhenUnresolved(t *testing.T) {
	f := newTestFilesystems(okStatfs, map[string]string{"/host/fs/a": "9:9", "/host/fs/b": "9:9"}, []string{"b", "a"})
	got := sizeNames(f.Collect(1))
	n := 0
	for _, g := range got {
		if g == "/host/fs/a|a" {
			n++
		}
		if g == "/host/fs/b|b" {
			t.Error("b should be deduped against a (same device 9:9)")
		}
	}
	if n != 1 {
		t.Errorf("a missing: %v", got)
	}
}

func TestFilesystemsLexicalDedupKeepsFirstName(t *testing.T) {
	f := newTestFilesystems(okStatfs, map[string]string{"/host/fs/a": "8:17", "/host/fs/b": "8:17"}, []string{"b", "a"})
	got := byMountpoint(f.Collect(1), "node_filesystem_size_bytes")
	if s, ok := got["/srv/disk1"]; !ok || s.Labels["name"] != "a" {
		t.Errorf("want one /srv/disk1 sample named a, got %v", got)
	}
}

func TestFilesystemsOverlayRootNeverLabelledByMergedMount(t *testing.T) {
	f := newTestFilesystems(okStatfs, map[string]string{"/": "0:50"}, nil)
	f.opt.HostProc = fstest.MapFS{"1/mountinfo": {Data: []byte(
		"23 22 8:17 / /srv/disk1 rw - ext4 /dev/sdb1 rw\n" +
			"26 22 0:50 / /var/lib/docker/overlay2/abc/merged rw - overlay overlay rw\n")}}
	s, ok := byMountpoint(f.Collect(1), "node_filesystem_size_bytes")["/"]
	if !ok || s.Labels["fstype"] != "overlay" {
		t.Errorf("overlay root must keep mountpoint / with self labels, got %v", s.Labels)
	}
}

func TestFilesystemsRejectsOverlayDeviceMatch(t *testing.T) {
	f := newTestFilesystems(okStatfs, map[string]string{"/host/fs/x": "0:50"}, []string{"x"})
	f.opt.HostProc = fstest.MapFS{"1/mountinfo": {Data: []byte(
		"1 0 8:1 / / rw - ext4 /dev/sda1 rw\n26 1 0:50 / /var/lib/docker/overlay2/abc/merged rw - overlay overlay rw\n")}}
	if _, ok := byMountpoint(f.Collect(1), "node_filesystem_size_bytes")["/var/lib/docker/overlay2/abc/merged"]; ok {
		t.Error("overlay mount must not be used as a label")
	}
}

func TestListSubdirsMissingDir(t *testing.T) {
	got, err := listSubdirs(filepath.Join(t.TempDir(), "nope"))
	if got != nil || err != nil {
		t.Errorf("listSubdirs(missing) = %v, %v; want nil, nil", got, err)
	}
}

func TestFilesystemsTimedOutStateTransitions(t *testing.T) {
	release := make(chan struct{})
	f := newTestFilesystems(func(string) (fsStats, error) { <-release; return fsStats{Size: 1}, nil }, nil, nil)
	timedOut := func() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.timedOut) }
	f.Collect(1)
	f.Collect(2)
	if n := timedOut(); n != 1 {
		t.Errorf("timedOut entries = %d, want 1", n)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for timedOut() != 0 || func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.stuck) != 0 }() {
		if time.Now().After(deadline) {
			t.Fatal("timedOut/stuck not cleared after recovery")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestFilesystemsListErrorStillEmitsRoot(t *testing.T) {
	f := newTestFilesystems(okStatfs, nil, nil)
	f.opt.ListDir = func(string) ([]string, error) { return nil, errors.New("boom") }
	if _, ok := byMountpoint(f.Collect(1), "node_filesystem_size_bytes")["/"]; !ok {
		t.Error("root sample missing after list error")
	}
}

func TestFilesystemsTargetsAreStattedConcurrently(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	f := newTestFilesystems(func(string) (fsStats, error) { <-release; return fsStats{}, nil },
		nil, []string{"a", "b", "c", "d"})
	f.opt.Timeout = 100 * time.Millisecond
	start := time.Now()
	f.Collect(1)
	if d := time.Since(start); d > 300*time.Millisecond {
		t.Errorf("Collect took %v for 5 hung targets; probes must run concurrently", d)
	}
}

func TestListSubdirsSkipsHiddenAndFiles(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"disk1", ".Trash"} {
		if err := os.Mkdir(filepath.Join(d, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(d, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := listSubdirs(d)
	if err != nil || len(got) != 1 || got[0] != "disk1" {
		t.Errorf("listSubdirs = %v, %v; want [disk1]", got, err)
	}
}
