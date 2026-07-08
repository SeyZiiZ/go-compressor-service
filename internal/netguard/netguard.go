// Package netguard provides SSRF-hardened URL validation and an HTTP client that
// refuses to connect to private, loopback, link-local or CGNAT addresses.
//
// It is used for every outbound request driven by user-supplied input:
//   - source_url downloads (job creation)
//   - webhook_url callbacks (job completion)
//
// The dial-time Control hook is the real protection: it re-checks the resolved
// IP at connect time, which defeats DNS-rebinding (a hostname that resolves to a
// public IP during validation but a private IP at dial time).
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrBlockedURL is returned when a URL is rejected by the guard.
var ErrBlockedURL = errors.New("blocked url")

// ValidatePublicURL rejects URLs that are not http(s) or that resolve to a
// non-public IP. Call it for an early, clear rejection; the SafeClient still
// re-checks at dial time.
func ValidatePublicURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: parse: %v", ErrBlockedURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: scheme %q not allowed", ErrBlockedURL, u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: empty host", ErrBlockedURL)
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("%w: dns lookup failed: %v", ErrBlockedURL, err)
	}
	for _, ip := range ips {
		if isBlockedIP(ip) {
			return fmt.Errorf("%w: host resolves to non-public ip %s", ErrBlockedURL, ip)
		}
	}
	return nil
}

// ValidateWebhookURL is like ValidatePublicURL but additionally accepts any host
// listed in allowedHosts even if it resolves to a private IP. This lets a webhook
// target a trusted internal service (e.g. the backend on a private network) while
// keeping the strict public-only guard everywhere else (source_url).
func ValidateWebhookURL(raw string, allowedHosts []string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: parse: %v", ErrBlockedURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: scheme %q not allowed", ErrBlockedURL, u.Scheme)
	}
	if hostAllowed(u.Hostname(), allowedHosts) {
		return nil
	}
	return ValidatePublicURL(raw)
}

// hostAllowed reports whether host matches one of allowedHosts (case-insensitive).
func hostAllowed(host string, allowedHosts []string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	for _, h := range allowedHosts {
		if strings.ToLower(strings.TrimSpace(h)) == host {
			return true
		}
	}
	return false
}

// isBlockedIP reports whether an IP must never be dialed from user input.
func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	// CGNAT / carrier-grade NAT: 100.64.0.0/10 (covers some cloud metadata paths).
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		return false
	}
	// IPv6 transition ranges that can embed an IPv4 address (NAT64 / 6to4 / Teredo).
	if len(ip) == net.IPv6len {
		switch {
		case ip[0] == 0x00 && ip[1] == 0x64 && ip[2] == 0xff && ip[3] == 0x9b: // 64:ff9b::/96 NAT64
			return true
		case ip[0] == 0x20 && ip[1] == 0x02: // 2002::/16 6to4
			return true
		case ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x00 && ip[3] == 0x00: // 2001::/32 Teredo
			return true
		}
	}
	return false
}

// SafeClient returns an *http.Client that blocks connections to non-public IPs
// at dial time and does NOT follow redirects (a redirect to an internal host is
// a classic SSRF bypass). timeout is the total per-request timeout.
func SafeClient(timeout time.Duration) *http.Client {
	return SafeClientForHosts(timeout, nil)
}

// SafeClientForHosts is like SafeClient but skips the private-IP block for hosts
// listed in allowedHosts (trusted internal targets). Every other host is still
// held to the public-only rule at dial time.
func SafeClientForHosts(timeout time.Duration, allowedHosts []string) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 10 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			bypass := hostAllowed(host, allowedHosts)
			if !bypass {
				if ip := net.ParseIP(host); ip != nil && isBlockedIP(ip) {
					return nil, fmt.Errorf("%w: dial to non-public ip %s", ErrBlockedURL, host)
				}
			}
			conn, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			// Re-check the actually-connected remote address (defeats DNS rebinding).
			if !bypass {
				if tcp, ok := conn.RemoteAddr().(*net.TCPAddr); ok && isBlockedIP(tcp.IP) {
					_ = conn.Close()
					return nil, fmt.Errorf("%w: connected to non-public ip %s", ErrBlockedURL, tcp.IP)
				}
			}
			return conn, nil
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse // never follow redirects
		},
	}
}
