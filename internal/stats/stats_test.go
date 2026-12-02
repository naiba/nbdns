package stats

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func TestDomainRankingsSeparateResolvedAndBlockedClients(t *testing.T) {
	s := NewStats()
	for range 2 {
		s.RecordClientQuery("192.0.2.1", "resolved.example.")
	}
	s.RecordClientQuery("192.0.2.2", "resolved.example.")
	for range 3 {
		s.RecordBlockedQuery("192.0.2.2", "blocked.example.")
	}
	s.RecordBlockedQuery("192.0.2.1", "blocked.example.")

	snapshot := s.GetSnapshot()
	if snapshot.RankingWindow != Window24h {
		t.Errorf("default ranking window = %q", snapshot.RankingWindow)
	}
	if len(snapshot.TopDomains) != 1 || snapshot.TopDomains[0].Count != 3 {
		t.Fatalf("resolved domains = %+v", snapshot.TopDomains)
	}
	resolved := snapshot.TopDomains[0]
	if resolved.TopClient != "192.0.2.1" || resolved.TopClientCount != 2 || len(resolved.TopClients) != 2 {
		t.Errorf("resolved client ranking = %+v", resolved)
	}
	if len(snapshot.TopBlockedDomains) != 1 || snapshot.TopBlockedDomains[0].Count != 4 {
		t.Fatalf("blocked domains = %+v", snapshot.TopBlockedDomains)
	}
	blocked := snapshot.TopBlockedDomains[0]
	if blocked.TopClient != "192.0.2.2" || blocked.TopClientCount != 3 || len(blocked.TopClients) != 2 {
		t.Errorf("blocked client ranking = %+v", blocked)
	}
	if len(snapshot.TopClients) != 2 || snapshot.TopClients[0].Key != "192.0.2.2" || snapshot.TopClients[0].Count != 4 {
		t.Errorf("all client ranking = %+v", snapshot.TopClients)
	}
}

// The lifetime tracker restarted every unseen name at one and evicted the
// lowest entry, i.e. the previous newcomer: once full, a new name could be
// queried thousands of times without ever entering the ranking.
func TestNewHotDomainEntersFullRanking(t *testing.T) {
	s := NewStats()
	for i := range rankingHourCapacity {
		for range 50 {
			s.RecordClientQuery("192.0.2.1", "old-"+strconv.Itoa(i)+".example.")
		}
	}
	for i := range 10000 {
		s.RecordClientQuery("192.0.2.2", "new-hot.example.")
		if i%20 == 19 {
			s.RecordClientQuery("192.0.2.3", "oneoff-"+strconv.Itoa(i)+".example.")
		}
	}
	for _, window := range []RankingWindow{Window24h, Window7d} {
		top := s.Snapshot(SnapshotOptions{Window: window}).TopDomains
		if len(top) == 0 || top[0].Key != "new-hot.example." {
			t.Fatalf("%s: top domain = %+v, want new-hot.example.", window, top[:min(len(top), 1)])
		}
		// Inherited Space-Saving counts are never reported: at most the true count.
		if top[0].Count > 10000 || top[0].Count < 9900 || top[0].TopClient != "192.0.2.2" {
			t.Errorf("%s: new-hot.example. = %+v, want about 10000 queries", window, top[0])
		}
		for _, item := range top {
			if item.Count > 10000 {
				t.Errorf("%s: %s reports %d queries, more than any name received", window, item.Key, item.Count)
			}
		}
	}
}

