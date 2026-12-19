package handler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	stdlog "log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/sync/singleflight"

	"github.com/naiba/nbdns/internal/cache"
	"github.com/naiba/nbdns/internal/filter"
	"github.com/naiba/nbdns/internal/model"
	"github.com/naiba/nbdns/internal/stats"
	"github.com/naiba/nbdns/pkg/logger"
)

type Handler struct {
	pendingQueries                    chan struct{}
	upstreamQueries                   singleflight.Group
	cacheNamespace                    string
	commonUpstreams, specialUpstreams []*model.Upstream
	builtInCache                      cache.Cache
	borrowedCache                     bool
	customRecords                     map[string][]dns.RR
	filter                            filter.Matcher
	logger                            logger.Logger
	stats                             stats.StatsRecorder
	maxCacheTTL                       time.Duration
	staleClientTimeout                time.Duration // RFC 8767 client response timer

	// Background prefetches (see maybePrefetch); Close waits for them so none
	// writes to a closed cache.
	backgroundMu sync.Mutex
	background   sync.WaitGroup
	closing      bool
	prefetching  map[string]bool

	// RFC 9520 failure cache (see failure_cache.go).
	failuresMu sync.Mutex
	failures   map[string]cachedFailure
	clock      func() time.Time // Test hook; nil means time.Now
}

// SetCacheMaxTTL caps how long answers stay fresh in the cache (cache_max_ttl).
// It used to be a hard-coded hour, refetching long-TTL names every hour.
func (h *Handler) SetCacheMaxTTL(maximum time.Duration) error {
	if maximum <= 0 {
		return fmt.Errorf("cache_max_ttl must be positive")
	}
	h.maxCacheTTL = maximum
	return nil
}

// SetFilter installs an immutable filter before the handler begins serving.
func (h *Handler) SetFilter(f filter.Matcher) { h.filter = f }

// SetCustomRecords validates and installs immutable overrides before serving requests.
func (h *Handler) SetCustomRecords(records []model.CustomRecord) error {
	compiled, err := model.CompileCustomRecords(records)
	if err != nil {
		return err
	}
	h.customRecords = compiled
	return nil
}

func NewHandler(builtInCache bool,
	upstreams []*model.Upstream,
	dataPath string,
	log logger.Logger,
	statsRecorder stats.StatsRecorder) *Handler {
	var c cache.Cache
	if builtInCache {
		var err error
		var diskCache *cache.BadgerCache
		diskCache, err = cache.NewBadgerCache(dataPath, log)
		if err != nil {
			// Standard log: running without any cache must be visible without debug.
			stdlog.Printf("Failed to initialize BadgerDB cache, cache disabled: %v", err)
			c = nil
		} else {
			c = cache.NewMemoryCache(diskCache, 2048, 8<<20)
			log.Printf("BadgerDB cache and 8 MiB / 2048-entry hot cache initialized at %s", dataPath)
		}
	}
	var commonUpstreams, specialUpstreams []*model.Upstream
	for i := 0; i < len(upstreams); i++ {
		if upstreams[i].HasMatchRules() {
			specialUpstreams = append(specialUpstreams, upstreams[i])
		} else {
			commonUpstreams = appendHighestPriority(commonUpstreams, upstreams[i])
		}
	}
	return &Handler{
		pendingQueries:     make(chan struct{}, model.DefaultMaxConcurrentQueries),
		cacheNamespace:     upstreamCacheNamespace(upstreams),
		commonUpstreams:    commonUpstreams,
		specialUpstreams:   specialUpstreams,
		builtInCache:       c,
		logger:             log,
		stats:              statsRecorder,
		maxCacheTTL:        model.DefaultCacheMaxTTL * time.Second,
		staleClientTimeout: staleClientTimeout,
		prefetching:        make(map[string]bool),
		failures:           make(map[string]cachedFailure),
	}
}

