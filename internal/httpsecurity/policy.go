// Package httpsecurity enforces the explicitly configured same-host HTTPS
// reverse-proxy boundary. It never infers trust from forwarding headers.
package httpsecurity

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Config has no inferred deployment values. TrustedProxies contains individual
// literal loopback IP addresses, not names, ports, networks, or proxy chains.
type Config struct {
	PublicBaseURL  string
	Transport      string
	TrustedProxies []string
}

// Policy is immutable after construction, including its private proxy set.
type Policy struct {
	origin    string
	authority string
	prefix    string
	proxies   map[netip.Addr]struct{}
}

func New(config Config) (*Policy, error) {
	if config.Transport != "trusted-proxy" {
		return nil, errors.New("HTTP transport must be explicitly trusted-proxy")
	}
	base, err := url.Parse(config.PublicBaseURL)
	if err != nil || base == nil || base.Scheme != "https" || base.Opaque != "" || base.User != nil ||
		base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || strings.Contains(config.PublicBaseURL, "#") ||
		base.RawPath != "" || strings.Contains(config.PublicBaseURL, "%") ||
		!strings.HasPrefix(config.PublicBaseURL, "https://") || base.String() != config.PublicBaseURL {
		return nil, errors.New("public base URL must be canonical HTTPS without credentials, query, fragment, or escapes")
	}
	if !canonicalAuthority(base.Host) {
		return nil, errors.New("public base URL requires a canonical authority")
	}
	if !canonicalPath(base.Path) {
		return nil, errors.New("public base URL requires an unambiguous slash-terminated path")
	}
	if len(config.TrustedProxies) == 0 {
		return nil, errors.New("at least one explicit trusted proxy is required")
	}
	proxies := make(map[netip.Addr]struct{}, len(config.TrustedProxies))
	for _, value := range config.TrustedProxies {
		address, err := netip.ParseAddr(value)
		if err != nil || address.Zone() != "" || !address.Unmap().IsLoopback() {
			return nil, errors.New("trusted proxies must be literal loopback IP addresses")
		}
		proxies[address.Unmap()] = struct{}{}
	}
	return &Policy{
		origin:    "https://" + base.Host,
		authority: base.Host,
		prefix:    strings.TrimSuffix(base.Path, "/"),
		proxies:   proxies,
	}, nil
}

func canonicalAuthority(authority string) bool {
	if authority == "" || authority != strings.ToLower(authority) {
		return false
	}
	host := authority
	port := ""
	if strings.Contains(authority, ":") {
		if strings.HasPrefix(authority, "[") && strings.HasSuffix(authority, "]") {
			host = strings.TrimSuffix(strings.TrimPrefix(authority, "["), "]")
		} else {
			var err error
			host, port, err = net.SplitHostPort(authority)
			if err != nil || port == "" {
				return false
			}
		}
		if port != "" {
			value, err := strconv.ParseUint(port, 10, 16)
			// Browsers omit HTTPS's default port in serialized Host/Origin.
			// Reject it instead of accepting a configuration that cannot match.
			if err != nil || value == 0 || value == 443 || strconv.FormatUint(value, 10) != port {
				return false
			}
		}
	}
	if address, err := netip.ParseAddr(host); err == nil {
		// Go and browser URL serializers differ for IPv4-mapped IPv6 hosts.
		if address.Zone() != "" || address.Is4In6() || address.String() != host {
			return false
		}
		canonical := host
		if address.Is6() {
			canonical = "[" + host + "]"
		}
		if port != "" {
			canonical = net.JoinHostPort(host, port)
		}
		return authority == canonical
	}
	if len(host) > 253 || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	labels := strings.Split(host, ".")
	// Browser URL parsers interpret numeric final labels as IPv4 syntax,
	// including hexadecimal/octal forms. Only canonical IP literals above
	// may use those authorities; do not reinterpret them as DNS names here.
	last := labels[len(labels)-1]
	if strings.Trim(last, "0123456789") == "" ||
		strings.HasPrefix(last, "0x") && strings.Trim(last[2:], "0123456789abcdef") == "" {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if !(char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-') {
				return false
			}
		}
	}
	canonical := host
	if port != "" {
		canonical = net.JoinHostPort(host, port)
	}
	return authority == canonical
}