func TestRankingBucketsAndClientListsAreBounded(t *testing.T) {
	s := NewStats()
	for i := range 2000 {
		s.RecordClientQuery("client-"+strconv.Itoa(i%300), "domain-"+strconv.Itoa(i)+".example.")
		s.RecordBlockedQuery("client-"+strconv.Itoa(i), "blocked.example.")
	}
	s.domainRanking.mu.Lock()
	for i := range s.domainRanking.hours {
		if got := len(s.domainRanking.hours[i].entries); got > rankingHourCapacity {
			t.Errorf("hour bucket holds %d entries, want at most %d", got, rankingHourCapacity)
		}
	}
	for i := range s.domainRanking.days {
		if got := len(s.domainRanking.days[i].entries); got > rankingDayCapacity {
			t.Errorf("day bucket holds %d entries, want at most %d", got, rankingDayCapacity)
		}
	}
	s.domainRanking.mu.Unlock()
	s.blockedRanking.mu.Lock()
	for i := range s.blockedRanking.hours {
		if entry := s.blockedRanking.hours[i].entries["blocked.example."]; entry != nil && len(entry.clients) > rankingSubCapacity {
			t.Errorf("entry tracks %d clients, want at most %d", len(entry.clients), rankingSubCapacity)
		}
	}
	s.blockedRanking.mu.Unlock()
	snapshot := s.GetSnapshot()
	if len(snapshot.TopDomains) != rankingDomainLimit || len(snapshot.TopClients) != rankingClientLimit {
		t.Errorf("returned %d domains and %d clients", len(snapshot.TopDomains), len(snapshot.TopClients))
	}
	if blocked := snapshot.TopBlockedDomains[0]; blocked.Count != 2000 || len(blocked.TopClients) > rankingClientLimit {
		t.Errorf("blocked entry = %d queries, %d clients", blocked.Count, len(blocked.TopClients))
	}
}

func TestRankingWindowsRollOver(t *testing.T) {
	start := time.Date(2026, 5, 1, 10, 30, 0, 0, time.UTC)
	s, clock := statsWithClock(start)
	s.RecordClientQuery("192.0.2.1", "monday.example.")
	clock.now = start.Add(23 * time.Hour)
	s.RecordClientQuery("192.0.2.1", "tuesday.example.")

	keys := func(window RankingWindow) map[string]uint64 {
		result := map[string]uint64{}
		for _, item := range s.Snapshot(SnapshotOptions{Window: window}).TopDomains {
			result[item.Key] = item.Count
		}
		return result
	}
	if got := keys(Window24h); len(got) != 2 {
		t.Errorf("24h ranking after 23 hours = %v", got)
	}
	clock.now = start.Add(24 * time.Hour) // The first hour leaves the 24-hour window.
	if got := keys(Window24h); len(got) != 1 || got["tuesday.example."] != 1 {
		t.Errorf("24h ranking after 24 hours = %v", got)
	}
	if got := keys(Window7d); len(got) != 2 {
		t.Errorf("7d ranking after one day = %v", got)
	}
	clock.now = start.Add(7 * 24 * time.Hour) // Seven days later only the second day remains.
	if got := keys(Window7d); len(got) != 1 || got["tuesday.example."] != 1 {
		t.Errorf("7d ranking after seven days = %v", got)
	}
	clock.now = start.Add(9 * 24 * time.Hour)
	if got := keys(Window7d); len(got) != 0 {
		t.Errorf("7d ranking after nine days = %v", got)
	}
	// A bucket slot reused after a full rotation starts empty.
	s.RecordClientQuery("192.0.2.1", "later.example.")
	if got := keys(Window7d); len(got) != 1 || got["later.example."] != 1 {
		t.Errorf("7d ranking after slot reuse = %v", got)
	}
}