// Select before sending anything: racing a lower tier can disclose ECS even
// when its answer loses. The slice belongs to the caller, never the config.
func appendHighestPriority(selected []*model.Upstream, up *model.Upstream) []*model.Upstream {
	if len(selected) > 0 {
		switch {
		case up.Priority < selected[0].Priority:
			return selected
		case up.Priority > selected[0].Priority:
			selected = selected[:0]
		}
	}
	return append(selected, up)
}

func (h *Handler) matchedUpstreams(req *dns.Msg) []*model.Upstream {
	if len(req.Question) == 0 {
		return h.commonUpstreams
	}
	q := req.Question[0]
	var matchedUpstreams []*model.Upstream
	for _, up := range h.specialUpstreams {
		if up.IsMatch(q.Name) {
			matchedUpstreams = appendHighestPriority(matchedUpstreams, up)
		}
	}
	if len(matchedUpstreams) > 0 {
		return matchedUpstreams
	}
	return h.commonUpstreams
}

func (h *Handler) LookupIP(host string) (ip net.IP, err error) {
	if ip = net.ParseIP(host); ip != nil {
		return ip, nil
	}
	if !strings.HasSuffix(host, ".") {
		host += "."
	}
	m := new(dns.Msg)
	m.Id = dns.Id()
	m.RecursionDesired = true
	m.Question = make([]dns.Question, 1)
	m.Question[0] = dns.Question{Name: host, Qtype: dns.TypeA, Qclass: dns.ClassINET}
	// Use the normal per-question TTL cache before coalescing misses. Bypassing
	// this path repeats bootstrap traffic on each reconnect (or aliases all hosts
	// under an empty cache key when caching is enabled).
	res := h.HandleDnsMsg(m, "", "")
	// 取一个 IPv4 地址
	for i := 0; i < len(res.Answer); i++ {
		if aRecord, ok := res.Answer[i].(*dns.A); ok {
			ip = append(net.IP(nil), aRecord.A...)
		}
	}
	// 选取最后一个（一般是备用，存活率高一些）
	if ip == nil {
		err = errors.New("no ipv4 address found")
	}

	h.logger.Printf("bootstrap LookupIP: %s %v --> %s %v", host, res.Answer, ip, err)
	return
}

// removeEDNS 清理请求中的 EDNS 客户端子网信息
func (h *Handler) removeEDNS(req *dns.Msg) {
	opt := req.IsEdns0()
	if opt == nil {
		return
	}

	// 过滤掉 EDNS Client Subnet 选项
	var newOptions []dns.EDNS0
	for _, option := range opt.Option {
		if _, ok := option.(*dns.EDNS0_SUBNET); !ok {
			// 保留非 ECS 的其他选项
			newOptions = append(newOptions, option)
		} else {
			h.logger.Printf("Removed EDNS Client Subnet from request")
		}
	}
	opt.Option = newOptions
}

