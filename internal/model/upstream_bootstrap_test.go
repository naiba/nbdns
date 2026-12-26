package model

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/naiba/nbdns/pkg/logger"
)

func TestFailedBootstrapDoesNotDialUnspecifiedAddress(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	up := &Upstream{Address: "tcp://resolver.invalid:" + port}
	up.Init(&Config{Timeout: 1}, logger.New(false))
	lookupErr := errors.New("bootstrap lookup failed")
	up.InitConnectionPool(func(string, uint16) ([]net.IP, error) { return nil, lookupErr })
	conn, err := up.dialUpstreamContext(context.Background(), "tcp", up.hostAndPort)
	if conn != nil {
		_ = conn.Close()
		t.Error("failed bootstrap unexpectedly opened a connection")
	}
	if !errors.Is(err, lookupErr) {
		t.Fatalf("lost bootstrap failure: %v", err)
	}
}

func TestBootstrapIPv6AndFallback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fail6 bool
		want  string
	}{
		{"healthy", false, "[::1]:53"}, {"unreachable", true, "127.0.0.1:53"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(host string, qtype uint16) ([]net.IP, error) {
				if qtype == dns.TypeAAAA {
					return []net.IP{net.IPv6loopback}, nil
				}
				return []net.IP{net.IPv4(127, 0, 0, 1)}, nil
			}
			got, err := tryUpstream(t.Context(), lookup, "resolver.test:53", func(ctx context.Context, address string) (string, error) {
				if tc.fail6 && address == "[::1]:53" {
					return "", errors.New("unreachable")
				}
				return address, nil
			}, nil)
			if err != nil || got != tc.want {
				t.Fatalf("%q %v", got, err)
			}
		})
	}
}

func TestBootstrapSlowIPv6DoesNotBlockIPv4(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stopped := make(chan struct{})
	lookup := func(_ string, qtype uint16) ([]net.IP, error) {
		if qtype == dns.TypeAAAA {
			return []net.IP{net.IPv6loopback}, nil
		}
		return []net.IP{net.IPv4(127, 0, 0, 1)}, nil
	}
	got, err := tryUpstream(ctx, lookup, "resolver.test:53", func(ctx context.Context, address string) (string, error) {
		if address == "[::1]:53" {
			defer close(stopped)
			<-ctx.Done()
			return "", ctx.Err()
		}
		return address, nil
	}, nil)
	if err != nil || got != "127.0.0.1:53" {
		t.Fatalf("%s %v", got, err)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("losing dial not canceled")
	}
}
