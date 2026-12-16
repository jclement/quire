package calendar

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

// TestFeedsCannotReachPrivateAddresses: a feed URL is fetched by the
// server, so without the guard it reached quire's own loopback services,
// the cloud metadata endpoint and the LAN, and echoed what answered into
// Settings. The guard sits in the dialer, so it also covers a public name
// resolving to a private address and every redirect hop.
func TestFeedsCannotReachPrivateAddresses(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n"))
	}))
	t.Cleanup(server.Close)

	fetcher, _ := newTestFetcher(t, server.URL+secretPath)
	fetcher.Client = PublicOnlyClient() // what serve uses outside auth mode "none"
	fetcher.Refresh(context.Background())

	status, _ := fetcher.Status()
	if hits.Load() != 0 {
		t.Fatal("the fetch reached a loopback server")
	}
	if !strings.Contains(status[0].Error, "private or local address") {
		t.Errorf("status error = %q", status[0].Error)
	}
	if strings.Contains(status[0].Error, "s3cr3t") {
		t.Errorf("status error leaks the feed's secret: %q", status[0].Error)
	}
}

func TestIsPublicAddress(t *testing.T) {
	for addr, want := range map[string]bool{
		"1.1.1.1":            true,
		"2606:4700::1111":    true,
		"127.0.0.1":          false,
		"::1":                false,
		"10.0.0.5":           false,
		"172.16.4.4":         false,
		"192.168.1.10":       false,
		"169.254.169.254":    false, // cloud metadata
		"fe80::1":            false,
		"fd12:3456::1":       false, // ULA
		"0.0.0.0":            false,
		"0.1.2.3":            false,
		"::":                 false,
		"224.0.0.1":          false,
		"::ffff:127.0.0.1":   false, // v4-mapped loopback
		"::ffff:192.168.1.1": false,
	} {
		if got := IsPublicAddress(netip.MustParseAddr(addr)); got != want {
			t.Errorf("IsPublicAddress(%s) = %v, want %v", addr, got, want)
		}
	}
}
