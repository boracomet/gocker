package main

import "testing"

func TestRentBase(t *testing.T) {
	at := rentBase("hetzner=http://127.0.0.1:9000/v1/, vultr=http://127.0.0.1:9001,nonsense")
	for company, want := range map[string]string{"hetzner": "http://127.0.0.1:9000/v1", "vultr": "http://127.0.0.1:9001", "nonsense": "", "linode": ""} {
		if got := at(company); got != want {
			t.Errorf("%s: %q", company, got)
		}
	}
	if got := rentBase("")("hetzner"); got != "" {
		t.Errorf("without the setting: %q", got)
	}
}
