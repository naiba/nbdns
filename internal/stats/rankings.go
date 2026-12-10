package stats

import (
	"sort"
	"sync"
	"time"
)

// Rankings cover rolling windows instead of the whole lifetime. The previous
// lifetime tracker replaced its lowest entry with each unseen name and restarted
// that name at one, so the newcomer was the next to be evicted: once the tracker
// was full, a name queried thousands of times never entered the ranking and the
// dashboard showed months-old history.
//
// Each ranking keeps hourly buckets for the last 24 hours and daily (UTC) buckets
// for the last 7 days. A bucket is bounded with the Space-Saving algorithm: an
// unseen name takes over the lowest entry and inherits its count, which protects
// it from immediate eviction; the inherited part is remembered as the entry's
// error and never reported.
const (
	rankingHourBuckets  = 24
	rankingDayBuckets   = 7
	rankingHourCapacity = 100
	rankingDayCapacity  = 200
	rankingSubCapacity  = 10 // Clients or reasons kept per entry and bucket

	rankingDomainLimit = 50 // Domains returned per ranking
	rankingClientLimit = 10 // Clients returned, overall and per domain
)

// RankingWindow selects the period a ranking covers.
type RankingWindow string

const (
	Window24h RankingWindow = "24h"
	Window7d  RankingWindow = "7d"
)

// ParseRankingWindow maps a query parameter to a window; empty means 24 hours.
func ParseRankingWindow(value string) (RankingWindow, bool) {
	switch RankingWindow(value) {
	case "", Window24h:
		return Window24h, true
	case Window7d:
		return Window7d, true
	}
	return "", false
}

type rankEntry struct {
	count   uint64 // Space-Saving estimate, used for eviction
	err     uint64 // Part of count inherited from an evicted entry
	clients map[string]uint64
	notes   map[string]uint64 // e.g. failure reasons
}

func (e *rankEntry) seen() uint64 { return e.count - e.err }

type rankBucket struct {
	period  int64 // Unix hour or day
	entries map[string]*rankEntry
}

func (b *rankBucket) add(period int64, capacity int, key, client, note string) {
	if b.period != period || b.entries == nil {
		b.period = period
		b.entries = make(map[string]*rankEntry)
	}
	entry := b.entries[key]
	if entry == nil {
		entry = &rankEntry{}
		if len(b.entries) >= capacity {
			lowestKey, lowest := "", ^uint64(0)
			for k, e := range b.entries {
				// Ties evict the lexicographically larger key so results are deterministic.
				if e.count < lowest || (e.count == lowest && k > lowestKey) {
					lowestKey, lowest = k, e.count
				}
			}
			delete(b.entries, lowestKey)
			entry.count, entry.err = lowest, lowest
		}
		b.entries[key] = entry
	}
	entry.count++
	bumpBounded(&entry.clients, client)
	bumpBounded(&entry.notes, note)
}

// bumpBounded counts key in a map bounded like the buckets themselves.
func bumpBounded(counts *map[string]uint64, key string) {
	if key == "" {
		return
	}
	if *counts == nil {
		*counts = make(map[string]uint64)
	}
	m := *counts
	if _, ok := m[key]; !ok && len(m) >= rankingSubCapacity {
		lowestKey, lowest := "", ^uint64(0)
		for k, n := range m {
			if n < lowest || (n == lowest && k > lowestKey) {
				lowestKey, lowest = k, n
			}
		}
		delete(m, lowestKey)
		m[key] = lowest
	}
	m[key]++
}

type windowedRanking struct {
	mu    sync.Mutex
	hours [rankingHourBuckets]rankBucket
	days  [rankingDayBuckets]rankBucket
}

func unixDay(t time.Time) int64 { return unixHour(t) / 24 }

func (r *windowedRanking) record(now time.Time, key, client, note string) {
	if key == "" {
		return
	}
	hour, day := unixHour(now), unixDay(now)
	r.mu.Lock()
	r.hours[hour%rankingHourBuckets].add(hour, rankingHourCapacity, key, client, note)
	r.days[day%rankingDayBuckets].add(day, rankingDayCapacity, key, client, note)
	r.mu.Unlock()
}

func (r *windowedRanking) reset() {
	r.mu.Lock()
	r.hours = [rankingHourBuckets]rankBucket{}
	r.days = [rankingDayBuckets]rankBucket{}
	r.mu.Unlock()
}

