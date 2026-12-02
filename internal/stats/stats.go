package stats

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/naiba/nbdns/pkg/utils"
)

// ErrSaveInProgress means a previous save has not finished, typically because
// storage is stalled; the caller should simply retry on its next interval.
var ErrSaveInProgress = errors.New("previous stats save still in progress")

// saveWaitTimeout bounds how long a save waits for a previous one.
var saveWaitTimeout = 3 * time.Second

// StatsRecorder 定义统计接口
type StatsRecorder interface {
	RecordQuery()
	RecordDoHQuery()
	RecordCacheHit()
	RecordCacheMiss()
	RecordPrefetch()
	RecordStaleAnswer()
	RecordFailedQuery(clientIP, domain, reason string)
	RecordUpstreamQuery(address string, isError bool, latency time.Duration)
	RetainUpstreams(addresses []string)
	RecordClientQuery(clientIP, domain string)
	RecordBlockedQuery(clientIP, domain string)
	RecordPrivateAnswerQuery(clientIP, domain string)
	RecordECSBlackholeFallback(event ECSBlackholeEvent)
	GetSnapshot() StatsSnapshot
	Snapshot(options SnapshotOptions) StatsSnapshot
	Reset()
	Save(dataPath string) error
	Load(dataPath string) error
}

// Stats DNS服务器统计信息
type Stats struct {
	StartTime      time.Time // 应用启动时间（不持久化）
	StatsStartTime time.Time // 统计数据开始时间（可持久化）

	// 查询统计
	TotalQueries  atomic.Uint64
	DoHQueries    atomic.Uint64
	CacheHits     atomic.Uint64
	CacheMisses   atomic.Uint64
	FailedQueries atomic.Uint64
	// 过滤器拦截数。此前只有过滤器自己记的“本次运行拦截”，重启归零，与其他累计数据口径不一致。
	BlockedQueries atomic.Uint64
	Prefetches     atomic.Uint64 // Background refreshes of cache entries about to expire
	StaleAnswers   atomic.Uint64 // Expired answers served while upstreams were slow or failing (RFC 8767)

	recent queryWindow // 近 24 小时按小时计数
	now    func() time.Time

	// 上游服务器统计
	upstreamStats map[string]*UpstreamStats
	mu            sync.RWMutex
	// One save at a time: saves share a fixed temporary file (utils.TemporaryPathFor).
	// A channel, not a mutex, so waiting is bounded (see Save).
	saveSlot         chan struct{}
	beforeStatsWrite func() // Test hook

	// 滚动窗口排行（近 24 小时 / 近 7 天），见 rankings.go。
	clientRanking  windowedRanking // 客户端 IP
	domainRanking  windowedRanking // 已解析域名
	blockedRanking windowedRanking // 被拦截域名
	privateRanking windowedRanking // 应答含私有地址的域名：经 dnsmasq 转发时会被其防重绑定丢弃
	failedRanking  windowedRanking // 解析失败的域名，附失败原因

	// ECS 黑洞自动修复统计（由 mu 保护）
	ecsBlackholeFixed    uint64
	ecsBlackholeSequence uint64
	ecsBlackholeDomains  map[string]*ecsBlackholeDomain
}

// UpstreamStats 上游服务器统计
type UpstreamStats struct {
	Address      string
	TotalQueries atomic.Uint64
	Errors       atomic.Uint64
	LastUsed     time.Time
	mu           sync.RWMutex
	recent       upstreamWindow
}

// NewStats 创建统计实例
func NewStats() *Stats {
	now := time.Now()
	return &Stats{
		StartTime:           now,
		StatsStartTime:      now,
		upstreamStats:       make(map[string]*UpstreamStats),
		saveSlot:            make(chan struct{}, 1),
		ecsBlackholeDomains: make(map[string]*ecsBlackholeDomain),
		now:                 time.Now,
	}
}

// RecordQuery 记录DNS查询
func (s *Stats) RecordQuery() {
	s.TotalQueries.Add(1)
	s.recent.at(s.now()).queries.Add(1)
}

// RecordDoHQuery 记录DoH查询
func (s *Stats) RecordDoHQuery() {
	s.DoHQueries.Add(1)
}

// cacheHitRate 只统计查过缓存的请求。曾以总查询数为分母：拦截与自定义记录从不查
// 缓存，命中率被拦截占比拉低。
func cacheHitRate(hits, misses uint64) float64 {
	if hits+misses == 0 {
		return 0
	}
	return float64(hits) / float64(hits+misses) * 100
}

