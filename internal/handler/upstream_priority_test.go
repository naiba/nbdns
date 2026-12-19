package handler

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/naiba/nbdns/internal/model"
	"github.com/naiba/nbdns/pkg/logger"
)

func TestUpstreamPrioritySelection(t *testing.T) {
	var upstreams []*model.Upstream
	if err := json.Unmarshal([]byte(`[
		{"address":"udp://192.0.2.1:53","priority":65535},
		{"address":"udp://192.0.2.2:53"},
		{"address":"udp://192.0.2.3:53","match":[".example"]},
		{"address":"udp://192.0.2.4:53","match":[".Private.Example"],"priority":10},
		{"address":"udp://192.0.2.5:53","match_lists":["private.txt"],"priority":10},
		{"address":"udp://192.0.2.6:53","match":[".example"],"priority":0},
		{"address":"udp://192.0.2.7:53","match":["other.example"],"priority":11}
	]`), &upstreams); err != nil {
		t.Fatal(err)
	}
	for _, up := range upstreams {
		up.Init(&model.Config{}, logger.New(false))
	}
	for _, reversed := range []bool{false, true} {
		ordered := slices.Clone(upstreams)
		if reversed {
			slices.Reverse(ordered)
		}
		h := NewHandler(false, ordered, "", logger.New(false), nil)
		check := func(name string, want ...*model.Upstream) {
			t.Helper()
			if reversed {
				slices.Reverse(want)
			}
			if got := h.matchedUpstreams(testQuery(name)); !slices.Equal(got, want) {
				t.Errorf("%s reversed=%v: got %v, want %v", name, reversed, got, want)
			}
		}
		upstreams[4].SetMatchLists()
		check("unmatched.test.", upstreams[0])
		check("private.example.", upstreams[2], upstreams[5])
		check("other.example.", upstreams[6])
		check("API.PRIVATE.example.", upstreams[3])
		upstreams[4].SetMatchLists(listedDomains{"api.private.example.": true, "private.example.": true})
		check("api.private.example.", upstreams[3], upstreams[4])
		check("private.example.", upstreams[4])
	}
}

func TestPriorityNeverProbesLowerTierOnFailure(t *testing.T) {
	lowerServer, lowerCalls := testUpstream(t, addressAnswer("192.0.2.1"))
	higherServer, higherCalls := testUpstream(t, func(q *dns.Msg) *dns.Msg {
		if opt := q.IsEdns0(); opt != nil {
			for _, option := range opt.Option {
				if option.Option() == dns.EDNS0SUBNET {
					t.Error("private query carried ECS")
				}
			}
		}
		return new(dns.Msg).SetRcode(q, dns.RcodeServerFailure)
	})
	lower := &model.Upstream{Address: lowerServer.Address, Match: []string{".example"}}
	higher := &model.Upstream{Address: higherServer.Address}
	if err := json.Unmarshal([]byte(`{"match":["pay.example"],"priority":1,"ecs":""}`), higher); err != nil {
		t.Fatal(err)
	}
	upstreams := []*model.Upstream{lower, higher}
	for _, up := range upstreams {
		up.Init(&model.Config{ECS: "198.51.100.0/24", Timeout: 2}, logger.New(false))
		up.InitConnectionPool(nil)
	}
	h := NewHandler(false, upstreams, "", logger.New(false), nil)
	q := testQuery("pay.example.")
	q.SetEdns0(1232, false)
	q.IsEdns0().Option = append(q.IsEdns0().Option, &dns.EDNS0_SUBNET{Code: dns.EDNS0SUBNET, Family: 1, SourceNetmask: 24, Address: []byte{192, 0, 2, 0}})
	if got := h.HandleDnsMsg(q, "", ""); got.Rcode != dns.RcodeServerFailure {
		t.Errorf("expected SERVFAIL without downgrade, got %v", got)
	}
	diagnosis, err := h.Diagnose(context.Background(), "pay.example", dns.TypeA)
	if err != nil || diagnosis.Route != DiagnosisRouteDedicated || len(diagnosis.Sources) != 1 || diagnosis.Sources[0].Address != higher.Address || diagnosis.Sources[0].Rcode != "SERVFAIL" {
		t.Errorf("unexpected diagnosis: %+v err=%v", diagnosis, err)
	}
	if lowerCalls.Load() != 0 || higherCalls.Load() != 2 {
		t.Fatalf("calls: lower=%d higher=%d", lowerCalls.Load(), higherCalls.Load())
	}
}

func TestHighestPriorityPeersRace(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	reply := func(q *dns.Msg) *dns.Msg {
		started <- struct{}{}
		<-release
		return addressAnswer("192.0.2.7")(q)
	}
	first, firstCalls := testUpstream(t, reply)
	second, secondCalls := testUpstream(t, reply)
	lower, lowerCalls := testUpstream(t, addressAnswer("192.0.2.1"))
	first.Priority, second.Priority = 1, 1
	h := NewHandler(false, []*model.Upstream{first, lower, second}, "", logger.New(false), nil)
	defer close(release)
	result := make(chan *dns.Msg, 1)
	go func() { result <- h.HandleDnsMsg(testQuery("race.example."), "", "") }()
	deadline := time.After(time.Second)
	for range 2 {
		select {
		case <-started:
		case <-deadline:
			t.Fatal("highest priority peers did not start concurrently")
		}
	}
	release <- struct{}{}
	select {
	case got := <-result:
		if got.Rcode != dns.RcodeSuccess || len(got.Answer) != 1 || got.Answer[0].(*dns.A).A.String() != "192.0.2.7" || lowerCalls.Load() != 0 || firstCalls.Load() != 1 || secondCalls.Load() != 1 {
			t.Fatalf("reply=%v calls=%d/%d lower=%d", got, firstCalls.Load(), secondCalls.Load(), lowerCalls.Load())
		}
	case <-deadline:
		t.Fatal("query waited for the second peer after the first succeeded")
	}
}

func TestPriorityCacheNamespace(t *testing.T) {
	up := &model.Upstream{Address: "udp://192.0.2.1:53"}
	policy := []*model.Upstream{up}
	legacy := upstreamCacheNamespace(policy)
	if err := json.Unmarshal([]byte(`{"priority":0}`), up); err != nil || upstreamCacheNamespace(policy) != legacy {
		t.Fatalf("zero priority should preserve the previous cache: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"priority":1}`), up); err != nil || upstreamCacheNamespace(policy) == legacy {
		t.Fatalf("changed priority should isolate the cache: %v", err)
	}
	for _, value := range []string{"-1", "65536", "1.5", `"1"`} {
		if err := json.Unmarshal([]byte(`{"priority":`+value+`}`), up); err == nil {
			t.Errorf("accepted priority %s", value)
		}
	}
}
