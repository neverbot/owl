package host

import (
	"io/fs"
	"testing"
	"testing/fstest"
)

// link builds a MapFS symlink entry pointing at target.
func link(target string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte(target), Mode: fs.ModeSymlink}
}

// file builds a MapFS regular file with the given content.
func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

// makeSys returns a fake /sys tree with a k10temp chip, a virtual acpitz
// chip, a thermal zone and a cooling device.
func makeSys() fstest.MapFS {
	const k10 = "devices/pci0000:00/0000:00:18.3/hwmon/hwmon0"
	const virt = "devices/virtual/hwmon/hwmon1"
	return fstest.MapFS{
		"class/hwmon/hwmon0":                           link("../../" + k10),
		k10 + "/device":                                link("../../../0000:00:18.3"),
		"devices/pci0000:00/0000:00:18.3/vendor":       file("0x1022\n"),
		k10 + "/name":                                  file("k10temp\n"),
		k10 + "/temp1_input":                           file("45500\n"),
		k10 + "/temp1_label":                           file("Tctl\n"),
		k10 + "/temp1_max":                             file("70000\n"),
		k10 + "/temp1_crit":                            file("100000\n"),
		k10 + "/fan1_input":                            file("1200\n"),
		"class/hwmon/hwmon1":                           link("../../" + virt),
		virt + "/name":                                 file("acpitz\n"),
		virt + "/temp1_input":                          file("27800\n"),
		virt + "/temp2_input":                          file("garbage\n"),
		"class/thermal/thermal_zone0":                  link("../../devices/virtual/thermal/thermal_zone0"),
		"devices/virtual/thermal/thermal_zone0/type":   file("cpu-thermal\n"),
		"devices/virtual/thermal/thermal_zone0/temp":   file("51234\n"),
		"class/thermal/cooling_device0":                link("../../devices/virtual/thermal/cooling_device0"),
		"devices/virtual/thermal/cooling_device0/type": file("Processor\n"),
	}
}

func TestParseHwmonTemperatures(t *testing.T) {
	got, err := ParseHwmon(makeSys(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Errorf("samples = %d, want 5", len(got))
	}
	find := func(metric, chip, sensor string) (float64, map[string]string, bool) {
		for _, s := range got {
			if s.Metric == metric && s.Labels["chip"] == chip && s.Labels["sensor"] == sensor {
				return s.Value, s.Labels, true
			}
		}
		return 0, nil, false
	}
	v, lbl, ok := find("node_hwmon_temp_celsius", "pci0000:00_0000:00:18_3", "temp1")
	if !ok || v != 45.5 || lbl["chip_name"] != "k10temp" || lbl["label"] != "Tctl" {
		t.Errorf("k10temp temp1 = %v %v %v", v, lbl, ok)
	}
	if v, _, ok := find("node_hwmon_temp_max_celsius", "pci0000:00_0000:00:18_3", "temp1"); !ok || v != 70 {
		t.Errorf("max = %v %v", v, ok)
	}
	if v, _, ok := find("node_hwmon_temp_crit_celsius", "pci0000:00_0000:00:18_3", "temp1"); !ok || v != 100 {
		t.Errorf("crit = %v %v", v, ok)
	}
	if v, _, ok := find("node_hwmon_fan_rpm", "pci0000:00_0000:00:18_3", "fan1"); !ok || v != 1200 {
		t.Errorf("fan = %v %v", v, ok)
	}
	// No device link: chip falls back to the name file.
	// No tempN_label: label falls back to the sensor name so legends
	// of unlabelled sensors on the same chip stay distinct.
	if v, lbl, ok := find("node_hwmon_temp_celsius", "acpitz", "temp1"); !ok || v != 27.8 || lbl["label"] != "temp1" {
		t.Errorf("acpitz = %v %v %v", v, lbl, ok)
	}
	if _, _, ok := find("node_hwmon_temp_celsius", "acpitz", "temp2"); ok {
		t.Error("unparseable sensor must be skipped")
	}
}

func TestParseHwmonMissingDirIsSilent(t *testing.T) {
	got, err := ParseHwmon(fstest.MapFS{}, 1000)
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want nothing, nil", got, err)
	}
}