func (h *Handler) exchange(req *dns.Msg) *dns.Msg {
	// 清理 EDNS 客户端子网信息
	h.removeEDNS(req)
	upstreams := h.matchedUpstreams(req)
	if len(upstreams) == 0 {
		return new(dns.Msg).SetRcode(req, dns.RcodeServerFailure)
	}
	type upstreamReply struct {
		msg      *dns.Msg
		fallback *model.ECSBlackholeFallback
	}
	exchange := func(ctx context.Context, up *model.Upstream, query *dns.Msg) upstreamReply {
		// Per-upstream report: racing losers may also repair their answers.
		report := &model.ECSBlackholeReport{}
		// Measure here: ExchangeContext reports no duration for pooled TCP/DoT
		// exchanges, which made DoT upstreams look instantaneous on the dashboard.
		started := time.Now()
		msg, _, err := up.ExchangeContext(model.WithECSBlackholeReport(ctx, report), query)
		elapsed := time.Since(started)
		valid := err == nil && validUpstreamReply(query, msg) && !msg.Truncated &&
			(msg.Rcode == dns.RcodeSuccess || msg.Rcode == dns.RcodeNameError)
		if h.stats != nil {
			var latency time.Duration
			if valid {
				latency = max(elapsed, time.Microsecond) // Zero means "no sample".
			}
			h.stats.RecordUpstreamQuery(up.Address, !valid && !errors.Is(err, context.Canceled), latency)
		}
		if !valid {
			return upstreamReply{}
		}
		return upstreamReply{msg, report.Fallback}
	}
	// Only the answer actually served counts as an ECS blackhole fix.
	served := func(reply upstreamReply) *dns.Msg {
		if reply.fallback != nil && h.stats != nil {
			f := reply.fallback
			h.stats.RecordECSBlackholeFallback(stats.ECSBlackholeEvent{Domain: f.Domain, Upstream: f.Upstream, Reason: f.Reason,
				BlackholeAddresses: f.BlackholeAddresses, PublicAddresses: f.PublicAddresses, Remembered: f.Remembered, QueryType: f.QueryType})
		}
		return reply.msg
	}
	// A single upstream cannot race: avoid a channel, worker and redundant copy.
	// Upstream.Exchange owns its ECS-controlled copy and never mutates req.
	if len(upstreams) == 1 {
		if reply := exchange(context.Background(), upstreams[0], req); reply.msg != nil {
			return served(reply)
		}
		return new(dns.Msg).SetRcode(req, dns.RcodeServerFailure)
	}
	// Racing workers retain private questions for validating late responses, even
	// if the caller modifies its request after the fastest response returns.
	// The winning answer ends the race; otherwise slow losers accumulate across
	// subsequent cache misses even after their clients have received an answer.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	replies := make(chan upstreamReply, len(upstreams))
	for _, upstream := range upstreams {
		query := req.Copy()
		go func(up *model.Upstream) { replies <- exchange(ctx, up, query) }(upstream)
	}
	for range upstreams {
		if reply := <-replies; reply.msg != nil {
			return served(reply)
		}
	}
	return new(dns.Msg).SetRcode(req, dns.RcodeServerFailure)
}

func upstreamCacheNamespace(upstreams []*model.Upstream) string {
	type policy struct {
		Address string
		Socks   bool
		Match   []string
		// omitempty keeps existing namespaces for upstreams without lists.
		MatchLists []string `json:",omitempty"`
		Priority   uint16   `json:",omitempty"`
		ECS        string
		// Pre-repair caches may hold ECS blackholes (e.g. 169.254.0.2),
		// so the repairing policy gets a fresh namespace. omitempty keeps the old
		// namespace for policies that cannot repair: no ECS, or repair disabled.
		ECSBlackholeRepair bool `json:",omitempty"`
	}
	policies := make([]policy, 0, len(upstreams))
	for _, up := range upstreams {
		policies = append(policies, policy{
			Address: up.Address, Socks: up.ProxyEnabled, Match: up.Match, MatchLists: up.MatchLists,
			Priority: up.Priority, ECS: up.EffectiveECS(),
			ECSBlackholeRepair: up.EffectiveECS() != "" && up.ECSBlackholeFallbackEnabled(),
		})
	}
	encoded, _ := json.Marshal(policies)
	// Cache namespaces isolate answers produced by different ECS and upstream policies.
	return fmt.Sprintf("ecs-v1:%x:", sha256.Sum256(encoded))
}

func getDnsRequestCacheKey(m *dns.Msg) string {
	return namespacedDNSCacheKey("", m)
}

func namespacedDNSCacheKey(namespace string, m *dns.Msg) string {
	var dnssec string
	if o := m.IsEdns0(); o != nil {
		// 区分 DNSSEC 请求，避免将非 DNSSEC 响应返回给需要 DNSSEC 的客户端
		if o.Do() {
			dnssec = "DO"
		}

	}
	// Preserve the persisted key format without fmt's interface boxing and parsing.
	name := strings.ToLower(model.GetDomainNameFromDnsMsg(m))
	var storage [384]byte // Policy namespace, DNS name and flags normally fit on the stack.
	key := storage[:0]
	key = append(key, namespace...)
	key = append(key, name...)
	key = append(key, '#')
	key = strconv.AppendUint(key, uint64(m.Question[0].Qtype), 10)
	key = append(key, '#')
	key = strconv.AppendUint(key, uint64(m.Question[0].Qclass), 10)
	key = append(key, '#')
	key = strconv.AppendBool(key, m.CheckingDisabled)
	key = append(key, '#')
	key = append(key, dnssec...)
	return string(key)
}

