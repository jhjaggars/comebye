// Package netguard dials public addresses only. A server or CLI that
// fetches a URL someone else chose (a push endpoint, a photo for a Page)
// uses it so that the URL cannot reach loopback, the LAN, link-local
// metadata services or the tailnet, even through a name that resolves (or
// is rebound, or redirects) to one.
package netguard

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// PublicAddr reports whether ip is a globally routable unicast address,
// excluding loopback, private (RFC 1918 / ULA), link-local, CGNAT (which
// covers Tailscale's 100.64.0.0/10), and unspecified ranges.
func PublicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT, Tailscale
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("fd7a:115c:a1e0::/48"), // Tailscale ULA (also covered by IsPrivate)
}

// DialControl is a net.Dialer Control that refuses a connection to a
// non-public address. It runs after DNS resolution, on the address actually
// dialed, so it holds for every name, every redirect and every retry.
func DialControl(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("refusing to dial %q: %v", address, err)
	}
	if !PublicAddr(ap.Addr()) {
		return fmt.Errorf("refusing to dial non-public address %s", ap.Addr())
	}
	return nil
}

// Options shape a Client.
type Options struct {
	// Timeout bounds a whole request, the body included.
	Timeout time.Duration
	// MaxRedirects is how many redirects are followed; 0 follows none (the
	// redirect response itself is returned).
	MaxRedirects int
	// Allow lets a test reach its own httptest server: an address it
	// returns true for is dialed though it is not public. Never set it
	// outside a test.
	Allow func(netip.AddrPort) bool
}

// ErrScheme is a redirect to a scheme other than http or https.
var ErrScheme = errors.New("redirect to a scheme other than http or https")

// Client is an HTTP client that dials public addresses only, with no proxy
// from the environment (a proxy would dial for it) and bounded timeouts.
// Each redirect it follows is dialed through the same check.
func Client(o Options) *http.Client {
	if o.Timeout <= 0 {
		o.Timeout = 30 * time.Second
	}
	control := DialControl
	if o.Allow != nil {
		control = func(network, address string, c syscall.RawConn) error {
			if ap, err := netip.ParseAddrPort(address); err == nil && o.Allow(ap) {
				return nil
			}
			return DialControl(network, address, c)
		}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: control}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   4,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   o.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > o.MaxRedirects {
				if o.MaxRedirects == 0 {
					return http.ErrUseLastResponse
				}
				return fmt.Errorf("stopped after %d redirects", o.MaxRedirects)
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return ErrScheme
			}
			if req.URL.User != nil {
				return errors.New("redirect to a URL with credentials")
			}
			return nil
		},
	}
}
