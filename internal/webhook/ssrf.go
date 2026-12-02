package webhook

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// SSRFValidator prevents Server-Side Request Forgery in webhook URLs.
type SSRFValidator struct {
	allowedSchemes []string
	blockedHosts   []string
	privateRanges  []net.IPNet
	client         *http.Client
}

// NewSSRFValidator creates a validator that blocks internal/private IPs.
func NewSSRFValidator() *SSRFValidator {
	v := &SSRFValidator{
		allowedSchemes: []string{"https"},
		blockedHosts:   []string{"localhost", "127.0.0.1", "0.0.0.0", "::1", "metadata.google.internal", "169.254.169.254"},
		client: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return fmt.Errorf("redirects not allowed for SSRF protection")
			},
		},
	}

	privateCIDRs := []string{
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"0.0.0.0/8",
		"::1/128",
		"fc00::/7",
		"fe80::/10",
	}
	for _, cidr := range privateCIDRs {
		_, network, _ := net.ParseCIDR(cidr)
		if network != nil {
			v.privateRanges = append(v.privateRanges, *network)
		}
	}

	return v
}

func normalizeURL(rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	rawURL = strings.ReplaceAll(rawURL, "\t", "")
	rawURL = strings.ReplaceAll(rawURL, "\r", "")
	rawURL = strings.ReplaceAll(rawURL, "\n", "")
	rawURL = strings.ReplaceAll(rawURL, "\x00", "")
	if rawURL == "" {
		return "", fmt.Errorf("empty URL")
	}
	if strings.Contains(rawURL, "\\") {
		return "", fmt.Errorf("URL contains invalid backslash")
	}
	return rawURL, nil
}

func normalizeIP(ip net.IP) net.IP {
	if ip4 := ip.To4(); ip4 != nil {
		return ip4
	}
	return ip
}

func (v *SSRFValidator) isBlockedHost(host string) error {
	lower := strings.ToLower(host)
	for _, blocked := range v.blockedHosts {
		if lower == blocked {
			return fmt.Errorf("host %q is blocked", host)
		}
	}
	if ip := net.ParseIP(lower); ip != nil {
		normalized := normalizeIP(ip)
		for _, blocked := range v.blockedHosts {
			if blockedIP := net.ParseIP(blocked); blockedIP != nil {
				if normalized.Equal(normalizeIP(blockedIP)) {
					return fmt.Errorf("IP %s is blocked", ip.String())
				}
			}
		}
		if v.isPrivateIP(ip) {
			return fmt.Errorf("IP %s is in a private/reserved range", ip.String())
		}
	}
	return nil
}

// ValidateURL checks if a URL is safe to fetch (not SSRF).
func (v *SSRFValidator) ValidateURL(rawURL string) error {
	clean, err := normalizeURL(rawURL)
	if err != nil {
		return err
	}

	parsed, err := url.Parse(clean)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}

	scheme := strings.ToLower(parsed.Scheme)
	allowed := false
	for _, s := range v.allowedSchemes {
		if scheme == s {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("scheme %q not allowed (only HTTPS)", scheme)
	}

	host := parsed.Hostname()
	if host == "" {
		return fmt.Errorf("URL has no host")
	}

	if err := v.isBlockedHost(host); err != nil {
		return err
	}

	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("DNS resolution failed for %q: %w", host, err)
	}

	for _, ip := range ips {
		if v.isPrivateIP(ip) {
			return fmt.Errorf("IP %s is in a private/reserved range", ip.String())
		}
		normalized := normalizeIP(ip)
		for _, blocked := range v.blockedHosts {
			if blockedIP := net.ParseIP(blocked); blockedIP != nil {
				if normalized.Equal(normalizeIP(blockedIP)) {
					return fmt.Errorf("resolved IP %s is blocked", ip.String())
				}
			}
		}
	}

	return nil
}