func getDnsResponseTtl(m *dns.Msg, maximum time.Duration) time.Duration {
	var ttl uint32
	if len(m.Answer) == 0 {
		// RFC 2308: negative answers are cacheable only with an SOA.
		for _, rr := range m.Ns {
			if soa, ok := rr.(*dns.SOA); ok {
				ttl = min(soa.Hdr.Ttl, soa.Minttl)
				break
			}
		}
	} else {
		ttl = m.Answer[0].Header().Ttl
		for _, rr := range m.Answer[1:] {
			ttl = min(ttl, rr.Header().Ttl)
		}
	}
	lifetime := min(time.Duration(ttl)*time.Second, maximum)
	for _, section := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range section {
			if sig, ok := rr.(*dns.RRSIG); ok {
				remaining := time.Until(time.Unix(int64(sig.Expiration), 0))
				if remaining < lifetime {
					lifetime = remaining
				}
			}
		}
	}
	return max(lifetime, 0)
}

// shouldCacheResponse 判断响应是否应该被缓存
func shouldCacheResponse(m *dns.Msg) bool {
	// 不缓存服务器错误响应
	if m.Rcode == dns.RcodeServerFailure {
		return false
	}

	// 不缓存格式错误的响应
	if m.Rcode == dns.RcodeFormatError {
		return false
	}

	// NXDOMAIN (域名不存在) 可以缓存，但时间较短（由 getDnsResponseTtl 控制）
	// NOERROR 和 NXDOMAIN 都可以缓存
	return m.Rcode == dns.RcodeSuccess || m.Rcode == dns.RcodeNameError
}

// validateResponse 验证 DNS 响应，防止缓存投毒
// 返回 true 表示响应有效，false 表示可能存在投毒风险
func validateResponse(req *dns.Msg, resp *dns.Msg, debugLogger logger.Logger) bool {
	// 1. 检查响应是否为空
	if resp == nil {
		return false
	}

	// 2. 检查请求和响应的问题数量
	if len(req.Question) == 0 || len(resp.Question) == 0 {
		return true // 如果没有问题部分，跳过验证（某些响应可能没有问题部分）
	}

	// 3. 验证域名匹配（不区分大小写）
	if !strings.EqualFold(req.Question[0].Name, resp.Question[0].Name) {
		debugLogger.Printf("DNS response validation failed: domain mismatch - request: %s, response: %s",
			req.Question[0].Name, resp.Question[0].Name)
		return false
	}

	// 4. 验证查询类型匹配
	if req.Question[0].Qtype != resp.Question[0].Qtype {
		debugLogger.Printf("DNS response validation failed: qtype mismatch - request: %d, response: %d",
			req.Question[0].Qtype, resp.Question[0].Qtype)
		return false
	}

	// 5. 验证查询类别匹配（通常都是 IN - Internet）
	if req.Question[0].Qclass != resp.Question[0].Qclass {
		debugLogger.Printf("DNS response validation failed: qclass mismatch - request: %d, response: %d",
			req.Question[0].Qclass, resp.Question[0].Qclass)
		return false
	}

	// 6. 验证 Answer 部分的域名（防止返回无关域名的记录）
	requestDomain := strings.ToLower(strings.TrimSuffix(req.Question[0].Name, "."))
	validDomains := make(map[string]bool)
	validDomains[requestDomain] = true

	// 第一遍：收集所有 CNAME 目标域名
	for _, answer := range resp.Answer {
		if answer.Header().Rrtype == dns.TypeCNAME {
			if cname, ok := answer.(*dns.CNAME); ok {
				cnameTarget := strings.ToLower(strings.TrimSuffix(cname.Target, "."))
				validDomains[cnameTarget] = true
			}
		}
	}

	// 第二遍：验证所有应答记录
	for _, answer := range resp.Answer {
		answerDomain := strings.ToLower(strings.TrimSuffix(answer.Header().Name, "."))

		// 检查应答记录的域名是否在有效域名列表中
		if !validDomains[answerDomain] {
			// 对于 CNAME 记录，域名必须是请求域名
			if answer.Header().Rrtype == dns.TypeCNAME {
				if answerDomain != requestDomain {
					debugLogger.Printf("DNS response validation failed: CNAME domain mismatch - request: %s, CNAME: %s",
						requestDomain, answerDomain)
					return false
				}
			} else {
				// 对于其他记录类型，记录警告但不拒绝（某些服务器可能返回额外记录）
				debugLogger.Printf("DNS response validation warning: answer domain not in valid chain - request: %s, answer: %s (type: %d)",
					requestDomain, answerDomain, answer.Header().Rrtype)
			}
		}
	}

	// 7. 检查 TTL 值的合理性（防止异常的 TTL 值）
	for _, answer := range resp.Answer {
		ttl := answer.Header().Ttl
		// TTL 不应该超过 7 天（604800 秒）
		if ttl > 604800 {
			debugLogger.Printf("DNS response validation warning: suspiciously high TTL: %d seconds for %s",
				ttl, answer.Header().Name)
		}
	}

	return true
}

