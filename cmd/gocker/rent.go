package main

import "strings"

// rentBase reads where the APIs of companies answer in a trial: "hetzner=http://127.0.0.1:9000,vultr=http://127.0.0.1:9001".
func rentBase(list string) func(company string) string {
	at := map[string]string{}
	for one := range strings.SplitSeq(list, ",") {
		if company, address, ok := strings.Cut(strings.TrimSpace(one), "="); ok {
			at[company] = strings.TrimRight(address, "/")
		}
	}
	return func(company string) string { return at[company] }
}
