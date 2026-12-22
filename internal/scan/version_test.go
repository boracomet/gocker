package scan

import (
	"testing"
)

func TestCompareVersions(t *testing.T) {
	for eco, rows := range map[string][][]string{ // each row from old to new
		ecoNPM: {
			{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.2.0", "1.10.0", "2.0.0"}, // from semver.org
		},
		ecoGo: {
			{"0.0.0-20190101000000-abcdefabcdef", "0.0.0-20210101000000-012345678901", "0.7.0", "0.17.0"},
			{"1.21.0-0", "1.21.0-rc.2", "1.21.0", "1.21.9", "1.21.10", "1.22.0-0"},
		},
		ecoPyPI: {
			{"1.0.dev1", "1.0a1.dev2", "1.0a1", "1.0b2", "1.0rc1", "1.0", "1.0.post1.dev1", "1.0.post1", "1.0.1", "1.1", "1.10", "2020.1", "1!0.1"},
		},
		ecoRuby: {
			{"1.0.a", "1.0.rc1", "1.0", "1.0.1.pre", "1.0.1", "1.0.10", "1.1"},
		},
		ecoComposer: {
			{"v1.0.0-alpha1", "1.0.0-beta1", "1.0.0-beta2", "1.0.0-RC1", "1.0.0", "1.0.0-p1", "v1.0.1", "1.0.10"},
		},
		ecoNuGet: {
			{"1.0.0-Alpha", "1.0.0-beta", "1.0.0", "1.0.0.1", "1.0.1"},
		},
	} {
		for _, row := range rows {
			for i, a := range row {
				for j, b := range row {
					d, ok := compareVersions(eco, a, b)
					if !ok || d < 0 != (i < j) || d > 0 != (i > j) {
						t.Errorf("%s: %s against %s gives %d, %v", eco, a, b, d, ok)
					}
				}
			}
		}
	}
	for _, c := range [][3]string{
		{ecoNPM, "1.0.0+build1", "1.0.0"}, {ecoNPM, "v1.0.0", "1.0.0"}, {ecoPyPI, "1.0", "1.0.0"}, {ecoPyPI, "1.0-1", "1.0.post1"},
		{ecoPyPI, "1.0.RC1", "1.0rc1"}, {ecoRuby, "1.0", "1"}, {ecoComposer, "v2.0", "2.0.0.0"}, {ecoNuGet, "1.0", "1.0.0.0"},
	} {
		if d, ok := compareVersions(c[0], c[1], c[2]); d != 0 || !ok {
			t.Errorf("%s: %s and %s are the same, got %d, %v", c[0], c[1], c[2], d, ok)
		}
	}
	for _, c := range [][3]string{
		{ecoNPM, "latest", "1.0.0"}, {ecoNPM, "1.0.0", ""}, {ecoPyPI, "1.0+local", "1.0"}, {ecoComposer, "dev-main", "1.0"},
		{ecoNPM, "99999999999999999999.0.0", "1.0.0"}, {ecoNPM, "1.0.0-99999999999999999999", "1.0.0-1"}, {"Debian", "1", "2"},
	} {
		if _, ok := compareVersions(c[0], c[1], c[2]); ok {
			t.Errorf("%s: %q and %q cannot be compared for certain", c[0], c[1], c[2])
		}
	}
}

// Scores from the CVSS v3.1 examples document and the calculator at first.org.
func TestCVSS(t *testing.T) {
	for v, want := range map[string]float64{
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H":          9.8,
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H":          10,
		"CVSS:3.0/AV:N/AC:L/PR:N/UI:R/S:C/C:L/I:L/A:N":          6.1,
		"CVSS:3.1/AV:N/AC:L/PR:L/UI:N/S:C/C:L/I:L/A:N":          6.4,
		"CVSS:3.1/AV:L/AC:L/PR:L/UI:N/S:U/C:H/I:H/A:H":          7.8,
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:H/E:P/RC:C": 7.5,
		"CVSS:3.1/AV:N/AC:H/PR:N/UI:N/S:U/C:H/I:N/A:N":          5.9,
		"CVSS:3.1/AV:N/AC:H/PR:N/UI:R/S:U/C:L/I:N/A:N":          3.1,
		"CVSS:3.1/AV:L/AC:L/PR:H/UI:N/S:U/C:L/I:L/A:L":          4.2,
		"CVSS:3.1/AV:P/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H":          6.8,
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:N":          0,
	} {
		if got, ok := cvssBase(v); !ok || got != want {
			t.Errorf("%s: %v, %v; want %v", v, got, ok, want)
		}
	}
	for _, v := range []string{"", "7.5", "CVSS:3.1/AV:N", "CVSS:3.1/AV:X/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", "CVSS:3.1/AV:N/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"} {
		if got, ok := cvssBase(v); ok {
			t.Errorf("%q gives %v", v, got)
		}
	}
}