// RecordCacheHit 记录缓存命中
func (s *Stats) RecordCacheHit() {
	s.CacheHits.Add(1)
	s.recent.at(s.now()).cacheHits.Add(1)
}

// RecordCacheMiss 记录缓存未命中
func (s *Stats) RecordCacheMiss() {
	s.CacheMisses.Add(1)
	s.recent.at(s.now()).cacheMisses.Add(1)
}

// RecordPrefetch 记录一次缓存条目到期前的后台刷新。
func (s *Stats) RecordPrefetch() {
	s.Prefetches.Add(1)
	s.recent.at(s.now()).prefetched.Add(1)
}

// RecordStaleAnswer 记录一次上游过慢或失败时返回的过期应答（RFC 8767）。
func (s *Stats) RecordStaleAnswer() {
	s.StaleAnswers.Add(1)
	s.recent.at(s.now()).stale.Add(1)
}

// Failure reasons recorded with RecordFailedQuery. Any other reason is the
// comma-separated list of upstreams that all failed for the query.
const (
	FailureReasonOverload   = "overload"    // max_concurrent_queries reached; nothing was sent upstream
	FailureReasonNoUpstream = "no_upstream" // no upstream configured for the name
	// FailureReasonCachedFailure: the query failed upstream moments ago and is
	// answered from the RFC 9520 failure cache without asking upstreams again.
	FailureReasonCachedFailure = "cached_failure"
)

// RecordFailedQuery 记录一次上游失败（即使随后用过期缓存降级应答），并按域名排行。
func (s *Stats) RecordFailedQuery(clientIP, domain, reason string) {
	now := s.now()
	s.FailedQueries.Add(1)
	s.recent.at(now).failed.Add(1)
	s.failedRanking.record(now, domain, clientIP, reason)
}

// RetainUpstreams drops statistics of upstreams no longer configured: their
// lifetime error rates otherwise stay on the dashboard forever.
func (s *Stats) RetainUpstreams(addresses []string) {
	keep := make(map[string]bool, len(addresses))
	for _, address := range addresses {
		keep[address] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for address := range s.upstreamStats {
		if !keep[address] {
			delete(s.upstreamStats, address)
		}
	}
}

// RecordUpstreamQuery 记录上游服务器查询；latency 为 0 表示没有有效应答，不计入延迟。
func (s *Stats) RecordUpstreamQuery(address string, isError bool, latency time.Duration) {
	// 先尝试读锁快速查找
	s.mu.RLock()
	us, ok := s.upstreamStats[address]
	s.mu.RUnlock()

	// 如果不存在才使用写锁创建
	if !ok {
		s.mu.Lock()
		// 双重检查，防止并发创建
		us, ok = s.upstreamStats[address]
		if !ok {
			us = &UpstreamStats{
				Address: address,
			}
			s.upstreamStats[address] = us
		}
		s.mu.Unlock()
	}

	now := s.now()
	us.TotalQueries.Add(1)
	if isError {
		us.Errors.Add(1)
	}
	us.recent.record(now, isError, latency)
	us.mu.Lock()
	us.LastUsed = now
	us.mu.Unlock()
}

// RecordClientQuery 记录一次未被过滤器拦截的客户端查询。
func (s *Stats) RecordClientQuery(clientIP, domain string) {
	now := s.now()
	s.clientRanking.record(now, clientIP, "", "")
	s.domainRanking.record(now, domain, clientIP, "")
}

// RecordBlockedQuery 记录一次被过滤器拦截的查询。
func (s *Stats) RecordBlockedQuery(clientIP, domain string) {
	now := s.now()
	s.BlockedQueries.Add(1)
	s.recent.at(now).blocked.Add(1)
	s.clientRanking.record(now, clientIP, "", "")
	s.blockedRanking.record(now, domain, clientIP, "")
}

// RecordPrivateAnswerQuery 记录一次应答含私有地址（dnsmasq 防重绑定会丢弃）的查询。
// 该查询已由 RecordClientQuery 计入客户端与已解析域名，这里只单独排行域名。
func (s *Stats) RecordPrivateAnswerQuery(clientIP, domain string) {
	s.privateRanking.record(s.now(), domain, clientIP, "")
}

// Reset 重置统计数据
func (s *Stats) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()

	// 重置统计开始时间
	s.StatsStartTime = time.Now()

	// 重置查询统计
	s.TotalQueries.Store(0)
	s.DoHQueries.Store(0)
	s.CacheHits.Store(0)
	s.CacheMisses.Store(0)
	s.FailedQueries.Store(0)
	s.BlockedQueries.Store(0)
	s.Prefetches.Store(0)
	s.StaleAnswers.Store(0)
	s.recent.reset()

	// 重置上游服务器统计
	s.upstreamStats = make(map[string]*UpstreamStats)

	s.ecsBlackholeFixed = 0
	s.ecsBlackholeDomains = make(map[string]*ecsBlackholeDomain)

	for _, ranking := range s.allRankings() {
		ranking.reset()
	}
}