// HandleDnsMsg 处理 DNS 查询的核心逻辑（支持缓存和统计）
// clientIP 和 domain 用于统计，如果为空则自动从请求中提取 domain
func (h *Handler) HandleDnsMsg(req *dns.Msg, clientIP, domain string) *dns.Msg {
	resp := h.resolveDnsMsg(req, clientIP, domain)
	// dnsmasq 防重绑定会把含私有地址的应答变成空应答，客户端只看到解析失败，
	// dnsmasq 默认也不记日志。在出口统一检查（含缓存命中与自定义记录），
	// 每次返回都计数，才能找出需要加入 rebind_domain 白名单的域名。
	if h.stats != nil && req != nil && len(req.Question) == 1 && model.AnswerHasDnsmasqRebindAddress(resp) {
		if domain == "" {
			domain = req.Question[0].Name
		}
		h.stats.RecordPrivateAnswerQuery(clientIP, domain)
	}
	return resp
}

func (h *Handler) resolveDnsMsg(req *dns.Msg, clientIP, domain string) *dns.Msg {
	if req == nil {
		return new(dns.Msg).SetRcodeFormatError(new(dns.Msg))
	}
	h.logger.Printf("nbdns::request %+v\n", req)

	// 所有进入核心处理流程的请求都计入总查询数。
	if h.stats != nil {
		h.stats.RecordQuery()
	}
	// 提取域名（如果未提供）。域名榜单要等过滤结果确定后再分类记录。
	if domain == "" && len(req.Question) > 0 {
		domain = req.Question[0].Name
	}
	if req.Response || req.Opcode != dns.OpcodeQuery || len(req.Question) != 1 {
		return new(dns.Msg).SetRcodeFormatError(req)
	}
	// Local overrides take precedence over filtering and caches. A configured
	// owner is never forwarded, including queries for types absent locally.
	if records, exists := h.customRecords[strings.ToLower(dns.Fqdn(req.Question[0].Name))]; exists && req.Question[0].Qclass == dns.ClassINET {
		resp := new(dns.Msg).SetReply(req)
		resp.RecursionAvailable = true
		for _, rr := range records {
			if req.Question[0].Qtype == dns.TypeANY || rr.Header().Rrtype == req.Question[0].Qtype || rr.Header().Rrtype == dns.TypeCNAME {
				resp.Answer = append(resp.Answer, dns.Copy(rr))
			}
		}
		if h.stats != nil {
			h.stats.RecordClientQuery(clientIP, domain)
		}
		setResponseEDNS(req, resp)
		return resp
	}
	if h.filter != nil && h.filter.Blocked(req.Question[0].Name) {
		if h.stats != nil {
			h.stats.RecordBlockedQuery(clientIP, domain)
		}
		resp := new(dns.Msg).SetRcode(req, dns.RcodeNameError)
		resp.RecursionAvailable = true
		// 不带 SOA 的 NXDOMAIN 按 RFC 2308 不能被负缓存，前面的 dnsmasq 会把
		// 客户端每次重试都转发过来（SDK 上报被拦后会持续重试）。必须保留 SOA。
		resp.Ns = []dns.RR{blockedSOA(req.Question[0].Name)}
		setResponseEDNS(req, resp)
		return resp
	}
	if h.stats != nil {
		h.stats.RecordClientQuery(clientIP, domain)
	}
	h.removeEDNS(req)

	// 检查缓存
	var cacheKey string
	var respCache *dns.Msg
	if h.builtInCache != nil {
		cacheKey = namespacedDNSCacheKey(h.cacheNamespace, req)
		v, ok := h.builtInCache.Get(cacheKey)
		if ok {
			respCache = v.Msg.Copy()
			if v.Expires.After(time.Now()) {
				if h.stats != nil {
					h.stats.RecordCacheHit()
				}
				msg := replyUpdateTtl(req, respCache, uint32(time.Until(v.Expires).Seconds()))
				setResponseEDNS(req, msg)
				h.maybePrefetch(req, cacheKey, v)
				return msg
			}
		}
		// 过期条目只作上游失败时的降级，本次仍回源，记为未命中（曾被记成命中，虚高命中率）。
		if h.stats != nil {
			h.stats.RecordCacheMiss()
		}
	}

	// 从上游获取响应；近期失败过的查询在退避窗口内直接失败，不再打扰上游（RFC 9520）。
	failureKey := cacheKey
	if failureKey == "" {
		failureKey = namespacedDNSCacheKey(h.cacheNamespace, req)
	}
	var outcome upstreamOutcome
	switch {
	case h.failureCached(failureKey):
		outcome = upstreamOutcome{new(dns.Msg).SetRcode(req, dns.RcodeServerFailure), stats.FailureReasonCachedFailure}
	case staleUsable(req, respCache):
		// RFC 8767: an expired answer exists, so a slow upstream must not keep
		// the client waiting beyond the client timeout (see serve_stale.go).
		var stale *dns.Msg
		if outcome, stale = h.resolveWithStaleFallback(req, cacheKey, failureKey, respCache); stale != nil {
			return stale
		}
	default:
		resp, overloaded := h.resolveCacheMiss(req, cacheKey)
		outcome = upstreamOutcome{resp, h.noteUpstreamOutcome(req, failureKey, resp, overloaded)}
	}
	resp := outcome.resp

	if resp.Rcode == dns.RcodeServerFailure {
		if h.stats != nil {
			h.stats.RecordFailedQuery(clientIP, domain, outcome.reason)
		}
		// 上游失败时用过期缓存兜底（RFC 8767），DNSSEC 客户端除外。
		if staleUsable(req, respCache) {
			return h.staleReply(req, respCache)
		}
	}
	restoreReplyMeta(req, resp)
	h.logger.Printf("nbdns::resp: %+v\n", resp)
	setResponseEDNS(req, resp)
	return resp
}