// current returns the buckets inside the window ending at now. Caller holds mu.
func (r *windowedRanking) current(now time.Time, window RankingWindow) []*rankBucket {
	var buckets []*rankBucket
	if window == Window7d {
		day := unixDay(now)
		for i := range r.days {
			if b := &r.days[i]; b.entries != nil && b.period > day-rankingDayBuckets && b.period <= day {
				buckets = append(buckets, b)
			}
		}
		return buckets
	}
	hour := unixHour(now)
	for i := range r.hours {
		if b := &r.hours[i]; b.entries != nil && b.period > hour-rankingHourBuckets && b.period <= hour {
			buckets = append(buckets, b)
		}
	}
	return buckets
}

type mergedEntry struct {
	count   uint64
	clients map[string]uint64
	notes   map[string]uint64
}

func addCounts(dst *map[string]uint64, src map[string]uint64) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[string]uint64, len(src))
	}
	for k, n := range src {
		(*dst)[k] += n
	}
}

func sortedCounts(counts map[string]uint64, limit int) []ClientCountJSON {
	result := make([]ClientCountJSON, 0, len(counts))
	for key, n := range counts {
		result = append(result, ClientCountJSON{Client: key, Count: n})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Count == result[j].Count {
			return result[i].Client < result[j].Client
		}
		return result[i].Count > result[j].Count
	})
	if limit > 0 && len(result) > limit {
		result = result[:limit]
	}
	return result
}

// top merges the window's buckets and returns the highest entries. With client
// set, only that client's queries are counted (as far as the bounded per-entry
// client lists recorded them).
func (r *windowedRanking) top(now time.Time, window RankingWindow, client string, limit int) []TopNItemJSON {
	r.mu.Lock()
	merged := make(map[string]*mergedEntry)
	for _, bucket := range r.current(now, window) {
		for key, entry := range bucket.entries {
			count := entry.seen()
			if client != "" {
				count = entry.clients[client]
			}
			if count == 0 {
				continue
			}
			m := merged[key]
			if m == nil {
				m = &mergedEntry{}
				merged[key] = m
			}
			m.count += count
			if client == "" {
				addCounts(&m.clients, entry.clients)
				addCounts(&m.notes, entry.notes)
			} else {
				addCounts(&m.clients, map[string]uint64{client: count})
			}
		}
	}
	r.mu.Unlock()

	keys := make([]string, 0, len(merged))
	for key := range merged {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if merged[keys[i]].count == merged[keys[j]].count {
			return keys[i] < keys[j]
		}
		return merged[keys[i]].count > merged[keys[j]].count
	})
	if len(keys) > limit {
		keys = keys[:limit]
	}
	result := make([]TopNItemJSON, 0, len(keys))
	for _, key := range keys {
		m := merged[key]
		item := TopNItemJSON{Key: key, Count: m.count, TopClients: sortedCounts(m.clients, rankingClientLimit)}
		if len(item.TopClients) > 0 {
			item.TopClient, item.TopClientCount = item.TopClients[0].Client, item.TopClients[0].Count
		}
		for _, reason := range sortedCounts(m.notes, 0) {
			item.Reasons = append(item.Reasons, ReasonCountJSON{Reason: reason.Client, Count: reason.Count})
		}
		result = append(result, item)
	}
	return result
}

// Rankings are the windowed rankings of a snapshot.
type Rankings struct {
	RankingWindow           RankingWindow  `json:"ranking_window"`
	RankingClient           string         `json:"ranking_client,omitempty"`   // Set when restricted to one client
	TopClients              []TopNItemJSON `json:"top_clients"`                // Top 客户端 IP
	TopDomains              []TopNItemJSON `json:"top_domains"`                // Top 已解析域名
	TopBlockedDomains       []TopNItemJSON `json:"top_blocked_domains"`        // Top 被拦截域名
	TopPrivateAnswerDomains []TopNItemJSON `json:"top_private_answer_domains"` // Top 应答含私有地址的域名
	TopFailedDomains        []TopNItemJSON `json:"top_failed_domains"`         // Top 解析失败的域名
}

func emptyRankings(window RankingWindow) Rankings {
	return Rankings{RankingWindow: window, TopClients: []TopNItemJSON{}, TopDomains: []TopNItemJSON{}, TopBlockedDomains: []TopNItemJSON{},
		TopPrivateAnswerDomains: []TopNItemJSON{}, TopFailedDomains: []TopNItemJSON{}}
}

