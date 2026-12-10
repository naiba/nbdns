package handler

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/naiba/nbdns/internal/cache"
	"github.com/naiba/nbdns/internal/model"
	"github.com/naiba/nbdns/internal/stats"
	"github.com/naiba/nbdns/pkg/logger"
)

// slowUpstream answers 1.1.1.1 after the delay held in delay.
func slowUpstream(t *testing.T, delay *atomic.Int64) (*model.Upstream, *atomic.Int32) {
	return testUpstream(t, func(req *dns.Msg) *dns.Msg {
		time.Sleep(time.Duration(delay.Load()))
		return addressAnswer("1.1.1.1")(req)
	})
}

func seedExpired(t *testing.T, h *Handler, name string) string {
	t.Helper()
	q := testQuery(name)
	key := namespacedDNSCacheKey(h.cacheNamespace, q)
	if err := h.builtInCache.Set(key, &cache.CachedMsg{Msg: addressAnswer("192.0.2.1")(q), Expires: time.Now().Add(-time.Minute)}, time.Hour); err != nil {
		t.Fatal(err)
	}
	return key
}

// RFC 8767: a slow upstream must not keep clients waiting when an expired
// answer exists. The stale answer is served after the client timeout and the
// upstream answer still refreshes the cache.
func TestStaleAnswerServedWhenUpstreamIsSlow(t *testing.T) {
	var delay atomic.Int64
	delay.Store(int64(400 * time.Millisecond))
	upstream, requests := slowUpstream(t, &delay)
	recorder := stats.NewStats()
	h := NewHandler(true, []*model.Upstream{upstream}, t.TempDir(), logger.New(false), recorder)
	t.Cleanup(func() { _ = h.Close() })
	h.staleClientTimeout = 50 * time.Millisecond
	key := seedExpired(t, h, "slow.example.")

	started := time.Now()
	resp := h.HandleDnsMsg(testQuery("slow.example."), "192.0.2.10", "")
	if elapsed := time.Since(started); elapsed > 300*time.Millisecond {
		t.Fatalf("client waited %v for a slow upstream", elapsed)
	}
	if resp.Rcode != dns.RcodeSuccess || len(resp.Answer) != 1 || resp.Answer[0].(*dns.A).A.String() != "192.0.2.1" || resp.Answer[0].Header().Ttl != staleAnswerTTL {
		t.Fatalf("stale answer = %+v", resp)
	}
	refreshed := waitFor(t, func() bool {
		cached, ok := h.builtInCache.Get(key)
		return ok && cached.Expires.After(time.Now()) && cached.Msg.Answer[0].(*dns.A).A.String() == "1.1.1.1"
	})
	if !refreshed || requests.Load() != 1 {
		t.Fatalf("background refresh: refreshed=%v upstream=%d", refreshed, requests.Load())
	}
	snapshot := recorder.GetSnapshot()
	if snapshot.Queries.Stale != 1 || snapshot.Recent.Stale != 1 || snapshot.Queries.Failed != 0 || snapshot.Queries.CacheMisses != 1 {
		t.Errorf("stats = %+v", snapshot.Queries)
	}
}

func TestFreshAnswerWinsWithinClientTimeout(t *testing.T) {
	var delay atomic.Int64
	delay.Store(int64(10 * time.Millisecond))
	upstream, _ := slowUpstream(t, &delay)
	recorder := stats.NewStats()
	h := NewHandler(true, []*model.Upstream{upstream}, t.TempDir(), logger.New(false), recorder)
	t.Cleanup(func() { _ = h.Close() })
	h.staleClientTimeout = time.Second
	seedExpired(t, h, "ddns.example.")
	resp := h.HandleDnsMsg(testQuery("ddns.example."), "", "")
	if len(resp.Answer) != 1 || resp.Answer[0].(*dns.A).A.String() != "1.1.1.1" {
		t.Fatalf("answer = %+v, want the fresh upstream answer", resp)
	}
	if recorder.GetSnapshot().Queries.Stale != 0 {
		t.Error("stale answer counted although upstream answered in time")
	}
}

// Without an expired entry there is nothing better to send: wait for upstream.
func TestNoStaleEntryWaitsForUpstream(t *testing.T) {
	var delay atomic.Int64
	delay.Store(int64(200 * time.Millisecond))
	upstream, _ := slowUpstream(t, &delay)
	h := NewHandler(true, []*model.Upstream{upstream}, t.TempDir(), logger.New(false), nil)
	t.Cleanup(func() { _ = h.Close() })
	h.staleClientTimeout = 20 * time.Millisecond
	resp := h.HandleDnsMsg(testQuery("cold.example."), "", "")
	if len(resp.Answer) != 1 || resp.Answer[0].(*dns.A).A.String() != "1.1.1.1" {
		t.Fatalf("answer = %+v", resp)
	}
}

// DNSSEC clients (DO or CD) never receive stale data, as before.
func TestStaleAnswerNotServedToDNSSECClients(t *testing.T) {
	var delay atomic.Int64
	delay.Store(int64(150 * time.Millisecond))
	upstream, _ := slowUpstream(t, &delay)
	h := NewHandler(true, []*model.Upstream{upstream}, t.TempDir(), logger.New(false), nil)
	t.Cleanup(func() { _ = h.Close() })
	h.staleClientTimeout = 20 * time.Millisecond
	seedExpired(t, h, "signed.example.")
	q := testQuery("signed.example.")
	q.SetEdns0(1232, true)
	resp := h.HandleDnsMsg(q, "", "")
	if len(resp.Answer) != 1 || resp.Answer[0].(*dns.A).A.String() != "1.1.1.1" {
		t.Fatalf("DO query answer = %+v, want the upstream answer", resp)
	}
}

func TestCloseWaitsForStaleRefresh(t *testing.T) {
	var delay atomic.Int64
	delay.Store(int64(300 * time.Millisecond))
	upstream, requests := slowUpstream(t, &delay)
	h := NewHandler(true, []*model.Upstream{upstream}, t.TempDir(), logger.New(false), nil)
	h.staleClientTimeout = 20 * time.Millisecond
	seedExpired(t, h, "closing.example.")
	h.HandleDnsMsg(testQuery("closing.example."), "", "")
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("upstream requests = %d", requests.Load())
	}
}

type retentionRecordingCache struct {
	cache.Cache
	mu  sync.Mutex
	ttl time.Duration
}

func (c *retentionRecordingCache) Set(key string, msg *cache.CachedMsg, ttl time.Duration) error {
	c.mu.Lock()
	c.ttl = ttl
	c.mu.Unlock()
	return c.Cache.Set(key, msg, ttl)
}

// Expired answers are kept for a day (Unbound serve-expired-ttl) instead of an
// hour, so an upstream outage longer than an hour still has answers to serve.
func TestExpiredAnswersAreRetainedForADay(t *testing.T) {
	upstream, _ := testUpstream(t, answerWithTTL(300))
	h := NewHandler(true, []*model.Upstream{upstream}, t.TempDir(), logger.New(false), nil)
	t.Cleanup(func() { _ = h.Close() })
	recording := &retentionRecordingCache{Cache: h.builtInCache}
	h.builtInCache = recording
	h.HandleDnsMsg(testQuery("retained.example."), "", "")
	recording.mu.Lock()
	ttl := recording.ttl
	recording.mu.Unlock()
	if want := 300*time.Second + staleMaxAge; ttl < want-2*time.Second || ttl > want {
		t.Errorf("storage lifetime = %v, want about %v", ttl, want)
	}
}