func TestRankingsRestrictedToOneClient(t *testing.T) {
	s := NewStats()
	for range 5 {
		s.RecordClientQuery("192.0.2.1", "shared.example.")
	}
	for range 2 {
		s.RecordClientQuery("192.0.2.2", "shared.example.")
	}
	s.RecordClientQuery("192.0.2.2", "only-second.example.")
	s.RecordBlockedQuery("192.0.2.1", "ads.example.")
	s.RecordFailedQuery("192.0.2.2", "broken.example.", "udp://192.0.2.53:53")

	got := s.Snapshot(SnapshotOptions{Client: "192.0.2.2"})
	if got.RankingClient != "192.0.2.2" {
		t.Errorf("ranking client = %q", got.RankingClient)
	}
	if len(got.TopDomains) != 2 || got.TopDomains[0].Key != "shared.example." || got.TopDomains[0].Count != 2 ||
		got.TopDomains[1].Key != "only-second.example." || got.TopDomains[1].Count != 1 {
		t.Errorf("client domains = %+v", got.TopDomains)
	}
	if len(got.TopDomains[0].TopClients) != 1 || got.TopDomains[0].TopClient != "192.0.2.2" {
		t.Errorf("client breakdown = %+v", got.TopDomains[0])
	}
	if len(got.TopBlockedDomains) != 0 || len(got.TopFailedDomains) != 1 {
		t.Errorf("blocked = %+v, failed = %+v", got.TopBlockedDomains, got.TopFailedDomains)
	}
	if len(got.TopClients) != 1 || got.TopClients[0].Key != "192.0.2.2" || got.TopClients[0].Count != 3 {
		t.Errorf("client entry = %+v", got.TopClients)
	}
	if unknown := s.Snapshot(SnapshotOptions{Client: "192.0.2.9"}); len(unknown.TopDomains) != 0 || len(unknown.TopClients) != 0 {
		t.Errorf("unknown client = %+v", unknown.Rankings)
	}
}

func TestRankingsPersistAndReturnTopFifty(t *testing.T) {
	start := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	s, _ := statsWithClock(start)
	for i := 0; i < 60; i++ {
		for range i + 1 {
			s.RecordBlockedQuery("192.0.2.1", "domain-"+strconv.Itoa(i)+".example.")
		}
	}
	dataPath := t.TempDir()
	if err := s.Save(dataPath); err != nil {
		t.Fatal(err)
	}

	loaded, _ := statsWithClock(start.Add(2 * time.Hour))
	if err := loaded.Load(dataPath); err != nil {
		t.Fatalf("load %s: %v", filepath.Join(dataPath, "cache", "stats.json"), err)
	}
	for _, window := range []RankingWindow{Window24h, Window7d} {
		got := loaded.Snapshot(SnapshotOptions{Window: window}).TopBlockedDomains
		if len(got) != rankingDomainLimit || got[0].Key != "domain-59.example." || got[0].Count != 60 || got[0].TopClient != "192.0.2.1" || got[0].TopClientCount != 60 {
			t.Fatalf("%s: restored ranking has %d entries, first %+v", window, len(got), got[:min(len(got), 1)])
		}
	}
	// Buckets older than their window are not restored.
	later, _ := statsWithClock(start.Add(30 * time.Hour))
	if err := later.Load(dataPath); err != nil {
		t.Fatal(err)
	}
	if got := later.Snapshot(SnapshotOptions{Window: Window24h}).TopBlockedDomains; len(got) != 0 {
		t.Errorf("expired hourly buckets restored: %d entries", len(got))
	}
	if got := later.Snapshot(SnapshotOptions{Window: Window7d}).TopBlockedDomains; len(got) != rankingDomainLimit {
		t.Errorf("7d ranking after 30 hours has %d entries", len(got))
	}
}

// Lifetime rankings of earlier versions were frozen history; they are dropped
// while counters keep loading.
func TestLegacyLifetimeRankingsAreNotMigrated(t *testing.T) {
	dataPath := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataPath, "cache"), 0755); err != nil {
		t.Fatal(err)
	}
	legacy := `{"stats_start_time":"2026-01-01T00:00:00Z","total_queries":42,"cache_hits":7,"upstreams":{},
		"top_clients":[{"key":"192.0.2.1","count":40}],
		"top_domains":[{"key":"old.example.","count":40,"clients":{"192.0.2.1":40}}],
		"top_failed_domains":[{"key":"broken.example.","count":2}],"failed_reasons":[{"key":"broken.example.","count":2}]}`
	if err := os.WriteFile(filepath.Join(dataPath, "cache", "stats.json"), []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}
	s := NewStats()
	if err := s.Load(dataPath); err != nil {
		t.Fatal(err)
	}
	snapshot := s.Snapshot(SnapshotOptions{Window: Window7d})
	if snapshot.Queries.Total != 42 || snapshot.Queries.CacheHits != 7 {
		t.Errorf("counters = %+v", snapshot.Queries)
	}
	if len(snapshot.TopDomains) != 0 || len(snapshot.TopClients) != 0 || len(snapshot.TopFailedDomains) != 0 {
		t.Errorf("legacy rankings migrated: %+v", snapshot.Rankings)
	}
}

