package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/lasseh/taillight/internal/config"
)

// clientIPMiddleware selects how the real client IP is resolved into the
// request context (read downstream via middleware.GetClientIP). When
// cfg.RealIPHeader is set, the proxy-supplied header is trusted; otherwise the
// TCP peer is used so that a directly-exposed deployment cannot be spoofed via
// forwarded headers. Replaces the deprecated, spoofable middleware.RealIP.
//
// When cfg.TrustedProxies or cfg.TrustedProxyHosts is also set, the header is
// honored only for requests whose raw TCP peer falls inside one of the listed
// CIDRs or is one of the named hosts; any other peer
// resolves to its own address, so a client that reaches the API without going
// through the proxy cannot forge its IP. Empty keeps the previous behavior
// (header trusted from any peer).
func clientIPMiddleware(cfg config.Config, logger *slog.Logger) func(http.Handler) http.Handler {
	if cfg.RealIPHeader == "" {
		return middleware.ClientIPFromRemoteAddr
	}
	fromHeader := middleware.ClientIPFromHeader(cfg.RealIPHeader)
	if len(cfg.TrustedProxies) == 0 && len(cfg.TrustedProxyHosts) == 0 {
		return fromHeader
	}
	hosts := &proxyHosts{names: cfg.TrustedProxyHosts, lookup: net.DefaultResolver.LookupNetIP}
	if len(hosts.names) > 0 {
		go hosts.refreshLoop(logger)
	}
	return func(next http.Handler) http.Handler {
		trusted := fromHeader(next)
		untrusted := middleware.ClientIPFromRemoteAddr(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if peerIsTrustedProxy(r.RemoteAddr, cfg.TrustedProxies, hosts) {
				trusted.ServeHTTP(w, r)
				return
			}
			untrusted.ServeHTTP(w, r)
		})
	}
}

// peerIsTrustedProxy reports whether the raw TCP peer (a host:port RemoteAddr)
// falls inside one of the trusted proxy CIDRs or is one of the trusted hosts. An
// unparseable peer is untrusted, failing closed to peer-based resolution.
func peerIsTrustedProxy(remoteAddr string, proxies []netip.Prefix, hosts *proxyHosts) bool {
	ap, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return false
	}
	// Fold v4-mapped v6 to plain v4 and drop any zone so a dual-stack peer
	// (::ffff:172.18.0.5) matches an IPv4 CIDR (172.18.0.0/16).
	addr := ap.Addr().Unmap().WithZone("")
	for _, p := range proxies {
		if p.Contains(addr) {
			return true
		}
	}
	current := hosts.addrs.Load()
	return current != nil && slices.Contains(*current, addr)
}

// proxyHostsInterval is how often the names of trusted proxies are looked up.
// A container can start after the API, or come back with another address.
const proxyHostsInterval = 10 * time.Second

// proxyHosts holds the addresses that the trusted proxies given by name have
// now. A name that does not resolve is trusted from no address.
type proxyHosts struct {
	names  []string
	lookup func(ctx context.Context, network, host string) ([]netip.Addr, error)
	addrs  atomic.Pointer[[]netip.Addr]
	failed map[string]bool // names that did not resolve last time
}

// refreshLoop keeps the addresses current for the life of the process.
func (p *proxyHosts) refreshLoop(logger *slog.Logger) {
	for {
		p.refresh(logger)
		time.Sleep(proxyHostsInterval)
	}
}

func (p *proxyHosts) refresh(logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), proxyHostsInterval)
	defer cancel()
	var current []netip.Addr
	failed := map[string]bool{}
	for _, name := range p.names {
		addrs, err := p.lookup(ctx, "ip", name)
		if err != nil {
			failed[name] = true
			if !p.failed[name] {
				logger.Warn("trusted proxy does not resolve, its requests count as one client until it does", "host", name, "err", err)
			}
			continue
		}
		for _, a := range addrs {
			current = append(current, a.Unmap().WithZone(""))
		}
	}
	p.failed = failed
	p.addrs.Store(&current)
}