// isPrivateIP checks if an IP is in a private/reserved range.
func (v *SSRFValidator) isPrivateIP(ip net.IP) bool {
	ip = normalizeIP(ip)
	for _, network := range v.privateRanges {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// checkIP is the single authoritative "may we connect to this IP?" decision.
// It rejects private/reserved ranges and the explicit blocked addresses, and is
// used by both URL validation and the delivery dialer's connect-time guard.
func (v *SSRFValidator) checkIP(ip net.IP) error {
	if ip == nil {
		return fmt.Errorf("refusing to connect: unparseable address")
	}
	normalized := normalizeIP(ip)
	for _, blocked := range v.blockedHosts {
		if blockedIP := net.ParseIP(blocked); blockedIP != nil {
			if normalized.Equal(normalizeIP(blockedIP)) {
				return fmt.Errorf("IP %s is blocked", ip.String())
			}
		}
	}
	if v.isPrivateIP(ip) {
		return fmt.Errorf("IP %s is in a private/reserved range", ip.String())
	}
	// Unspecified/multicast are never valid webhook destinations and can be
	// used to reach local services through aliasing (e.g. 0.0.0.0).
	if normalized.IsUnspecified() || normalized.IsMulticast() {
		return fmt.Errorf("IP %s is unspecified or multicast", ip.String())
	}
	return nil
}

// ipResolver resolves a hostname to IPs. *net.Resolver satisfies it; tests
// inject a fake to simulate DNS rebinding.
type ipResolver interface {
	LookupIP(ctx context.Context, network, host string) ([]net.IP, error)
}

// safeDialer dials webhook endpoints with a connect-time SSRF guard.
//
// ValidateEndpoint only checks the addresses returned by the resolver at
// registration/first-delivery time; the HTTP client resolves again when it
// dials, so a DNS-rebinding hostname could pass validation and then resolve to
// 169.254.169.254. This dialer closes that window twice:
//
//  1. it resolves the host itself and refuses any private/reserved answer, then
//     dials the literal IP (pinning the resolution, no second lookup), and
//  2. net.Dialer.Control re-checks the address the kernel is about to connect
//     to, which is the last point before the socket is created.
type safeDialer struct {
	validator *SSRFValidator
	resolver  ipResolver
	dialer    *net.Dialer
}

// newSafeDialer builds a dialer. A nil resolver falls back to net.DefaultResolver.
func newSafeDialer(v *SSRFValidator, resolver ipResolver) *safeDialer {
	if v == nil {
		v = NewSSRFValidator()
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	d := &safeDialer{validator: v, resolver: resolver}
	d.dialer = &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		// Control runs after DNS resolution, immediately before connect(), with
		// the concrete ip:port about to be dialed. This is the TOCTOU-proof
		// check: a rebinding hostname cannot swap the address past it.
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("webhook dial: refusing unparseable address %q", address)
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("webhook dial: refusing unresolved address %q", address)
			}
			if err := d.validator.checkIP(ip); err != nil {
				return fmt.Errorf("webhook dial to %s refused: %w", address, err)
			}
			return nil
		},
	}
	return d
}

// DialContext resolves, validates every resolved address, then dials the
// validated literal IP so the connection cannot be redirected by a second DNS
// answer.
func (d *safeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("webhook dial: invalid address %q: %w", address, err)
	}

	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		ips, err = d.resolver.LookupIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("webhook dial: resolve %q: %w", host, err)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("webhook dial: %q resolved to no addresses", host)
	}
	for _, ip := range ips {
		if err := d.validator.checkIP(ip); err != nil {
			return nil, fmt.Errorf("webhook dial to %q refused: %w", host, err)
		}
	}

	// Dial the validated address literally: no further resolution happens, and
	// Control re-validates the same IP as a defence in depth.
	target := net.JoinHostPort(ips[0].String(), port)
	return d.dialer.DialContext(ctx, network, target)
}

// newSafeTransport returns the delivery transport used for outbound webhooks.
// It pairs the connect-time guarded dialer with sane TLS/timeout settings.
func newSafeTransport(v *SSRFValidator, resolver ipResolver) *http.Transport {
	return &http.Transport{
		DialContext:           newSafeDialer(v, resolver).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       30 * time.Second,
	}
}

// ValidateEndpoint validates a webhook endpoint URL.
func (e *Engine) ValidateEndpoint(ctx context.Context, rawURL string) error {
	if e.validator == nil {
		return nil
	}
	return e.validator.ValidateURL(rawURL)
}
