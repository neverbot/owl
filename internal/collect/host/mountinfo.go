package host

import (
	"io/fs"
	"strconv"
	"strings"
)

// mountEntry is one line of /proc/<pid>/mountinfo.
type mountEntry struct {
	MajorMinor string
	Root       string
	Mountpoint string
	// Options are the per-mount options (field 6), e.g. "ro,relatime".
	Options   string
	FSType    string
	Source    string
	SuperOpts map[string]string
}

// readMountinfo reads and parses name from fsys. A nil fsys or an
// unreadable file yields no entries; callers fall back to defaults.
func readMountinfo(fsys fs.FS, name string) []mountEntry {
	if fsys == nil {
		return nil
	}
	data, err := readAll(fsys, name)
	if err != nil {
		return nil
	}
	return parseMountinfo(data)
}

// parseMountinfo parses mountinfo content (see proc(5)). Malformed
// lines are skipped.
func parseMountinfo(data string) []mountEntry {
	var out []mountEntry
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		sep := -1
		for i, f := range fields {
			if f == "-" {
				sep = i
				break
			}
		}
		if sep < 6 || len(fields) < sep+3 {
			continue
		}
		e := mountEntry{
			MajorMinor: fields[2],
			Root:       unescapeMount(fields[3]),
			Mountpoint: unescapeMount(fields[4]),
			Options:    fields[5],
			FSType:     fields[sep+1],
			Source:     unescapeMount(fields[sep+2]),
			SuperOpts:  map[string]string{},
		}
		if len(fields) > sep+3 {
			for _, opt := range strings.Split(fields[sep+3], ",") {
				k, v, _ := strings.Cut(opt, "=")
				e.SuperOpts[k] = unescapeMount(v)
			}
		}
		out = append(out, e)
	}
	return out
}

// unescapeMount decodes the \ooo octal escapes the kernel uses for
// spaces, tabs, newlines and backslashes in mountinfo paths.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// findByDev returns the entry for device major:minor mm. With several
// candidates (bind mounts), a mount of the filesystem root wins, then
// the shortest mountpoint.
func findByDev(entries []mountEntry, mm string) (mountEntry, bool) {
	var best mountEntry
	found := false
	for _, e := range entries {
		if e.MajorMinor != mm {
			continue
		}
		if !found || betterDevMatch(e, best) {
			best, found = e, true
		}
	}
	return best, found
}

// betterDevMatch reports whether a is a preferable match to b for the
// same device: root mounts first, then shorter mountpoints.
func betterDevMatch(a, b mountEntry) bool {
	if (a.Root == "/") != (b.Root == "/") {
		return a.Root == "/"
	}
	return len(a.Mountpoint) < len(b.Mountpoint)
}

// findByPath returns the entry whose mountpoint is the longest prefix
// of path p (component-wise), i.e. the filesystem p lives on.
func findByPath(entries []mountEntry, p string) (mountEntry, bool) {
	var best mountEntry
	found := false
	for _, e := range entries {
		if !pathUnder(p, e.Mountpoint) {
			continue
		}
		if !found || len(e.Mountpoint) >= len(best.Mountpoint) {
			best, found = e, true
		}
	}
	return best, found
}

// pathUnder reports whether p is mp or lies beneath it, comparing whole
// path components.
func pathUnder(p, mp string) bool {
	if mp == "/" {
		return strings.HasPrefix(p, "/")
	}
	return p == mp || strings.HasPrefix(p, mp+"/")
}

// findMountpoint returns the last (top-most) entry mounted at mp.
func findMountpoint(entries []mountEntry, mp string) (mountEntry, bool) {
	var best mountEntry
	found := false
	for _, e := range entries {
		if e.Mountpoint == mp {
			best, found = e, true
		}
	}
	return best, found
}

// readOnly reports whether the mount options include "ro".
func (e mountEntry) readOnly() bool {
	for _, o := range strings.Split(e.Options, ",") {
		if o == "ro" {
			return true
		}
	}
	return false
}