func (s *Stats) allRankings() []*windowedRanking {
	return []*windowedRanking{&s.clientRanking, &s.domainRanking, &s.blockedRanking, &s.privateRanking, &s.failedRanking}
}

// RuntimeStats 运行时统计信息
type RuntimeStats struct {
	Uptime           int64  `json:"uptime"`             // 运行时间（秒）
	UptimeStr        string `json:"uptime_str"`         // 运行时间（可读格式）
	StatsDuration    int64  `json:"stats_duration"`     // 统计时长（秒）
	StatsDurationStr string `json:"stats_duration_str"` // 统计时长（可读格式）
	Goroutines       int    `json:"goroutines"`         // Goroutine数量
	MemAllocMB       uint64 `json:"mem_alloc_mb"`       // 已分配内存（MB）
	MemTotalMB       uint64 `json:"mem_total_mb"`       // 总分配内存（MB）
	MemSysMB         uint64 `json:"mem_sys_mb"`         // 系统内存（MB）
	NumGC            uint32 `json:"num_gc"`             // GC次数
}

// QueryStats 查询统计信息
type QueryStats struct {
	Total       uint64  `json:"total"`        // 总查询数
	DoH         uint64  `json:"doh"`          // DoH查询数
	CacheHits   uint64  `json:"cache_hits"`   // 缓存命中数
	CacheMisses uint64  `json:"cache_misses"` // 缓存未命中数
	Failed      uint64  `json:"failed"`       // 失败查询数
	Blocked     uint64  `json:"blocked"`      // 过滤器拦截数
	Prefetched  uint64  `json:"prefetched"`   // 到期前后台刷新次数
	Stale       uint64  `json:"stale"`        // 过期兜底应答次数
	HitRate     float64 `json:"hit_rate"`     // 缓存命中率
}

// UpstreamStatsJSON 上游服务器统计（JSON格式）
type UpstreamStatsJSON struct {
	Address      string  `json:"address"`       // 服务器地址
	TotalQueries uint64  `json:"total_queries"` // 总查询数
	Errors       uint64  `json:"errors"`        // 错误数
	ErrorRate    float64 `json:"error_rate"`    // 错误率
	LastUsed     string  `json:"last_used"`     // 最后使用时间（RFC 3339，由浏览器按本地时区显示），从未使用为空

	// 近 24 小时。延迟只统计有效应答；P95 为 LatencyOverflow 表示超过直方图上限。
	RecentQueries   uint64  `json:"recent_queries"`
	RecentErrors    uint64  `json:"recent_errors"`
	RecentErrorRate float64 `json:"recent_error_rate"`
	AvgLatencyMs    float64 `json:"avg_latency_ms"`
	P95LatencyMs    float64 `json:"p95_latency_ms"`
}

// TopNItemJSON Top N 项目（JSON格式）
type TopNItemJSON struct {
	Key            string            `json:"key"`                        // IP 地址或域名
	Count          uint64            `json:"count"`                      // 查询次数
	TopClient      string            `json:"top_client,omitempty"`       // 查询最多的客户端 IP（仅域名统计有）
	TopClientCount uint64            `json:"top_client_count,omitempty"` // 该客户端的查询次数
	TopClients     []ClientCountJSON `json:"top_clients,omitempty"`      // 查询该域名最多的客户端 Top 10
	Reasons        []ReasonCountJSON `json:"reasons,omitempty"`          // 仅失败域名：失败原因分布
}

// ReasonCountJSON 失败原因及次数，原因见 RecordFailedQuery。
type ReasonCountJSON struct {
	Reason string `json:"reason"`
	Count  uint64 `json:"count"`
}

// ClientCountJSON 域名下的客户端请求数。
type ClientCountJSON struct {
	Client string `json:"client"`
	Count  uint64 `json:"count"`
}