func TestParseThermal(t *testing.T) {
	got, err := ParseThermal(makeSys(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("samples = %d, want 1 (cooling devices ignored)", len(got))
	}
	s := got[0]
	if s.Metric != "node_thermal_zone_temp" || s.Value != 51.234 || s.Labels["zone"] != "0" || s.Labels["type"] != "cpu-thermal" {
		t.Errorf("sample = %+v", s)
	}
}

func TestParseThermalMissingDirIsSilent(t *testing.T) {
	got, err := ParseThermal(fstest.MapFS{}, 1000)
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestParseHwmonLegacyDeviceDir(t *testing.T) {
	sys := fstest.MapFS{
		"class/hwmon/hwmon0":                          link("../../devices/platform/legacy/hwmon/hwmon0"),
		"devices/platform/legacy/hwmon/hwmon0":        &fstest.MapFile{Mode: fs.ModeDir},
		"devices/platform/legacy/hwmon/hwmon0/device": link("../../../legacy"),
		"devices/platform/legacy/name":                file("legacychip\n"),
		"devices/platform/legacy/temp1_input":         file("30000\n"),
		"devices/platform/legacy/temp1_label":         file("Board\n"),
		"devices/platform/legacy/temp1_max":           file("80000\n"),
	}
	got, err := ParseHwmon(sys, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("samples = %d (%v), want 2", len(got), got)
	}
	for _, s := range got {
		if s.Labels["chip"] != "platform_legacy" || s.Labels["chip_name"] != "legacychip" || s.Labels["label"] != "Board" {
			t.Errorf("labels = %v", s.Labels)
		}
	}
}

func TestParseHwmonFallsBackToDirName(t *testing.T) {
	sys := fstest.MapFS{
		"class/hwmon/hwmon7/temp1_input": file("1000\n"),
	}
	got, err := ParseHwmon(sys, 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	if got[0].Labels["chip"] != "hwmon7" {
		t.Errorf("chip = %q, want hwmon7", got[0].Labels["chip"])
	}
	if _, ok := got[0].Labels["chip_name"]; ok {
		t.Error("chip_name must be absent without a name file")
	}
}

func TestParseHwmonOptionalFilesAbsent(t *testing.T) {
	sys := fstest.MapFS{
		"class/hwmon/hwmon0/name":        file("x\n"),
		"class/hwmon/hwmon0/temp1_input": file("-5000\n"),
		"class/hwmon/hwmon0/temp3_label": file("orphan\n"),
		"class/hwmon/hwmon0/fan1_input":  file("0\n"),
	}
	got, err := ParseHwmon(sys, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("samples = %d (%v), want 2 (temp1 + fan1)", len(got), got)
	}
	for _, s := range got {
		switch s.Metric {
		case "node_hwmon_temp_celsius":
			if s.Value != -5 {
				t.Errorf("negative temp = %v, want -5", s.Value)
			}
		case "node_hwmon_fan_rpm":
			if s.Value != 0 {
				t.Errorf("fan = %v, want 0", s.Value)
			}
		default:
			t.Errorf("unexpected metric %s", s.Metric)
		}
	}
}

func TestParseHwmonSamplesDoNotShareLabels(t *testing.T) {
	got, err := ParseHwmon(makeSys(), 1)
	if err != nil {
		t.Fatal(err)
	}
	var a, b map[string]string
	for _, s := range got {
		switch s.Metric {
		case "node_hwmon_temp_celsius":
			if s.Labels["sensor"] == "temp1" && s.Labels["chip_name"] == "k10temp" {
				a = s.Labels
			}
		case "node_hwmon_temp_max_celsius":
			b = s.Labels
		}
	}
	if a == nil || b == nil {
		t.Fatal("missing samples")
	}
	a["x"] = "y"
	if _, ok := b["x"]; ok {
		t.Error("samples share one label map")
	}
}

func TestEvalSymlinksLoop(t *testing.T) {
	sys := fstest.MapFS{"a": link("b"), "b": link("a")}
	if _, err := evalSymlinks(sys, "a"); err == nil {
		t.Error("symlink loop must return an error")
	}
}

func TestCleanChipTrimsUnderscores(t *testing.T) {
	if got := cleanChip(" /Foo Bar/ "); got != "foo_bar" {
		t.Errorf("cleanChip = %q, want foo_bar", got)
	}
}

func TestParseHwmonDirWinsOverDevice(t *testing.T) {
	sys := fstest.MapFS{
		"class/hwmon/hwmon0/name":               file("x\n"),
		"class/hwmon/hwmon0/temp1_input":        file("10000\n"),
		"class/hwmon/hwmon0/device/temp1_input": file("20000\n"),
	}
	got, err := ParseHwmon(sys, 1)
	if err != nil || len(got) != 1 || got[0].Value != 10 {
		t.Fatalf("got %v, %v; want one sample of 10", got, err)
	}
}

func TestParseHwmonUnreadableDirFallsBackToDevice(t *testing.T) {
	sys := fstest.MapFS{
		"class/hwmon/hwmon0/name":               file("x\n"),
		"class/hwmon/hwmon0/temp1_input":        file("garbage\n"),
		"class/hwmon/hwmon0/device/temp1_input": file("20000\n"),
	}
	got, err := ParseHwmon(sys, 1)
	if err != nil || len(got) != 1 || got[0].Value != 20 {
		t.Fatalf("got %v, %v; want one sample of 20", got, err)
	}
}

func TestParseHwmonRootEscapingLinkIsSkipped(t *testing.T) {
	sys := fstest.MapFS{
		"class/hwmon/hwmon0/name":        file("x\n"),
		"class/hwmon/hwmon0/temp1_input": file("1000\n"),
		"class/hwmon/hwmon0/device":      link("../../../../y"),
	}
	got, err := ParseHwmon(sys, 1)
	if err != nil || len(got) != 1 || got[0].Labels["chip"] != "x" {
		t.Fatalf("got %v, %v; want chip fallback to name", got, err)
	}
	if _, err := evalSymlinks(sys, "class/hwmon/hwmon0/device"); err == nil {
		t.Error("root-escaping link must return an error")
	}
}
