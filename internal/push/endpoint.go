package push

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/netguard"
)

// pushHosts are the push services of the browsers we expect: Chrome,
// Edge, Samsung Internet, Brave, Opera (FCM), Firefox (Mozilla autopush),
// Safari / iOS (Apple), and legacy Edge (WNS). An endpoint must be one of
// these hosts or a subdomain. The server makes outbound POSTs to whatever
// endpoint a client registers, so an allowlist turns "an allowlisted user
// can make the server POST anywhere" (SSRF) into "can POST to a push
// service", on top of the https-only and public-IP checks.
var pushHosts = []string{
	"fcm.googleapis.com",
	"android.googleapis.com",
	"push.services.mozilla.com", // updates.push.services.mozilla.com
	"push.apple.com",            // web.push.apple.com
	"notify.windows.com",        // *.notify.windows.com
}

// MaxEndpointLen bounds a stored endpoint URL.
const MaxEndpointLen = 2048

// ValidateEndpoint checks a subscription endpoint before it is stored: an
// absolute https URL on the default port, no credentials, and a host on
// the push-service allowlist (which also rules out IP literals, localhost
// and tailnet names).
func ValidateEndpoint(raw string) error {
	if len(raw) > MaxEndpointLen {
		return errors.New("endpoint too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("endpoint: %v", err)
	}
	if u.Scheme != "https" {
		return errors.New("endpoint must be https")
	}
	if u.User != nil {
		return errors.New("endpoint must not carry credentials")
	}
	if p := u.Port(); p != "" && p != "443" {
		return errors.New("endpoint must use the default https port")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return errors.New("endpoint has no host")
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return errors.New("endpoint must not be an IP address")
	}
	for _, h := range pushHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return nil
		}
	}
	return fmt.Errorf("endpoint host %q is not a known push service", host)
}

// newHTTPClient is the client used for push service requests: public
// addresses only (netguard), no redirects (a push service never redirects,
// and a redirect would bypass the endpoint check), bounded timeouts, and no
// proxy from the environment.
func newHTTPClient() *http.Client {
	return netguard.Client(netguard.Options{Timeout: 30 * time.Second})
}

// audience is the VAPID aud claim: the endpoint's origin.
func audience(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	return u.Scheme + "://" + u.Host, nil
}