// StatsSnapshot 完整统计快照
type StatsSnapshot struct {
	Runtime      RuntimeStats        `json:"runtime"`       // 运行时信息
	Queries      QueryStats          `json:"queries"`       // 查询统计
	Upstreams    []UpstreamStatsJSON `json:"upstreams"`     // 上游服务器统计
	Recent       RecentStats         `json:"recent"`        // 近 24 小时
	ECSBlackhole ECSBlackholeStats   `json:"ecs_blackhole"` // ECS 黑洞自动修复
	Rankings                         // 滚动窗口排行
}

// SnapshotOptions selects what a snapshot contains.
type SnapshotOptions struct {
	Window RankingWindow // Ranking period; empty means 24 hours
	Client string        // Restrict rankings to one client address
	// Light omits rankings and the ECS repair list. The dashboard polls it every
	// few seconds; the full snapshot is several times larger and merges every bucket.
	Light bool
}

// GetSnapshot 获取完整统计快照（排行为近 24 小时）
func (s *Stats) GetSnapshot() StatsSnapshot { return s.Snapshot(SnapshotOptions{}) }

// Snapshot 按选项获取统计快照
func (s *Stats) Snapshot(options SnapshotOptions) StatsSnapshot {
	if options.Window == "" {
		options.Window = Window24h
	}
	// 运行时信息
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	uptime := time.Since(s.StartTime)
	uptimeStr := formatDuration(uptime)

	s.mu.RLock()
	statsStartTime := s.StatsStartTime
	s.mu.RUnlock()
	statsDuration := time.Since(statsStartTime)
	statsDurationStr := formatDuration(statsDuration)

	runtimeStats := RuntimeStats{
		Uptime:           int64(uptime.Seconds()),
		UptimeStr:        uptimeStr,
		StatsDuration:    int64(statsDuration.Seconds()),
		StatsDurationStr: statsDurationStr,
		Goroutines:       runtime.NumGoroutine(),
		MemAllocMB:       m.Alloc / 1024 / 1024,
		MemTotalMB:       m.TotalAlloc / 1024 / 1024,
		MemSysMB:         m.Sys / 1024 / 1024,
		NumGC:            m.NumGC,
	}

	// 查询统计
	total := s.TotalQueries.Load()
	hits := s.CacheHits.Load()
	misses := s.CacheMisses.Load()
	failed := s.FailedQueries.Load()

	hitRate := cacheHitRate(hits, misses)

	queryStats := QueryStats{
		Total:       total,
		DoH:         s.DoHQueries.Load(),
		CacheHits:   hits,
		CacheMisses: misses,
		Failed:      failed,
		Blocked:     s.BlockedQueries.Load(),
		Prefetched:  s.Prefetches.Load(),
		Stale:       s.StaleAnswers.Load(),
		HitRate:     hitRate,
	}

	// 上游服务器统计
	now := s.now()
	s.mu.RLock()
	upstreams := make([]UpstreamStatsJSON, 0, len(s.upstreamStats))
	for _, us := range s.upstreamStats {
		queries := us.TotalQueries.Load()
		errors := us.Errors.Load()
		var errorRate float64
		if queries > 0 {
			errorRate = float64(errors) / float64(queries) * 100
		}

		// 过去以服务器本地时间格式化且不带时区：路由器上 Go 常用 UTC，面板比实际时间慢数小时。
		us.mu.RLock()
		var lastUsed string
		if !us.LastUsed.IsZero() {
			lastUsed = us.LastUsed.UTC().Format(time.RFC3339)
		}
		us.mu.RUnlock()

		recent := us.recent.sum(now)
		entry := UpstreamStatsJSON{
			Address:       us.Address,
			TotalQueries:  queries,
			Errors:        errors,
			ErrorRate:     errorRate,
			LastUsed:      lastUsed,
			RecentQueries: recent.queries,
			RecentErrors:  recent.errors,
			P95LatencyMs:  recent.percentileMs(0.95),
		}
		if recent.queries > 0 {
			entry.RecentErrorRate = float64(recent.errors) / float64(recent.queries) * 100
		}
		if recent.samples > 0 {
			entry.AvgLatencyMs = float64(recent.sumMicros) / float64(recent.samples) / 1000
		}
		upstreams = append(upstreams, entry)
	}
	s.mu.RUnlock()

	// 按服务器地址字符串排序
	sort.Slice(upstreams, func(i, j int) bool {
		return upstreams[i].Address < upstreams[j].Address
	})

	snapshot := StatsSnapshot{
		Runtime:      runtimeStats,
		Queries:      queryStats,
		Upstreams:    upstreams,
		Recent:       s.recent.snapshot(now),
		ECSBlackhole: s.ecsBlackholeSnapshot(!options.Light),
		Rankings:     emptyRankings(options.Window),
	}
	if !options.Light {
		snapshot.Rankings = s.rankings(now, options.Window, options.Client)
	}
	return snapshot
}