func (s *Stats) rankings(now time.Time, window RankingWindow, client string) Rankings {
	return Rankings{
		RankingWindow:           window,
		RankingClient:           client,
		TopClients:              s.topClients(now, window, client),
		TopDomains:              s.domainRanking.top(now, window, client, rankingDomainLimit),
		TopBlockedDomains:       s.blockedRanking.top(now, window, client, rankingDomainLimit),
		TopPrivateAnswerDomains: s.privateRanking.top(now, window, client, rankingDomainLimit),
		TopFailedDomains:        s.failedRanking.top(now, window, client, rankingDomainLimit),
	}
}

// topClients ranks clients; restricted to one client it returns just that client.
func (s *Stats) topClients(now time.Time, window RankingWindow, client string) []TopNItemJSON {
	if client == "" {
		return s.clientRanking.top(now, window, "", rankingClientLimit)
	}
	for _, item := range s.clientRanking.top(now, window, "", rankingDayCapacity*rankingDayBuckets) {
		if item.Key == client {
			return []TopNItemJSON{item}
		}
	}
	return []TopNItemJSON{}
}

// PersistentRankEntry is one ranking entry in stats.json; keys are short
// because the file is rewritten every few minutes.
type PersistentRankEntry struct {
	Key     string            `json:"k"`
	Count   uint64            `json:"n"`
	Err     uint64            `json:"x,omitempty"`
	Clients map[string]uint64 `json:"c,omitempty"`
	Notes   map[string]uint64 `json:"r,omitempty"`
}

type PersistentRankBucket struct {
	Period  int64                 `json:"p"`
	Entries []PersistentRankEntry `json:"e"`
}

type PersistentRanking struct {
	Hours []PersistentRankBucket `json:"h,omitempty"`
	Days  []PersistentRankBucket `json:"d,omitempty"`
}

// PersistentRankings holds every ranking of stats.json.
type PersistentRankings struct {
	Clients PersistentRanking `json:"clients"`
	Domains PersistentRanking `json:"domains"`
	Blocked PersistentRanking `json:"blocked"`
	Private PersistentRanking `json:"private"`
	Failed  PersistentRanking `json:"failed"`
}

func persistBuckets(buckets []*rankBucket) []PersistentRankBucket {
	result := make([]PersistentRankBucket, 0, len(buckets))
	for _, bucket := range buckets {
		saved := PersistentRankBucket{Period: bucket.period, Entries: make([]PersistentRankEntry, 0, len(bucket.entries))}
		for key, entry := range bucket.entries {
			item := PersistentRankEntry{Key: key, Count: entry.count, Err: entry.err}
			addCounts(&item.Clients, entry.clients)
			addCounts(&item.Notes, entry.notes)
			saved.Entries = append(saved.Entries, item)
		}
		result = append(result, saved)
	}
	return result
}

func (r *windowedRanking) persistent(now time.Time) PersistentRanking {
	r.mu.Lock()
	defer r.mu.Unlock()
	return PersistentRanking{Hours: persistBuckets(r.current(now, Window24h)), Days: persistBuckets(r.current(now, Window7d))}
}

func restoreBucket(bucket *rankBucket, saved PersistentRankBucket, capacity int) {
	bucket.period = saved.Period
	bucket.entries = make(map[string]*rankEntry, len(saved.Entries))
	for _, item := range saved.Entries {
		if item.Key == "" || item.Err > item.Count || len(bucket.entries) >= capacity {
			continue
		}
		entry := &rankEntry{count: item.Count, err: item.Err}
		addCounts(&entry.clients, item.Clients)
		addCounts(&entry.notes, item.Notes)
		bucket.entries[item.Key] = entry
	}
}

// restore loads the buckets still inside their window.
func (r *windowedRanking) restore(saved PersistentRanking, now time.Time) {
	hour, day := unixHour(now), unixDay(now)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, bucket := range saved.Hours {
		if bucket.Period > hour-rankingHourBuckets && bucket.Period <= hour {
			restoreBucket(&r.hours[bucket.Period%rankingHourBuckets], bucket, rankingHourCapacity)
		}
	}
	for _, bucket := range saved.Days {
		if bucket.Period > day-rankingDayBuckets && bucket.Period <= day {
			restoreBucket(&r.days[bucket.Period%rankingDayBuckets], bucket, rankingDayCapacity)
		}
	}
}