// failureReason explains a SERVFAIL for the failed-domain ranking. exchange only
// answers SERVFAIL after every matched upstream failed, so naming the matched
// upstreams identifies the failing ones without tracking racing losers.
func (h *Handler) failureReason(req *dns.Msg, overloaded bool) string {
	if overloaded {
		return stats.FailureReasonOverload
	}
	upstreams := h.matchedUpstreams(req)
	if len(upstreams) == 0 {
		return stats.FailureReasonNoUpstream
	}
	addresses := make([]string, len(upstreams))
	for i, up := range upstreams {
		addresses[i] = up.Address
	}
	return strings.Join(addresses, ", ")
}

func restoreReplyMeta(req, resp *dns.Msg) {
	resp.Id = req.Id
	resp.Response = true
	resp.RecursionDesired = req.RecursionDesired
	resp.CheckingDisabled = req.CheckingDisabled
	// Responses are private copies. Reuse their question storage, never the request's.
	if cap(resp.Question) > 0 {
		resp.Question = resp.Question[:1]
		resp.Question[0] = req.Question[0]
	} else {
		resp.Question = []dns.Question{req.Question[0]}
	}
}

func setResponseEDNS(req, resp *dns.Msg) {
	// OPT is transaction metadata (RFC 6891); do not reuse an upstream OPT.
	// The response belongs to this request; compact in place and release discarded
	// references so the backing slice does not retain stale records.
	originalExtras := resp.Extra
	extras := originalExtras[:0]
	for _, rr := range resp.Extra {
		if rr.Header().Rrtype != dns.TypeOPT {
			extras = append(extras, rr)
		}
	}
	clear(originalExtras[len(extras):])
	resp.Extra = extras
	if opt := req.IsEdns0(); opt != nil {
		resp.SetEdns0(min(opt.UDPSize(), 1232), opt.Do())
	}
}

