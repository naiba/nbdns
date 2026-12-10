package handler

import (
	"strings"
	"testing"

	"github.com/miekg/dns"
	"github.com/naiba/nbdns/internal/model"
	"github.com/naiba/nbdns/pkg/logger"
)

type listedDomains map[string]bool

func (l listedDomains) Contains(name string) bool { return l[strings.ToLower(name)] }

func TestMatchListUpstreamTakesListedDomains(t *testing.T) {
	listedUpstream, listedRequests := testUpstream(t, func(q *dns.Msg) *dns.Msg { return new(dns.Msg).SetReply(q) })
	listedUpstream.MatchLists = []string{"https://lists.example/listed.conf"}
	global, globalRequests := testUpstream(t, func(q *dns.Msg) *dns.Msg { return new(dns.Msg).SetReply(q) })
	h := NewHandler(false, []*model.Upstream{listedUpstream, global}, t.TempDir(), logger.New(false), nil)

	// Lists not loaded yet (first start, no cache): everything uses the default upstream.
	h.HandleDnsMsg(new(dns.Msg).SetQuestion("www.listed.example.", dns.TypeA), "", "")
	if listedRequests.Load() != 0 || globalRequests.Load() != 1 {
		t.Fatalf("before load: listedUpstream=%d global=%d", listedRequests.Load(), globalRequests.Load())
	}
	listedUpstream.SetMatchLists(listedDomains{"listed.example.": true, "www.listed.example.": true})
	h.HandleDnsMsg(new(dns.Msg).SetQuestion("www.listed.example.", dns.TypeAAAA), "", "")
	h.HandleDnsMsg(new(dns.Msg).SetQuestion("unlisted.example.", dns.TypeA), "", "")
	if listedRequests.Load() != 1 || globalRequests.Load() != 2 {
		t.Errorf("after load: listedUpstream=%d global=%d, want listed->listedUpstream, unlisted->global", listedRequests.Load(), globalRequests.Load())
	}
}

func TestCacheNamespaceIncludesMatchLists(t *testing.T) {
	plain := &model.Upstream{Address: "udp://192.0.2.53:53"}
	plain.Init(&model.Config{}, logger.New(false))
	listed := &model.Upstream{Address: "udp://192.0.2.53:53", MatchLists: []string{"https://lists.example/listed.conf"}}
	listed.Init(&model.Config{}, logger.New(false))
	if upstreamCacheNamespace([]*model.Upstream{plain}) == upstreamCacheNamespace([]*model.Upstream{listed}) {
		t.Error("routing domains by list changes answers and must change the cache namespace")
	}
}
