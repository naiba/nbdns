# v2.10.0 — Dual-stack upstreams

NbDNS can now reach an upstream whose hostname has only AAAA records. To pin a resolver to IPv6 while keeping its certificate hostname, add a local AAAA record for the name in the upstream URL.

```json
{
  "serve_addr": "[::1]:8853",
  "web_addr": "[::1]:8854",
  "upstreams": [
    {"address": "https://dns.google/dns-query"}
  ],
  "custom_records": [
    {"name": "dns.google", "type": "AAAA", "value": "2001:4860:4860::8888", "ttl": 300}
  ]
}
```

- Bootstrap queries A and AAAA in parallel and caches each record type independently. It tries multiple addresses within each family. IPv4 starts after at most 200 ms or as soon as IPv6 fails.
- UDP waits for a reply before choosing an address and retries truncated replies over TCP. TCP, DoT and DoH support IPv6 SOCKS5 endpoints. DoT and DoH still verify the original certificate hostname.
- Use brackets for IPv6 addresses with ports, such as `tcp://[2001:db8::53]:53`. The dashboard displays the complete IPv6 address.
- Existing v2 configurations need no migration. Listener addresses stay as configured. Automatic updates may restart the service.
