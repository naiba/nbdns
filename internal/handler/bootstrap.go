package handler

import (
	"errors"
	"fmt"
	"net"

	"github.com/miekg/dns"
	"github.com/naiba/nbdns/internal/model"
)

// NewBootstrapHandler uses the owner's configured records for upstream hostnames.
func (owner *Handler) NewBootstrapHandler(upstreams []*model.Upstream) *Handler {
	h := NewHandler(false, upstreams, "", owner.logger, nil)
	h.customRecords = owner.customRecords
	h.maxCacheTTL = owner.maxCacheTTL
	h.staleClientTimeout = owner.staleClientTimeout
	// Upstream hostnames must be retried at once after a failure: a cached
	// bootstrap failure would keep every new upstream connection failing.
	h.failures = nil
	// Share the existing cache instance, not a second Badger handle for the same
	// directory. Keep policy-based keys: ECS/upstream differences can change
	// answers even when both resolvers are trusted. Only the owner closes it.
	h.builtInCache = owner.builtInCache
	h.cacheOwner = owner
	return h
}

// LookupFamily keeps cache entries and overrides separate for each type.
// A losing family may still be filling the cache after the first dial succeeds.
func (h *Handler) LookupFamily(host string, qtype uint16) ([]net.IP, error) {
	owner := h
	if h.cacheOwner != nil {
		owner = h.cacheOwner
	}
	owner.backgroundMu.Lock()
	if owner.closing {
		owner.backgroundMu.Unlock()
		return nil, net.ErrClosed
	}
	owner.background.Add(1)
	owner.backgroundMu.Unlock()
	defer owner.background.Done()
	if ip := net.ParseIP(host); ip != nil {
		if (ip.To4() != nil) == (qtype == dns.TypeA) {
			return []net.IP{ip}, nil
		}
		return nil, nil
	}
	req := new(dns.Msg).SetQuestion(dns.Fqdn(host), qtype)
	res := h.HandleDnsMsg(req, "", "")
	if res.Rcode != dns.RcodeSuccess {
		return nil, fmt.Errorf("%s: %s", host, dns.RcodeToString[res.Rcode])
	}
	var ips []net.IP
	// Preserve the previous last-record-first order within each family.
	for i := len(res.Answer) - 1; i >= 0; i-- {
		var ip net.IP
		switch rr := res.Answer[i].(type) {
		case *dns.A:
			if qtype == dns.TypeA {
				ip = rr.A
			}
		case *dns.AAAA:
			if qtype == dns.TypeAAAA {
				ip = rr.AAAA
			}
		}
		if ip != nil && !ip.IsUnspecified() {
			ips = append(ips, append(net.IP(nil), ip...))
		}
	}
	return ips, nil
}

// LookupIP retains the single-address API for callers without a dial loop.
func (h *Handler) LookupIP(host string) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return ip, nil
	}
	var failures []error
	for _, qtype := range []uint16{dns.TypeA, dns.TypeAAAA} {
		ips, err := h.LookupFamily(host, qtype)
		if len(ips) != 0 {
			return ips[0], nil
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	if len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	return nil, fmt.Errorf("no A or AAAA address found for %s", host)
}
