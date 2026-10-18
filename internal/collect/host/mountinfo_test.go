package host

import "testing"

const hostMountinfo = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
23 22 8:17 / /srv/disk1 rw,relatime shared:2 - ext4 /dev/sdb1 rw
24 22 8:17 /sub /mnt/bind rw,relatime shared:2 - ext4 /dev/sdb1 rw
25 22 8:33 / /srv/my\040disk rw,relatime - xfs /dev/sdc1 rw
26 22 0:50 / /var/lib/docker/overlay2/abc/merged rw - overlay overlay rw,lowerdir=/var/lib/docker/overlay2/l/X,upperdir=/var/lib/docker/overlay2/abc/diff,workdir=/var/lib/docker/overlay2/abc/work
garbage line
`

func TestParseMountinfo(t *testing.T) {
	es := parseMountinfo(hostMountinfo)
	if len(es) != 5 {
		t.Fatalf("len = %d, want 5", len(es))
	}
	if es[0].MajorMinor != "8:1" || es[0].Mountpoint != "/" || es[0].FSType != "ext4" || es[0].Source != "/dev/sda1" {
		t.Errorf("entry 0 = %+v", es[0])
	}
	if es[0].Options != "rw,relatime" {
		t.Errorf("options = %q", es[0].Options)
	}
	if es[3].Mountpoint != "/srv/my disk" {
		t.Errorf("octal escape not decoded: %q", es[3].Mountpoint)
	}
	if got := es[4].SuperOpts["upperdir"]; got != "/var/lib/docker/overlay2/abc/diff" {
		t.Errorf("upperdir = %q", got)
	}
}

func TestFindByDevPrefersRootThenShortest(t *testing.T) {
	es := parseMountinfo(hostMountinfo)
	e, ok := findByDev(es, "8:17")
	if !ok || e.Mountpoint != "/srv/disk1" {
		t.Errorf("findByDev(8:17) = %+v, %v; want /srv/disk1", e, ok)
	}
	if _, ok := findByDev(es, "9:9"); ok {
		t.Error("findByDev(9:9) should miss")
	}
}

func TestFindByPathLongestPrefix(t *testing.T) {
	es := parseMountinfo(hostMountinfo)
	e, ok := findByPath(es, "/var/lib/docker/overlay2/abc/diff")
	if !ok || e.Mountpoint != "/" {
		t.Errorf("upperdir on root fs: got %+v, %v", e, ok)
	}
	e, ok = findByPath(es, "/srv/disk1/docker/overlay2/x/diff")
	if !ok || e.Mountpoint != "/srv/disk1" {
		t.Errorf("upperdir on disk1: got %+v, %v", e, ok)
	}
	e, _ = findByPath(es, "/srv/disk10/x")
	if e.Mountpoint != "/" {
		t.Errorf("/srv/disk10 must not match /srv/disk1, got %q", e.Mountpoint)
	}
}

func TestFindMountpointLastWins(t *testing.T) {
	es := parseMountinfo("1 0 0:1 / / rw - ext4 a rw\n2 1 0:2 / / rw - overlay overlay rw,upperdir=/u\n")
	e, ok := findMountpoint(es, "/")
	if !ok || e.FSType != "overlay" {
		t.Errorf("got %+v, %v; want stacked overlay", e, ok)
	}
}

func TestUnescapeMount(t *testing.T) {
	for in, want := range map[string]string{
		`/a\040b`: "/a b",
		`a\040`:   "a ", // escape at the very end
		`a\134b`:  `a\b`,
		`a\`:      `a\`,     // trailing backslash
		`a\9xxb`:  `a\9xxb`, // invalid octal digits
		`a\04`:    `a\04`,   // truncated escape
		"plain":   "plain",
	} {
		if got := unescapeMount(in); got != want {
			t.Errorf("unescapeMount(%q) = %q, want %q", in, got, want)
		}
	}
}
