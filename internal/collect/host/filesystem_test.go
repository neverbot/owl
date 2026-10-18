package host

import (
	"errors"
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
	if got["node_filesystem_readonly"] != 1 {
		t.Errorf("readonly = %v, want 1", got["node_filesystem_readonly"])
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
	time.Sleep(20 * time.Millisecond)
	f.Collect(3000)
	if n := count(); n != 2 {
		t.Errorf("statfs calls = %d, want 2 after release", n)
	}
}
