package main

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"
)

func TestParseDNSAddrs(t *testing.T) {
	got, err := parseDNSAddrs("1.1.1.1, 8.8.8.8:5353, 2606:4700:4700::1111, [2001:4860:4860::8888]:53, ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"1.1.1.1:53", "8.8.8.8:5353", "[2606:4700:4700::1111]:53", "[2001:4860:4860::8888]:53"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, err := parseDNSAddrs("not-an-ip"); err == nil {
		t.Fatal("expected error for invalid DNS entry")
	}
}

func TestCustomResolverFailover(t *testing.T) {
	// First server accepts UDP packets and silently drops them.
	blackhole, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blackhole.Close()

	// Second server answers A queries with 192.0.2.42 and empty NOERROR for AAAA.
	responder, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer responder.Close()

	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := responder.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 12 {
				continue
			}
			// Find end of question section.
			i := 12
			for i < n && buf[i] != 0 {
				i += int(buf[i]) + 1
			}
			if i+5 > n {
				continue
			}
			qend := i + 5
			qtype := uint16(buf[i+1])<<8 | uint16(buf[i+2])

			resp := make([]byte, 0, qend+16)
			resp = append(resp, buf[:qend]...)
			resp[2] = 0x81            // QR=1, RD=1
			resp[3] = 0x80            // RA=1, NOERROR
			resp[4], resp[5] = 0, 1   // QDCOUNT=1
			resp[6], resp[7] = 0, 0   // ANCOUNT=0
			resp[8], resp[9] = 0, 0   // NSCOUNT=0
			resp[10], resp[11] = 0, 0 // ARCOUNT=0
			if qtype == 1 {           // A record
				resp[7] = 1
				resp = append(resp,
					0xc0, 0x0c, // name pointer to question
					0x00, 0x01, // type A
					0x00, 0x01, // class IN
					0x00, 0x00, 0x00, 0x3c, // TTL 60
					0x00, 0x04, // RDLENGTH 4
					192, 0, 2, 42,
				)
			}
			_, _ = responder.WriteTo(resp, addr)
		}
	}()

	r := customResolver([]string{blackhole.LocalAddr().String(), responder.LocalAddr().String()})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	ips, err := r.LookupHost(ctx, "example.test")
	if err != nil {
		t.Fatalf("expected failover lookup to succeed, got error: %v", err)
	}
	if !slices.Contains(ips, "192.0.2.42") {
		t.Fatalf("expected 192.0.2.42 in %v", ips)
	}
}
