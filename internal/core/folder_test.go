package core

import "testing"

func TestClosedFolder(t *testing.T) {
	own := []string{"/home/ada/.local/share/gocker", "/srv/docker", "/opt/run/engine.sock"}
	for _, p := range []string{
		"/", "/etc", "/etc/ssh", "/ETC", "/proc/1", "/sys", "/dev/sda", "/boot", "/run/docker.sock", "/var/run", "/var", "/var/lib", "/var/lib/docker/volumes",
		"/var/spool/cron", "/usr/bin", "/root", "/home", "/home/ada", "/home/ada/.ssh", "/home/ada/.docker/run", "/home/ada/.local", "/home/ada/.local/share/gocker/keys",
		"/srv", "/srv/docker", "/srv/docker/volumes", "/opt", "/opt/run", "/private/etc", "/private/var/lib/x", "/Users", "/Users/ada", "/Users/ada/Library/Mail", "/System/Volumes/Data",
		`C:\`, `D:\`, `C:\Windows\System32`, `C:\Users\ada`, `C:\Users\ada\AppData\Local`, "/srv/../etc", "/mnt/..",
	} {
		if !ClosedFolder(p, own...) {
			t.Errorf("%s is open", p)
		}
	}
	for _, p := range []string{"/mnt/nas", "/mnt", "/media/usb/photos", "/srv/photos", "/home/ada/Photos", "/Users/ada/Movies", "/Volumes/nas", "/data", "/etcetera", "/var/mnt/disk", `D:\Photos`, `C:\Users\ada\Photos`} {
		if ClosedFolder(p, own...) {
			t.Errorf("%s is closed", p)
		}
	}
}