func validUpstreamReply(req, resp *dns.Msg) bool {
	return resp != nil && resp.Response && resp.Id == req.Id && resp.Opcode == req.Opcode &&
		len(resp.Question) == 1 && strings.EqualFold(resp.Question[0].Name, req.Question[0].Name) &&
		resp.Question[0].Qtype == req.Question[0].Qtype && resp.Question[0].Qclass == req.Question[0].Qclass
}

// extractClientIPFromDNS 从 DNS 请求中提取客户端 IP
// 优先级：EDNS Client Subnet > RemoteAddr
func extractClientIPFromDNS(w dns.ResponseWriter, req *dns.Msg) string {
	// 1. 优先检查 EDNS Client Subnet (ECS)
	// ECS 是 DNS 协议标准，用于传递真实客户端 IP
	if opt := req.IsEdns0(); opt != nil {
		for _, option := range opt.Option {
			if ecs, ok := option.(*dns.EDNS0_SUBNET); ok {
				// ECS 中的 Address 就是客户端真实 IP
				return ecs.Address.String()
			}
		}
	}

	// 2. 从 RemoteAddr 获取
	var clientIP string
	if addr := w.RemoteAddr(); addr != nil {
		if udpAddr, ok := addr.(*net.UDPAddr); ok {
			clientIP = udpAddr.IP.String()
		} else if tcpAddr, ok := addr.(*net.TCPAddr); ok {
			clientIP = tcpAddr.IP.String()
		}
	}

	return clientIP
}

func (h *Handler) HandleRequest(w dns.ResponseWriter, req *dns.Msg) {
	// 提取客户端 IP
	clientIP := extractClientIPFromDNS(w, req)

	// 提取域名
	var domain string
	if len(req.Question) > 0 {
		domain = req.Question[0].Name
	}

	// 调用核心处理逻辑
	resp := h.HandleDnsMsg(req, clientIP, domain)
	resp.Compress = true // Smaller replies for every transport; see truncateUDP.
	if _, ok := w.RemoteAddr().(*net.UDPAddr); ok {
		truncateUDP(req, resp)
	}

	// 写入响应
	if err := w.WriteMsg(resp); err != nil {
		h.logger.Printf("WriteMsg error: %+v", err)
	}
}

func truncateUDP(req, resp *dns.Msg) {
	size := dns.MinMsgSize
	if opt := req.IsEdns0(); opt != nil {
		size = min(int(opt.UDPSize()), 1232)
	}
	resp.Truncate(size)
	// Truncate disables compression when the reply fits. dnsmasq queries with
	// EDNS 1232 but relays to non-EDNS clients: a large uncompressed CDN answer
	// (2 CNAMEs + 8 A, more than twice its compressed size) then becomes an
	// empty TC reply. Always compress.
	resp.Compress = true
}

