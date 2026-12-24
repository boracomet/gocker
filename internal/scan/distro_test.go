package scan

import (
	"fmt"
	"testing"
	"time"
)

func TestSystem(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	for text, want := range map[string]string{
		"ID=debian\nVERSION_ID=\"12\"\nPRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\n": "Debian GNU/Linux 12 (bookworm) [Debian:12] false",
		"ID=debian\nVERSION_ID=\"11\"":                          "debian 11 [Debian:11] true",
		"ID=debian\nVERSION_ID=\"7\"":                           "debian 7 [Debian:7] true",
		"ID=debian\nPRETTY_NAME=\"Debian GNU/Linux forky/sid\"": "Debian GNU/Linux forky/sid [] false",
		"ID=ubuntu\nVERSION_ID=\"24.04\"":                       "ubuntu 24.04 [Ubuntu:24.04] false",
		"ID=ubuntu\nVERSION_ID=\"18.04\"":                       "ubuntu 18.04 [Ubuntu:18.04] true",
		"ID=alpine\r\nVERSION_ID=3.22.4\r\n":                    "alpine 3.22.4 [Alpine:v3.22] false",
		"ID=alpine\nVERSION_ID=3.9.6":                           "alpine 3.9.6 [Alpine:v3.9] true",
		"ID=alpine\nVERSION_ID=3.23.0_alpha20251016":            "alpine 3.23.0_alpha20251016 [] false",
		"ID=\"rocky\"\nVERSION_ID=\"9.6\"":                      "rocky 9.6 [Rocky Linux:9] false",
		"ID=\"almalinux\"\nVERSION_ID=\"10.1\"":                 "almalinux 10.1 [AlmaLinux:10] false",
		"ID=\"rhel\"\nVERSION_ID=\"9.7\"":                       "rhel 9.7 [Red Hat:enterprise_linux:9::baseos Red Hat:enterprise_linux:9::appstream] false",
		"ID=\"rhel\"\nVERSION_ID=\"10.1\"":                      "rhel 10.1 [] false",
		"ID=wolfi\nVERSION_ID=\"20230201\"\nPRETTY_NAME=Wolfi":  "Wolfi [Wolfi] false",
		"ID=fedora\nVERSION_ID=41\nSUPPORT_END=2025-12-15":      "fedora 41 [] true",
		"ID=fedora\nVERSION_ID=99\nSUPPORT_END=2027-12-15":      "fedora 99 [] false",
		"ID=debian\nVERSION_ID=\"99\"":                          "debian 99 [Debian:99] false",
		"":                                                      " [] false",
		"ID=x\nPRETTY_NAME=\"a\x1b[31mb\"":                      "a [31mb [] false",
	} {
		s := readSystem(text)
		if got := fmt.Sprint(s.name, " ", s.ecosystems(), " ", s.over(now)); got != want {
			t.Errorf("%q\n got %s\nwant %s", text, got, want)
		}
	}
	last := system{id: "debian", version: "12"}
	if last.over(time.Date(2028, 6, 30, 23, 0, 0, 0, time.UTC)) || !last.over(time.Date(2028, 7, 2, 0, 0, 0, 0, time.UTC)) {
		t.Error("the last day counts")
	}
}

func TestSystemVersions(t *testing.T) {
	for eco, rows := range map[string][][]string{ // each row from old to new
		"Debian:12": {
			{"1.0~beta1~svn1245", "1.0~beta1", "1.0", "1.0-0.1", "1.0-1", "1.0-1+b1", "1.0-1.1", "1.0-2", "1.0a-1", "1.0+dfsg-1", "1.0.1-1", "1.10-1", "1:0.1-1"},
			{"3.0.11-1~deb12u2", "3.0.11-1", "3.0.13-1~deb12u1", "3.0.17-1~deb12u2", "3.0.17-1~deb12u10"},
			{"2.36-9+deb12u7", "2.36-9+deb12u10"},
		},
		"Ubuntu:22.04": {{"3.0.2-0ubuntu1.9", "3.0.2-0ubuntu1.10", "3.0.2-0ubuntu1.18"}, {"1.1.1-1ubuntu2.1~18.04.5", "1.1.1-1ubuntu2.1"}},
		"Alpine:v3.18": {
			{"1.0_alpha", "1.0_alpha2", "1.0_beta1", "1.0_pre1", "1.0_rc1", "1.0", "1.0_git20200101", "1.0_p1", "1.0_p2", "1.0a", "1.0b", "1.0.1"},
			{"3.1.4-r1", "3.1.4-r5", "3.1.4-r10", "3.1.10-r0"},
			{"1.01", "1.02", "1.1", "1.2"}, {"9.3_p1-r3", "9.3_p2-r0"}, {"20230506-r0", "20240226-r0"},
		},
		"Wolfi": {{"2.38-r5", "2.38-r10", "2.39-r0"}},
		"Rocky Linux:9": {
			{"3.0.7-24.el9", "1:3.0.1-1.el9", "1:3.0.7-6.el9_2", "1:3.0.7-24.el9", "1:3.0.7-24.el9_3.1", "1:3.2.2-6.el9_5"},
			{"1.0~rc1-1", "1.0~rc2-1", "1.0-1", "1.0^git1-1", "1.0^git2-1", "1.0.1-1"}, {"1.0a-1", "1.0.1-1"}, {"2.34-83.el9_3.7", "2.34-100.el9"},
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
	if d, _ := compareVersions("Debian:12", "0:1.0-0", "1.0"); d != 0 {
		t.Error("an epoch or revision of 0 is the same as none")
	}
}
