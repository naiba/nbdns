package model

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/miekg/dns"
	"github.com/naiba/nbdns/pkg/logger"
)

func TestIPv6ServerAddresses(t *testing.T) {
	for _, raw := range []string{"udp://[::1]:53", "tcp://[2001:db8::53]:5353", "tcp-tls://[::1]:853", "https://[::1]/dns-query"} {
		up := Upstream{Address: raw}
		if err := up.Init(&Config{}, logger.New(false)); err != nil || net.ParseIP(up.host) == nil {
			t.Errorf("invalid host for %s: %s %v", raw, up.host, err)
		}
	}
	for _, raw := range []string{"udp://::1:53", "tcp://[::1]", "tcp://[::1]:65536", "https://2001:db8::53/dns-query", "https://[bad]:443/dns-query"} {
		up := Upstream{Address: raw}
		if err := up.Init(&Config{}, logger.New(false)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestDoHOverIPv6KeepsCertificateHostname(t *testing.T) {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com:"+port || r.TLS.ServerName != "example.com" || r.ProtoMajor != 2 {
			t.Errorf("host=%s SNI=%s protocol=%s", r.Host, r.TLS.ServerName, r.Proto)
		}
		b, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("dns"))
		q := new(dns.Msg)
		if err != nil || q.Unpack(b) != nil {
			http.Error(w, "bad DNS request", 400)
			return
		}
		reply := new(dns.Msg).SetReply(q)
		reply.Answer = []dns.RR{&dns.AAAA{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 60}, AAAA: net.IPv6loopback}}
		wire, _ := reply.Pack()
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(wire)
	}))
	server.Listener.Close()
	server.Listener = l
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	old := http.DefaultTransport
	transport := old.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	http.DefaultTransport = transport
	defer func() { http.DefaultTransport = old }()
	up := Upstream{Address: "https://example.com:" + port + "/dns-query"}
	if err := up.Init(&Config{Timeout: 3}, logger.New(false)); err != nil {
		t.Fatal(err)
	}
	up.InitConnectionPool(func(host string, qtype uint16) ([]net.IP, error) {
		if host == "example.com" && qtype == dns.TypeAAAA {
			return []net.IP{net.IPv6loopback}, nil
		}
		return nil, nil
	})
	q := new(dns.Msg).SetQuestion("ipv6.example.", dns.TypeAAAA)
	resp, _, err := up.Exchange(q)
	if err != nil || len(resp.Answer) != 1 || !resp.Answer[0].(*dns.AAAA).AAAA.Equal(net.IPv6loopback) {
		t.Fatalf("DoH reply %v err=%v", resp, err)
	}
}
