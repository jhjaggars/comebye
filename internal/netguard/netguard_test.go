package netguard

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestPublicAddr(t *testing.T) {
	for a, ok := range map[string]bool{
		"142.250.80.10": true, "2a00:1450:4001::1": true,
		"127.0.0.1": false, "10.1.2.3": false, "192.168.1.1": false, "172.16.0.1": false,
		"169.254.169.254": false, "100.100.100.100": false, "100.64.0.1": false, "100.127.70.128": false, "0.0.0.0": false,
		"::1": false, "fe80::1": false, "fd7a:115c:a1e0::1": false, "::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false,
	} {
		if got := PublicAddr(netip.MustParseAddr(a)); got != ok {
			t.Errorf("PublicAddr(%s) = %v, want %v", a, got, ok)
		}
	}
	for _, a := range []string{"127.0.0.1:443", "[::1]:443", "10.0.0.1:80", "192.168.1.1:80", "169.254.169.254:80", "100.64.0.1:443", "100.127.70.128:8741"} {
		if err := DialControl("tcp", a, nil); err == nil {
			t.Errorf("DialControl(%s) allowed a non-public address", a)
		}
	}
	if err := DialControl("tcp", "142.250.80.10:443", nil); err != nil {
		t.Errorf("dialer refused a public address: %v", err)
	}
}

// The client refuses every non-public address when it dials, including the
// test's own loopback server.
func TestClientRefusesPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("hi")) }))
	defer srv.Close()
	c := Client(Options{Timeout: 5 * time.Second, MaxRedirects: 3})
	for _, u := range []string{srv.URL, "http://[::1]:1/", "http://10.0.0.1/", "http://192.168.1.1/", "http://169.254.169.254/", "http://100.64.0.1/"} {
		resp, err := c.Get(u)
		if err == nil {
			resp.Body.Close()
			t.Errorf("GET %s: reached it", u)
			continue
		}
		if !strings.Contains(err.Error(), "non-public") {
			t.Errorf("GET %s: %v, want a non-public refusal", u, err)
		}
	}
}

// A redirect is dialed through the same check: a server the test allows
// redirects to private addresses, and each is refused.
func TestClientRechecksRedirects(t *testing.T) {
	var target string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			_, _ = w.Write([]byte("fine"))
			return
		}
		http.Redirect(w, r, target, http.StatusFound)
	}))
	defer srv.Close()
	self := netip.MustParseAddrPort(strings.TrimPrefix(srv.URL, "http://"))
	c := Client(Options{Timeout: 5 * time.Second, MaxRedirects: 3, Allow: func(ap netip.AddrPort) bool { return ap == self }})
	target = srv.URL + "/ok"
	resp, err := c.Get(srv.URL + "/go")
	if err != nil {
		t.Fatalf("redirect to the allowed server: %v", err)
	}
	resp.Body.Close()
	for _, to := range []string{"http://127.0.0.2:" + strings.Split(srv.URL, ":")[2] + "/", "http://[::1]:80/", "http://10.0.0.1/", "http://192.168.0.1/", "http://169.254.169.254/latest/", "http://100.64.0.1/", "file:///etc/passwd"} {
		target = to
		resp, err := c.Get(srv.URL + "/go")
		if err == nil {
			resp.Body.Close()
			t.Errorf("redirect to %s: followed", to)
		}
	}
}

func TestClientNoRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	self := netip.MustParseAddrPort(strings.TrimPrefix(srv.URL, "http://"))
	c := Client(Options{Allow: func(ap netip.AddrPort) bool { return ap == self }})
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("status %d, want the 302 itself", resp.StatusCode)
	}
}