func canonicalPath(path string) bool {
	if !strings.HasPrefix(path, "/") || !strings.HasSuffix(path, "/") {
		return false
	}
	if path == "/" {
		return true
	}
	for _, segment := range strings.Split(path[1:len(path)-1], "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
		for _, char := range segment {
			if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
				char >= '0' && char <= '9' || strings.ContainsRune("-._~", char)) {
				return false
			}
		}
	}
	return true
}

// ValidateListener must run before opening any mutable storage. The already
// bound address must be TCP on a literal loopback address, never a wildcard.
func (p *Policy) ValidateListener(address net.Addr) error {
	if p == nil || p.origin == "" || address == nil {
		return errors.New("HTTP deployment policy and listener are required")
	}
	if address.Network() != "tcp" && address.Network() != "tcp4" && address.Network() != "tcp6" {
		return errors.New("HTTP listener must use loopback TCP")
	}
	parsed, err := netip.ParseAddrPort(address.String())
	if err != nil || parsed.Port() == 0 || parsed.Addr().Zone() != "" || !parsed.Addr().Unmap().IsLoopback() {
		return errors.New("HTTP listener must use a literal loopback TCP address")
	}
	return nil
}

func (p *Policy) Prefix() string     { return p.prefix }
func (p *Policy) Origin() string     { return p.origin }
func (p *Policy) CookiePath() string { return p.prefix + "/api/auth/refresh" }

// CheckRequest returns only the single client address supplied by an explicitly
// trusted peer. Its errors are static and never include request information.
// Pairing and refresh POST handlers must additionally require an exact Origin.
func (p *Policy) CheckRequest(request *http.Request) (netip.Addr, error) {
	failure := errors.New("request violates HTTP deployment policy")
	if p == nil || p.origin == "" || request == nil {
		return netip.Addr{}, failure
	}
	peer, err := netip.ParseAddrPort(request.RemoteAddr)
	if err != nil || peer.Addr().Zone() != "" {
		return netip.Addr{}, failure
	}
	if _, trusted := p.proxies[peer.Addr().Unmap()]; !trusted || request.Host != p.authority {
		return netip.Addr{}, failure
	}
	for _, forbidden := range []string{"Forwarded", "X-Forwarded-Host", "X-Forwarded-Prefix"} {
		if _, present := header(request.Header, forbidden); present {
			return netip.Addr{}, failure
		}
	}
	proto, present := header(request.Header, "X-Forwarded-Proto")
	if !present || len(proto) != 1 || proto[0] != "https" {
		return netip.Addr{}, failure
	}
	forwarded, present := header(request.Header, "X-Forwarded-For")
	if !present || len(forwarded) != 1 {
		return netip.Addr{}, failure
	}
	client, err := netip.ParseAddr(forwarded[0])
	if err != nil || client.Zone() != "" {
		return netip.Addr{}, failure
	}
	origin, present := header(request.Header, "Origin")
	if present && (len(origin) != 1 || origin[0] != p.origin) {
		return netip.Addr{}, failure
	}
	site, present := header(request.Header, "Sec-Fetch-Site")
	if present && (len(site) != 1 || site[0] != "same-origin") {
		return netip.Addr{}, failure
	}
	return client.Unmap(), nil
}

// Inspect keys case-insensitively as well as values, rejecting duplicate field
// lines even when a caller supplied noncanonical header map keys.
func header(headers http.Header, name string) ([]string, bool) {
	var values []string
	present := false
	for key, entries := range headers {
		if strings.EqualFold(key, name) {
			if present {
				return nil, true
			}
			present = true
			values = entries
		}
	}
	return values, present
}
