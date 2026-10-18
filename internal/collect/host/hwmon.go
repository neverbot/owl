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
		if chipName == "" {
			// Legacy drivers keep name under the device directory.
			chipName = readTrim(sys, dir+"/device/name")
		}
		chip := hwmonChip(sys, dir, chipName)
		seen := map[string]bool{}
		// Legacy drivers expose their sensors under dir/device, as
		// node_exporter's hwmonUpdate also reads.
		for _, sub := range []string{dir, dir + "/device"} {
			files, err := fs.ReadDir(sys, sub)
			if err != nil {
				continue
			}
			for _, fe := range files {
				n := fe.Name()
				if !strings.HasSuffix(n, "_input") {
					continue
				}
				sensor := strings.TrimSuffix(n, "_input")
				if seen[sensor] {
					continue
				}
				// First wins: dir/ takes precedence over dir/device/. This is
				// deliberate and differs from node_exporter (device/ wins
				// there); duplicates are rare in practice. A sensor is marked
				// seen only once it emitted, so an unreadable dir/ copy falls
				// through to the device/ one.
				before := len(out)
				out = appendSensor(out, sys, sub, sensor, chip, chipName, now)
				if len(out) > before {
					seen[sensor] = true
				}
			}
		}
	}
	return out, nil
}

// appendSensor reads one sensor (temp or fan) from dir, resolving its
// label, max and crit files from that same directory, and appends the
// resulting samples to out. Other sensor kinds are ignored.
func appendSensor(out []storage.Sample, sys fs.FS, dir, sensor, chip, chipName string, now int64) []storage.Sample {
	switch {
	case strings.HasPrefix(sensor, "temp"):
		v, ok := readScaled(sys, dir+"/"+sensor+"_input", 1000)
		if !ok {
			return out
		}
		out = append(out, storage.Sample{Metric: "node_hwmon_temp_celsius", Labels: sensorLabels(sys, dir, sensor, chip, chipName), TS: now, Value: v})
		if mx, ok := readScaled(sys, dir+"/"+sensor+"_max", 1000); ok {
			out = append(out, storage.Sample{Metric: "node_hwmon_temp_max_celsius", Labels: sensorLabels(sys, dir, sensor, chip, chipName), TS: now, Value: mx})
		}
		if cr, ok := readScaled(sys, dir+"/"+sensor+"_crit", 1000); ok {
			out = append(out, storage.Sample{Metric: "node_hwmon_temp_crit_celsius", Labels: sensorLabels(sys, dir, sensor, chip, chipName), TS: now, Value: cr})
		}
	case strings.HasPrefix(sensor, "fan"):
		v, ok := readScaled(sys, dir+"/"+sensor+"_input", 1)
		if !ok {
			return out
		}
		out = append(out, storage.Sample{Metric: "node_hwmon_fan_rpm", Labels: sensorLabels(sys, dir, sensor, chip, chipName), TS: now, Value: v})
	}
	return out
}

// sensorLabels builds a fresh label map for one sensor sample. The label
// falls back to the sensor name when there is no <sensor>_label file.
func sensorLabels(sys fs.FS, dir, sensor, chip, chipName string) map[string]string {
	l := map[string]string{"job": "host", "chip": chip, "sensor": sensor, "label": sensor}
	if chipName != "" {
		l["chip_name"] = chipName
	}
	if label := readTrim(sys, dir+"/"+sensor+"_label"); label != "" {
		l["label"] = label
	}
	return l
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

// cleanChip mirrors node_exporter's cleanMetricName: lowercase, invalid
// characters become underscores, leading/trailing underscores are trimmed.
func cleanChip(s string) string {
	return strings.Trim(invalidChipRe.ReplaceAllLiteralString(strings.ToLower(s), "_"), "_")
}

// maxSymlinkHops bounds symlink resolution, like Linux MAXSYMLINKS.
const maxSymlinkHops = 40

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
		if hops++; hops > maxSymlinkHops {
			return "", errors.New("too many symlinks")
		}
		target, err := fs.ReadLink(fsys, next)
		if err != nil {
			return "", err
		}
		// Real sysfs uses relative links; an absolute target is re-rooted at
		// the start of fsys rather than the host root.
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
