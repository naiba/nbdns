# v2.6.0 — Serving stale answers when upstreams are slow (RFC 8767)

No configuration migration is required. Existing installations with automatic updates may install this release and restart.

## Changes

- When a query has an expired cached answer and the upstream has not answered within 1.8 seconds, nbdns now serves the expired answer with a 30-second TTL instead of keeping the client waiting, as RFC 8767 recommends and Unbound (`serve-expired-client-timeout`) and BIND (`stale-answer-client-timeout`) do. The upstream exchange continues in the background and refreshes the cache when it answers. Previously expired answers were served only after every upstream failed, so a slow upstream delayed clients up to the full timeout.
- Expired answers are never preferred over a working upstream: answering them immediately ("optimistic caching") is deliberately not offered, so short-TTL records such as DDNS names stay accurate while upstreams respond. DNSSEC queries (DO or CD) never receive expired answers, as before.
- Expired answers served on upstream failure now carry a 30-second TTL (RFC 8767) instead of 12 seconds.
- Expired answers are retained for one day (like Unbound's `serve-expired-ttl`) instead of one hour, so longer upstream outages still have answers to fall back on. Persistent cache disk usage grows accordingly; entries are still purged by Badger's TTL handling.
- The dashboard and `/api/stats` count expired answers served (`stale`) for the last 24 hours and in total.

## Validation

Tests cover a slow upstream answered from the expired entry after the client timeout with the cache refreshed afterwards, a timely upstream answer winning, waiting for the upstream when no expired entry exists, no expired answers for DNSSEC queries, Close waiting for the background exchange, the one-day retention, and persistence of the new counters. Local release checks run `go test -race ./...`, `go vet ./...`, `go build ./...` and the 32-bit CI targets.
