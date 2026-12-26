package model

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/miekg/dns"
)

// BootstrapLookup returns all usable addresses of one record type. A and
// AAAA have distinct TTLs and share the ordinary per-question DNS cache.
type BootstrapLookup func(host string, qtype uint16) ([]net.IP, error)

// Resolve both families concurrently. Give IPv6 a short head start, but
// never let an unresponsive lookup or route consume the other family's budget.
// For UDP, success means receiving a reply, not merely opening a socket.
func tryUpstream[T any](ctx context.Context, lookup BootstrapLookup, address string,
	attempt func(context.Context, string) (T, error), discard func(T)) (T, error) {
	var zero T
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return zero, err
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if _, err := netip.ParseAddr(host); lookup == nil || err == nil {
		return attempt(ctx, address)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		value T
		err   error
	}
	results := make(chan result)
	v6Done := make(chan struct{})
	run := func(qtype uint16) (T, error) {
		ips, err := lookup(host, qtype)
		if err != nil {
			return zero, fmt.Errorf("bootstrap %s: %w", dns.TypeToString[qtype], err)
		}
		if len(ips) == 0 {
			return zero, fmt.Errorf("bootstrap: no %s address for %s", dns.TypeToString[qtype], host)
		}
		if qtype == dns.TypeA {
			delay := 200 * time.Millisecond
			if deadline, ok := ctx.Deadline(); ok {
				delay = min(delay, time.Until(deadline)/2)
			}
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-v6Done:
			case <-timer.C:
			}
		}
		var lastErr error
		for i, ip := range ips {
			if err := ctx.Err(); err != nil {
				return zero, err
			}
			if ip.To16() == nil || ip.IsUnspecified() {
				lastErr = fmt.Errorf("invalid bootstrap address for %s", host)
				continue
			}
			tryCtx := ctx
			var stop context.CancelFunc
			if deadline, ok := ctx.Deadline(); ok && len(ips)-i > 1 {
				tryCtx, stop = context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(ips)-i))
			}
			value, err := attempt(tryCtx, net.JoinHostPort(ip.String(), port))
			if stop != nil {
				stop()
			}
			if err == nil {
				return value, nil
			}
			lastErr = err
		}
		return zero, lastErr
	}
	for _, kind := range []uint16{dns.TypeAAAA, dns.TypeA} {
		go func() {
			value, err := run(kind)
			if kind == dns.TypeAAAA && err != nil {
				close(v6Done)
			}
			select {
			case results <- result{value, err}:
			case <-ctx.Done():
				if err == nil && discard != nil {
					discard(value)
				}
			}
		}()
	}
	var failures []error
	for range 2 {
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case res := <-results:
			if res.err == nil {
				return res.value, nil
			}
			failures = append(failures, res.err)
		}
	}
	return zero, errors.Join(failures...)
}
