package server

import (
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/davidsarkany/dfs/internal/throttle"
)

// clientAddress returns the IP address that a request comes from. If that is a
// trusted proxy, it is what the proxy says. It is the zero Addr if the address of
// the connection is unknown.
//
// Every proxy adds the address it has seen to the end of X-Forwarded-For, and the
// client can have sent anything before that. So this goes back from the end, only
// as long as somebody trusted has added the entry.
func clientAddress(r *http.Request, trusted []netip.Prefix) netip.Addr {
	address := connectionAddress(r)
	entries := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for _, entry := range slices.Backward(entries) {
		if !isTrusted(address, trusted) {
			break
		}
		next, ok := parseAddress(entry)
		if !ok {
			break // the header is missing, or the proxy does not know the address
		}
		address = next
	}
	return address
}

func isTrusted(address netip.Addr, trusted []netip.Prefix) bool {
	return slices.ContainsFunc(trusted, func(p netip.Prefix) bool { return p.Contains(address) })
}

// connectionAddress is where the connection comes from: the client or a proxy.
func connectionAddress(r *http.Request) netip.Addr {
	address, _ := parseAddress(r.RemoteAddr)
	return address
}

// parseAddress reads an IP address, with or without a port. Some proxies add one.
func parseAddress(text string) (netip.Addr, bool) {
	text = strings.TrimSpace(text)
	address, err := netip.ParseAddr(text)
	if err != nil && strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
		address, err = netip.ParseAddr(text[1 : len(text)-1])
	}
	if err != nil {
		var withPort netip.AddrPort
		withPort, err = netip.ParseAddrPort(text)
		address = withPort.Addr()
	}
	return address.Unmap().WithZone(""), err == nil
}

// untrustedProxy remembers whether a source that is not trusted has sent forwarded
// addresses. Usually that is the proxy, and DFS_TRUSTED_PROXIES is not set.
type untrustedProxy struct {
	mu       sync.Mutex
	lastSeen time.Time // any such source
	loggedAt time.Time

	// The last one whose address may be shown to Admins.
	address     netip.Addr
	addressSeen time.Time
}

const (
	proxyWarningLifetime = 24 * time.Hour
	proxyWarningInterval = time.Hour // in the log
)

// checkProxy warns if r has a forwarded address that is not used.
func (s *Server) checkProxy(r *http.Request) {
	source := connectionAddress(r)
	if strings.Join(r.Header.Values("X-Forwarded-For"), "") == "" || isTrusted(source, s.cfg.TrustedProxies) {
		return
	}
	// Anybody can send this header. A source with a public address can be a Recipient.
	isLocal := source.IsPrivate() || source.IsLoopback() || source.IsLinkLocalUnicast()
	now := s.cfg.Now()

	p := &s.untrustedProxy
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastSeen = now
	if isLocal {
		p.address, p.addressSeen = source, now
	}
	if !p.loggedAt.IsZero() && now.Sub(p.loggedAt) < proxyWarningInterval {
		return
	}
	p.loggedAt = now
	log := s.cfg.Log
	if s.cfg.LogRecipientIP {
		log = log.With("source", source)
	}
	log.Warn("a forwarded address is not used, because its source is not trusted; if that is your proxy, add its address to DFS_TRUSTED_PROXIES; Admins see it on their pages, unless it is public")
}

// proxyWarning returns what to tell Admins about an untrusted proxy, or nothing.
func (s *Server) proxyWarning(lang string) string {
	p := &s.untrustedProxy
	p.mu.Lock()
	defer p.mu.Unlock()
	isRecent := func(seen time.Time) bool {
		return !seen.IsZero() && s.cfg.Now().Sub(seen) < proxyWarningLifetime
	}
	if isRecent(p.addressSeen) {
		return text(lang, "untrusted-proxy", p.address)
	} else if isRecent(p.lastSeen) {
		return text(lang, "untrusted-source")
	}
	return ""
}

// addressGroup is what counts as one address. A provider usually gives each
// customer at least a /64 of IPv6 addresses, all of which they can use.
func addressGroup(address netip.Addr) netip.Prefix {
	bits := address.BitLen()
	if address.Is6() {
		bits = 64
	}
	group, _ := address.Prefix(bits) // fails only for the zero Addr
	return group
}

// failureKey is under what the failures of a request at a target count. An empty target stands
// for the only one.
func (s *Server) failureKey(r *http.Request, target string) throttle.Key {
	return throttle.NewKey(addressGroup(clientAddress(r, s.cfg.TrustedProxies)), target)
}