// formatDuration 格式化时长为可读格式
func formatDuration(d time.Duration) string {
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	minutes := int(d.Minutes()) % 60
	seconds := int(d.Seconds()) % 60

	if days > 0 {
		return formatString("%d天%d小时%d分钟", days, hours, minutes)
	} else if hours > 0 {
		return formatString("%d小时%d分钟%d秒", hours, minutes, seconds)
	} else if minutes > 0 {
		return formatString("%d分钟%d秒", minutes, seconds)
	}
	return formatString("%d秒", seconds)
}

// formatString 简单的字符串格式化
func formatString(format string, args ...interface{}) string {
	result := format
	for _, arg := range args {
		switch v := arg.(type) {
		case int:
			result = replaceFirst(result, "%d", itoa(v))
		}
	}
	return result
}

// replaceFirst 替换第一个匹配的字符串
func replaceFirst(s, old, new string) string {
	for i := 0; i <= len(s)-len(old); i++ {
		if s[i:i+len(old)] == old {
			return s[:i] + new + s[i+len(old):]
		}
	}
	return s
}

// itoa 整数转字符串
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	negative := i < 0
	if negative {
		i = -i
	}
	var buf [32]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	if negative {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}

// PersistentStats 持久化统计数据结构
type PersistentStats struct {
	StatsStartTime time.Time                      `json:"stats_start_time"` // 统计开始时间（可持久化）
	TotalQueries   uint64                         `json:"total_queries"`
	DoHQueries     uint64                         `json:"doh_queries"`
	CacheHits      uint64                         `json:"cache_hits"`
	CacheMisses    uint64                         `json:"cache_misses"`
	FailedQueries  uint64                         `json:"failed_queries"`
	BlockedQueries uint64                         `json:"blocked_queries,omitempty"`
	Prefetches     uint64                         `json:"prefetches,omitempty"`
	StaleAnswers   uint64                         `json:"stale_answers,omitempty"`
	Recent         []PersistentQueryHour          `json:"recent,omitempty"`
	Upstreams      map[string]*PersistentUpstream `json:"upstreams"`
	// Windowed rankings. The lifetime rankings of earlier versions (top_domains
	// etc.) were frozen history and are not migrated.
	Rankings     *PersistentRankings     `json:"rankings,omitempty"`
	ECSBlackhole *PersistentECSBlackhole `json:"ecs_blackhole,omitempty"`
}

// PersistentUpstream 持久化上游服务器统计
type PersistentUpstream struct {
	Address      string                   `json:"address"`
	TotalQueries uint64                   `json:"total_queries"`
	Errors       uint64                   `json:"errors"`
	LastUsed     time.Time                `json:"last_used"`
	Recent       []PersistentUpstreamHour `json:"recent,omitempty"`
}

// Save 保存统计数据到 JSON 文件
func (s *Stats) Save(dataPath string) error {
	// A save stuck in the kernel (stalled SD card) must not queue later saves
	// forever: give up after saveWaitTimeout and let the next interval retry.
	// The bound also keeps shutdown saves inside procd's 5s kill timeout.
	timer := time.NewTimer(saveWaitTimeout)
	defer timer.Stop()
	select {
	case s.saveSlot <- struct{}{}:
	case <-timer.C:
		return ErrSaveInProgress
	}
	defer func() { <-s.saveSlot }()
	data, err := s.marshalPersistent()
	if err != nil {
		return err
	}

	// 确保目录存在
	statsPath := filepath.Join(dataPath, "cache")
	if err := os.MkdirAll(statsPath, 0755); err != nil {
		return err
	}

	// 原子替换：断电时保留上一份完整的统计，而不是留下写了一半的文件。
	// 写盘和 fsync 不持有统计锁，避免存储卡慢写阻塞查询统计。
	statsFile := filepath.Join(statsPath, "stats.json")
	return utils.ReplaceFileAtomically(statsFile, 0644, func(f *os.File) error {
		if s.beforeStatsWrite != nil {
			s.beforeStatsWrite()
		}
		_, err := f.Write(data)
		return err
	})
}

