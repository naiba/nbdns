package handler

import (
	"time"

	"github.com/miekg/dns"

	"github.com/naiba/nbdns/internal/stats"
)

// Serving stale data, as RFC 8767 and enterprise resolvers do (Unbound
// serve-expired-client-timeout, BIND stale-answer-client-timeout): an expired
// answer is never preferred over a working upstream. It is used only when the
// upstream has not answered within the client timeout, or failed; the upstream
// answer then still refreshes the cache. Answering stale data immediately
// ("optimistic caching") was deliberately not adopted: records such as DDNS
// names would be served outdated even while upstreams are healthy.
const (
	staleClientTimeout = 1800 * time.Millisecond // RFC 8767 section 5
	staleAnswerTTL     = 30                      // Seconds, RFC 8767 section 4
	staleMaxAge        = 24 * time.Hour          // Like Unbound serve-expired-ttl; RFC 8767 suggests 1-3 days
)

// staleUsable reports whether an expired entry may be served to this client.
// DNSSEC clients (DO or CD) never receive stale data.
func staleUsable(req, stale *dns.Msg) bool {
	return stale != nil && len(stale.Answer) > 0 && !req.CheckingDisabled && (req.IsEdns0() == nil || !req.IsEdns0().Do())
}

func (h *Handler) staleReply(req, stale *dns.Msg) *dns.Msg {
	if h.stats != nil {
		h.stats.RecordStaleAnswer()
	}
	msg := replyUpdateTtl(req, stale, staleAnswerTTL)
	msg.AuthenticatedData = false
	setResponseEDNS(req, msg)
	return msg
}

type upstreamOutcome struct {
	resp   *dns.Msg
	reason string // Failure reason when resp is SERVFAIL
}

// noteUpstreamOutcome updates the failure cache and explains a failure.
func (h *Handler) noteUpstreamOutcome(req *dns.Msg, failureKey string, resp *dns.Msg, overloaded bool) string {
	if resp.Rcode != dns.RcodeServerFailure {
		h.forgetFailure(failureKey)
		return ""
	}
	reason := h.failureReason(req, overloaded)
	// Overload and missing upstreams are local conditions, not upstream failures.
	if !overloaded && reason != stats.FailureReasonNoUpstream {
		h.rememberFailure(failureKey)
	}
	return reason
}

// resolveWithStaleFallback resolves upstream but returns stale (served=true)
// when the upstream has not answered within the client timeout. The upstream
// exchange continues in the background and refreshes the cache; Close waits for it.
func (h *Handler) resolveWithStaleFallback(req *dns.Msg, cacheKey, failureKey string, stale *dns.Msg) (outcome upstreamOutcome, staleReply *dns.Msg) {
	h.backgroundMu.Lock()
	if h.closing {
		h.backgroundMu.Unlock()
		resp, overloaded := h.resolveCacheMiss(req, cacheKey)
		return upstreamOutcome{resp, h.noteUpstreamOutcome(req, failureKey, resp, overloaded)}, nil
	}
	h.background.Add(1)
	h.backgroundMu.Unlock()

	// The caller keeps using req after a stale reply; the exchange gets its own copy.
	query := req.Copy()
	done := make(chan upstreamOutcome, 1)
	go func() {
		defer h.background.Done()
		resp, overloaded := h.resolveCacheMiss(query, cacheKey)
		done <- upstreamOutcome{resp, h.noteUpstreamOutcome(query, failureKey, resp, overloaded)}
	}()
	timer := time.NewTimer(h.staleClientTimeout)
	defer timer.Stop()
	select {
	case outcome = <-done:
		return outcome, nil
	case <-timer.C:
		return upstreamOutcome{}, h.staleReply(req, stale)
	}
}