func TestLightSnapshotOmitsRankingsAndRepairList(t *testing.T) {
	s := NewStats()
	s.RecordQuery()
	s.RecordClientQuery("192.0.2.1", "resolved.example.")
	s.RecordECSBlackholeFallback(ECSBlackholeEvent{Domain: "geo-blocked.example.", PublicAddresses: []string{"203.0.113.10"}})
	light := s.Snapshot(SnapshotOptions{Light: true})
	if light.TopDomains == nil || len(light.TopDomains) != 0 || len(light.TopClients) != 0 {
		t.Errorf("light rankings = %+v", light.Rankings)
	}
	if light.ECSBlackhole.Domains == nil || len(light.ECSBlackhole.Domains) != 0 || light.ECSBlackhole.DomainCount != 1 || light.ECSBlackhole.Fixed != 1 || light.ECSBlackhole.LastFixed.IsZero() {
		t.Errorf("light ECS summary = %+v", light.ECSBlackhole)
	}
	if light.Queries.Total != 1 || len(light.Recent.Hours) != 24 {
		t.Errorf("light counters = %+v", light.Queries)
	}
	if full := s.GetSnapshot(); len(full.TopDomains) != 1 || len(full.ECSBlackhole.Domains) != 1 || full.ECSBlackhole.DomainCount != 1 {
		t.Errorf("full snapshot = %+v / %+v", full.Rankings, full.ECSBlackhole)
	}
}

func BenchmarkStatsRecord(b *testing.B) {
	s := NewStats()
	s.RecordClientQuery("192.0.2.1", "resolved.example.")
	s.RecordBlockedQuery("192.0.2.2", "blocked.example.")
	b.Run("resolved_existing", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			s.RecordClientQuery("192.0.2.1", "resolved.example.")
		}
	})
	b.Run("blocked_existing", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			s.RecordBlockedQuery("192.0.2.2", "blocked.example.")
		}
	})

	clients := make([]string, 1024)
	for i := range clients {
		clients[i] = "client-" + strconv.Itoa(i)
	}
	b.Run("blocked_high_cardinality", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			s.RecordBlockedQuery(clients[i%len(clients)], "high-cardinality.example.")
		}
	})
	domains := make([]string, 4096)
	for i := range domains {
		domains[i] = "domain-" + strconv.Itoa(i) + ".example."
	}
	b.Run("resolved_new_names_full_buckets", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			s.RecordClientQuery("192.0.2.1", domains[i%len(domains)])
		}
	})
}

func populatedStats() *Stats {
	s := NewStats()
	for domain := 0; domain < rankingDayCapacity; domain++ {
		name := "resolved-" + strconv.Itoa(domain) + ".example."
		blockedName := "blocked-" + strconv.Itoa(domain) + ".example."
		for client := 0; client < rankingSubCapacity; client++ {
			address := "client-" + strconv.Itoa(client)
			s.RecordClientQuery(address, name)
			s.RecordBlockedQuery(address, blockedName)
		}
	}
	return s
}

func BenchmarkStatsSnapshot(b *testing.B) {
	s := populatedStats()
	b.Run("full", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = s.GetSnapshot()
		}
	})
	b.Run("light", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = s.Snapshot(SnapshotOptions{Light: true})
		}
	})
}

func BenchmarkStatsPopulateBounded(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		runtime.KeepAlive(populatedStats())
	}
}
