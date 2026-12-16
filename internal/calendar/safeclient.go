// Outbound guard for feed fetching. A feed URL is whatever the owner pasted,
// and the fetch runs on the server, so without a guard "subscribe to this
// calendar" is a way to make quire request its own loopback services, the
// cloud metadata endpoint (169.254.169.254) or anything on the LAN — and
// the status line in Settings echoes back what answered.
//
// The check runs in the dialer, on the address actually being connected
// to, after DNS resolution. Checking the URL's host up front would miss a
// public name that resolves to a private address, a name that resolves
// differently by the time the connection is made, and every redirect hop.
package calendar

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// maxFeedRedirects bounds a feed's redirect chain. Providers redirect once
// or twice (http→https, a CDN); more is a loop.
const maxFeedRedirects = 5

// ErrPrivateAddress is what a feed pointing inside the network gets.
var ErrPrivateAddress = fmt.Errorf("calendar feeds must be on the public internet; this one points at a private or local address")

// PublicOnlyClient returns the HTTP client feeds are fetched with: it
// connects only to public unicast addresses, and only over http(s).
func PublicOnlyClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: refusePrivateAddress,
	}
	transport := &http.Transport{
		// No proxy: through one, the dialer would vet the proxy's address
		// rather than the feed's, and the check would mean nothing.
		Proxy:               nil,
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	return &http.Client{
		Timeout:   fetchTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxFeedRedirects {
				return fmt.Errorf("the feed redirected more than %d times", maxFeedRedirects)
			}
			if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
				return fmt.Errorf("the feed redirected to a %s: URL", req.URL.Scheme)
			}
			return nil // the dialer vets where the hop actually connects
		},
	}
}

// refusePrivateAddress is a net.Dialer Control hook: address is the
// resolved "ip:port" about to be connected to.
func refusePrivateAddress(_, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("unexpected dial address %q: %w", address, err)
	}
	if !IsPublicAddress(addrPort.Addr()) {
		return ErrPrivateAddress
	}
	return nil
}

// IsPublicAddress reports whether addr is a public unicast address: not
// loopback, private (RFC 1918, IPv6 ULA), link-local (which includes the
// cloud metadata endpoint), multicast or unspecified.
func IsPublicAddress(addr netip.Addr) bool {
	addr = addr.Unmap() // ::ffff:127.0.0.1 is 127.0.0.1
	if addr.Is4() && addr.As4()[0] == 0 {
		return false // 0.0.0.0/8 is "this network", which reaches the host itself
	}
	return addr.IsValid() &&
		!addr.IsLoopback() &&
		!addr.IsPrivate() &&
		!addr.IsLinkLocalUnicast() &&
		!addr.IsLinkLocalMulticast() &&
		!addr.IsInterfaceLocalMulticast() &&
		!addr.IsMulticast() &&
		!addr.IsUnspecified()
}

// AllowPrivateAddresses lifts the guard: feeds may be fetched from any
// address. serve does this only in auth mode "none", where the listener is
// loopback-only and anyone able to add a feed is already on the machine
// (it is how the e2e suite serves its fake provider); tests do it to fetch
// from httptest servers.
func (f *Fetcher) AllowPrivateAddresses() {
	f.Client = &http.Client{Timeout: fetchTimeout}
}