func (s *Stats) marshalPersistent() ([]byte, error) {
	now := s.now()
	s.mu.RLock()
	defer s.mu.RUnlock()

	// 准备持久化数据
	persistent := PersistentStats{
		StatsStartTime: s.StatsStartTime,
		TotalQueries:   s.TotalQueries.Load(),
		DoHQueries:     s.DoHQueries.Load(),
		CacheHits:      s.CacheHits.Load(),
		CacheMisses:    s.CacheMisses.Load(),
		FailedQueries:  s.FailedQueries.Load(),
		BlockedQueries: s.BlockedQueries.Load(),
		Prefetches:     s.Prefetches.Load(),
		StaleAnswers:   s.StaleAnswers.Load(),
		Recent:         s.recent.persistent(now),
		Upstreams:      make(map[string]*PersistentUpstream),
		ECSBlackhole:   s.persistentECSBlackholeLocked(),
	}

	// 保存上游服务器统计
	for addr, us := range s.upstreamStats {
		us.mu.RLock()
		persistent.Upstreams[addr] = &PersistentUpstream{
			Address:      us.Address,
			TotalQueries: us.TotalQueries.Load(),
			Errors:       us.Errors.Load(),
			LastUsed:     us.LastUsed,
			Recent:       us.recent.persistent(now),
		}
		us.mu.RUnlock()
	}

	// 深拷贝排行数据，避免序列化期间并发请求修改。
	persistent.Rankings = &PersistentRankings{
		Clients: s.clientRanking.persistent(now),
		Domains: s.domainRanking.persistent(now),
		Blocked: s.blockedRanking.persistent(now),
		Private: s.privateRanking.persistent(now),
		Failed:  s.failedRanking.persistent(now),
	}

	// 紧凑 JSON：每隔几分钟整份重写，缩进约占文件的三分之一，徒增存储卡写入。
	return json.Marshal(persistent)
}

// Load 从 JSON 文件加载统计数据
func (s *Stats) Load(dataPath string) error {
	statsFile := filepath.Join(dataPath, "cache", "stats.json")
	// The temporary file of a save interrupted by power loss (see utils.ReplaceFileAtomically).
	_ = os.RemoveAll(utils.TemporaryPathFor(statsFile))

	// 检查文件是否存在
	if _, err := os.Stat(statsFile); os.IsNotExist(err) {
		return nil // 文件不存在不是错误，返回 nil
	}

	// 读取文件
	data, err := os.ReadFile(statsFile)
	if err != nil {
		return err
	}

	// 解析 JSON
	var persistent PersistentStats
	if err := json.Unmarshal(data, &persistent); err != nil {
		return err
	}

	// 恢复统计数据
	s.mu.Lock()
	defer s.mu.Unlock()

	// StartTime 保持为应用启动时间，不从磁盘恢复
	// 只恢复 StatsStartTime（统计数据开始时间）
	s.StatsStartTime = persistent.StatsStartTime
	s.TotalQueries.Store(persistent.TotalQueries)
	s.DoHQueries.Store(persistent.DoHQueries)
	s.CacheHits.Store(persistent.CacheHits)
	s.CacheMisses.Store(persistent.CacheMisses)
	s.FailedQueries.Store(persistent.FailedQueries)
	s.BlockedQueries.Store(persistent.BlockedQueries)
	s.Prefetches.Store(persistent.Prefetches)
	s.StaleAnswers.Store(persistent.StaleAnswers)
	s.recent.restore(persistent.Recent, s.now())
	s.restoreECSBlackholeLocked(persistent.ECSBlackhole)

	// 恢复上游服务器统计
	for addr, pus := range persistent.Upstreams {
		us := &UpstreamStats{
			Address:  pus.Address,
			LastUsed: pus.LastUsed,
		}
		us.TotalQueries.Store(pus.TotalQueries)
		us.Errors.Store(pus.Errors)
		us.recent.restore(pus.Recent, s.now())
		s.upstreamStats[addr] = us
	}

	if saved := persistent.Rankings; saved != nil {
		now := s.now()
		s.clientRanking.restore(saved.Clients, now)
		s.domainRanking.restore(saved.Domains, now)
		s.blockedRanking.restore(saved.Blocked, now)
		s.privateRanking.restore(saved.Private, now)
		s.failedRanking.restore(saved.Failed, now)
	}

	return nil
}
