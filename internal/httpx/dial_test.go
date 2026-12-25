package httpx

import "testing"

func TestNotHidden(t *testing.T) {
	for address, ok := range map[string]bool{
		"1.1.1.1:443": true, "127.0.0.1:80": true, "10.0.0.5:80": true, "[2606:4700::1]:443": true, "100.100.100.201:80": true,
		"169.254.169.254:80": false, "[::ffff:169.254.169.254]:80": false, "169.254.42.42:80": false, "[fe80::1%eth0]:80": false, "224.0.0.1:80": false,
		"100.100.100.200:80": false, "168.63.129.16:80": false, "[fd00:ec2::254]:80": false, "[fd20:ce::254]:80": false, "[fd00:42::42]:80": false,
	} {
		if err := NotHidden("tcp", address, nil); (err == nil) != ok {
			t.Errorf("%s: %v", address, err)
		}
	}
}
