package host

import (
	"errors"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/neverbot/owl/internal/storage"
)

// ParseHwmon walks <sys>/class/hwmon and emits node_exporter-compatible
// node_hwmon_temp_celsius (plus _max / _crit when present) and
// node_hwmon_fan_rpm. Labels: chip and sensor as node_exporter, plus
// chip_name (the driver's name file) and label (tempN_label) so
// legends are readable without joins. A missing class/hwmon (no sysfs
// mounted, VM without sensors) yields nothing and no error.
func ParseHwmon(sys fs.FS, now int64) ([]storage.Sample, error) {
	entries, err := fs.ReadDir(sys, "class/hwmon")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []storage.Sample
	for _, d := range entries {
		dir := "class/hwmon/" + d.Name()
		chipName := readTrim(sys, dir+"/name")
		chip := hwmonChip(sys, dir, chipName)
		files, err := fs.ReadDir(sys, dir)
		if err != nil {
			continue
		}
		for _, fe := range files {
			n := fe.Name()
			if !strings.HasSuffix(n, "_input") {
				continue
			}
			sensor := strings.TrimSuffix(n, "_input")
			lbl := func() map[string]string {
				l := map[string]string{"job": "host", "chip": chip, "sensor": sensor, "label": sensor}
				if chipName != "" {
					l["chip_name"] = chipName
				}
				if label := readTrim(sys, dir+"/"+sensor+"_label"); label != "" {
					l["label"] = label
				}
				return l
			}
			switch {
			case strings.HasPrefix(sensor, "temp"):
				v, ok := readScaled(sys, dir+"/"+n, 1000)
				if !ok {
					continue
				}
				l := lbl()
				out = append(out, storage.Sample{Metric: "node_hwmon_temp_celsius", Labels: l, TS: now, Value: v})
				if mx, ok := readScaled(sys, dir+"/"+sensor+"_max", 1000); ok {
					out = append(out, storage.Sample{Metric: "node_hwmon_temp_max_celsius", Labels: l, TS: now, Value: mx})
				}
				if cr, ok := readScaled(sys, dir+"/"+sensor+"_crit", 1000); ok {
					out = append(out, storage.Sample{Metric: "node_hwmon_temp_crit_celsius", Labels: l, TS: now, Value: cr})
				}
			case strings.HasPrefix(sensor, "fan"):
				v, ok := readScaled(sys, dir+"/"+n, 1)
				if !ok {
					continue
				}
				out = append(out, storage.Sample{Metric: "node_hwmon_fan_rpm", Labels: lbl(), TS: now, Value: v})
			}
		}
	}
	return out, nil
}

// ParseThermal emits node_thermal_zone_temp{zone,type} in °C from
// <sys>/class/thermal/thermal_zone*. Boards such as the Raspberry Pi
// expose their SoC temperature only here.
func ParseThermal(sys fs.FS, now int64) ([]storage.Sample, error) {
	entries, err := fs.ReadDir(sys, "class/thermal")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []storage.Sample
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "thermal_zone") {
			continue
		}
		dir := "class/thermal/" + e.Name()
		v, ok := readScaled(sys, dir+"/temp", 1000)
		if !ok {
			continue
		}
		out = append(out, storage.Sample{
			Metric: "node_thermal_zone_temp",
			Labels: map[string]string{"job": "host", "zone": strings.TrimPrefix(e.Name(), "thermal_zone"), "type": readTrim(sys, dir+"/type")},
			TS:     now,
			Value:  v,
		})
	}
	return out, nil
}

// invalidChipRe matches characters node_exporter replaces in chip labels.
var invalidChipRe = regexp.MustCompile(`[^a-z0-9:_]`)

// hwmonChip reproduces node_exporter's chip label: "<parent>_<device>"
// from the real path of the hwmon's device link, sanitised; falling
// back to the driver name, then the hwmonN directory name.
func hwmonChip(sys fs.FS, dir, chipName string) string {
	if real, err := evalSymlinks(sys, dir+"/device"); err == nil {
		devType := cleanChip(path.Base(path.Dir(real)))
		devName := cleanChip(path.Base(real))
		if devType != "" && devName != "" {
			return devType + "_" + devName
		}
		if devName != "" {
			return devName
		}
	}
	if c := cleanChip(chipName); c != "" {
		return c
	}
	return cleanChip(path.Base(dir))
}

// cleanChip lowercases s and replaces characters invalid in a chip label
// with underscores.
func cleanChip(s string) string {
	return invalidChipRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "_")
}

// evalSymlinks resolves every symlink in name within fsys (sysfs uses
// relative links), returning the real fs.FS path.
func evalSymlinks(fsys fs.FS, name string) (string, error) {
	parts := strings.Split(name, "/")
	cur := ""
	hops := 0
	for len(parts) > 0 {
		next := path.Join(cur, parts[0])
		parts = parts[1:]
		fi, err := fs.Lstat(fsys, next)
		if err != nil {
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			cur = next
			continue
		}
		if hops++; hops > 40 {
			return "", errors.New("too many symlinks")
		}
		target, err := fs.ReadLink(fsys, next)
		if err != nil {
			return "", err
		}
		resolved := path.Join(cur, target)
		if strings.HasPrefix(target, "/") {
			resolved = path.Clean(strings.TrimPrefix(target, "/"))
		}
		if resolved == ".." || strings.HasPrefix(resolved, "../") {
			return "", fs.ErrInvalid
		}
		parts = append(strings.Split(resolved, "/"), parts...)
		cur = ""
	}
	return cur, nil
}

// readTrim returns the trimmed content of name, or "" if unreadable.
func readTrim(fsys fs.FS, name string) string {
	s, err := readAll(fsys, name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// readScaled parses name as a number and divides it by div. Unreadable
// (EIO from a sleeping sensor) or unparseable files report ok=false.
func readScaled(fsys fs.FS, name string, div float64) (float64, bool) {
	s := readTrim(fsys, name)
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return v / div, true
}
