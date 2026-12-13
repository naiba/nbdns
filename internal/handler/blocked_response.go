package handler

import (
	"strings"

	"github.com/miekg/dns"
)

const (
	// blockedNegativeCacheTTL limits how long downstream resolvers keep a block
	// after a rule is removed, while still absorbing client retry storms.
	blockedNegativeCacheTTL uint32 = 300
	blockedSOAMasterName           = "blocked.nbdns.invalid."
	blockedSOAMailbox              = "hostmaster.nbdns.invalid."
)

// blockedSOA builds the authority record that makes filtered NXDOMAIN replies
// cacheable (RFC 2308). The owner is the queried name, so the negative answer
// covers only that name.
func blockedSOA(name string) dns.RR {
	return &dns.SOA{
		Hdr:     dns.RR_Header{Name: dns.Fqdn(strings.ToLower(name)), Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: blockedNegativeCacheTTL},
		Ns:      blockedSOAMasterName,
		Mbox:    blockedSOAMailbox,
		Serial:  1,
		Refresh: 1800,
		Retry:   900,
		Expire:  604800,
		Minttl:  blockedNegativeCacheTTL,
	}
}