// uniqueAnswer 去除重复的 DNS 资源记录
// 基于域名、类型和记录数据进行去重，比字符串分割更高效和可靠
// Close properly shuts down the cache
func (h *Handler) Close() error {
	h.backgroundMu.Lock()
	h.closing = true
	h.backgroundMu.Unlock()
	h.background.Wait()
	if h.builtInCache != nil && !h.borrowedCache {
		return h.builtInCache.Close()
	}
	return nil
}

// GetCacheStats returns cache statistics
func (h *Handler) GetCacheStats() string {
	if h.builtInCache != nil {
		return h.builtInCache.Stats()
	}
	return "Cache disabled"
}

// replyUpdateTtl 准备缓存响应以发送给客户端，执行必要的修正：
// 1. 设置正确的 Message ID（通过 SetReply）
// 2. 更新所有 RR 的 TTL 为剩余时间（最低 0）
// 3. 调整 OPT RR 的 UDP size 为客户端请求的值
// 4. 清除 ECS Scope Length（标记为缓存答案）
// 5. 检查过期的 RRSIG 并移除
func replyUpdateTtl(req *dns.Msg, resp *dns.Msg, ttl uint32) *dns.Msg {
	now := time.Now().Unix()

	// 辅助函数：更新 RR 列表的 TTL，并检测过期 RRSIG
	updateRRs := func(rrs []dns.RR) []dns.RR {
		// Only called on a private cached-message copy; shared cache entries stay immutable.
		validRRs := rrs[:0]
		for _, rr := range rrs {
			header := rr.Header()
			if header == nil {
				continue
			}

			// 检查 RRSIG 是否过期
			if rrsig, ok := rr.(*dns.RRSIG); ok {
				if rrsig.Expiration > 0 && uint32(now) > rrsig.Expiration {
					// RRSIG 已过期，跳过这条记录
					continue
				}
			}

			// 更新 TTL（最低为 0）
			header.Ttl = min(header.Ttl, ttl)
			validRRs = append(validRRs, rr)
		}
		clear(rrs[len(validRRs):])
		return validRRs
	}

	// 更新所有部分的 TTL 并移除过期 RRSIG
	resp.Answer = updateRRs(resp.Answer)
	resp.Ns = updateRRs(resp.Ns)

	// Extra 部分需要特殊处理 OPT RR
	originalExtra := resp.Extra
	validExtra := originalExtra[:0]
	var reqOpt *dns.OPT
	if reqOpt = req.IsEdns0(); reqOpt != nil {
		// 客户端有 EDNS0，获取其 UDP size
	}

	for _, rr := range resp.Extra {
		if opt, ok := rr.(*dns.OPT); ok {
			// 处理 OPT RR
			if reqOpt != nil {
				// 使用客户端请求的 UDP size
				opt.SetUDPSize(reqOpt.UDPSize())
			}

			// 清除 ECS Scope Length
			for i, option := range opt.Option {
				if ecs, ok := option.(*dns.EDNS0_SUBNET); ok {
					// 将 Scope Length 设为 0，表示这是缓存答案
					ecs.SourceScope = 0
					opt.Option[i] = ecs
				}
			}
			validExtra = append(validExtra, opt)
		} else {
			// 非 OPT RR，正常更新 TTL 和检查 RRSIG
			header := rr.Header()
			if header != nil {
				if rrsig, ok := rr.(*dns.RRSIG); ok {
					if rrsig.Expiration > 0 && uint32(now) > rrsig.Expiration {
						continue // 跳过过期的 RRSIG
					}
				}
				header.Ttl = min(header.Ttl, ttl)
			}
			validExtra = append(validExtra, rr)
		}
	}
	clear(originalExtra[len(validExtra):])
	resp.Extra = validExtra

	// SetReply resets RCODE to NOERROR; preserve the cached response.
	restoreReplyMeta(req, resp)
	return resp
}
