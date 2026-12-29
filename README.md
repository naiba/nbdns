# NbDNS

[![release](https://img.shields.io/github/v/release/naiba/nbdns?color=brightgreen&label=NbDNS&style=for-the-badge&logo=github)](https://github.com/naiba/nbdns/releases)

:seal: A DNS relay with upstream racing, domain-based upstream routing and caching, with a built-in management dashboard. A lightweight alternative to AdGuard Home.

[中文说明](README_zh.md)

![Screenshot](./doc/screenshot.png)

## Quick Start

1. Download the latest release from [releases](https://github.com/naiba/nbdns/releases)
2. Create config file `data/config.json` (see example below)
3. Run `./nbdns` (`./nbdns -version` only prints the version; a second instance exits with code 1 if the DNS port is taken, before touching `data/`)
4. Visit `http://localhost:8854` for the monitoring dashboard
5. DNS TCP/UDP `127.0.0.1:8853`, DoH `http://localhost:8854/dns-query`

**Directory structure:**
```
|- nbdns
|- data
   |- config.json
```

**Test commands:**
```bash
dig @127.0.0.1 -p 8853 www.baidu.com
dig @127.0.0.1 -p 8853 www.google.com
```
[dig](https://help.dyn.com/how-to-use-binds-dig-tool/) tool for Windows

## Configuration Example

Complete configuration JSON Schema: [data/config.schema.json](data/config.schema.json). Editors can reference it using `$schema`; runtime does not automatically perform JSON Schema validation.

```json
{
  "serve_addr": "127.0.0.1:8853",
  "web_addr": "0.0.0.0:8854",
  "ecs": "198.51.100.0/24",
  "timeout": 4,
  "built_in_cache": true,
  "socks_proxy": "192.0.2.254:1080",
  "bootstrap": [
    {"address": "tcp-tls://8.8.8.8:853", "proxy_enabled": true, "ecs": ""}
  ],
  "upstreams": [
    {"address": "tcp-tls://dns.example:853", "proxy_enabled": true},
    {"address": "https://user:pass@doh.example.com/dns-query", "match": ["internal.example", ".internal.example"], "priority": 10, "ecs": ""}
  ],
  "doh_server": {
    "username": "admin",
    "password": "secret"
  },
  "filter_lists": ["ads.txt", "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts"],
  "filter_update_interval_hours": 24
}
```

### Configuration Reference

| Field            | Description                                                         | Default        |
| ---------------- | ------------------------------------------------------------------- | -------------- |
| `serve_addr`     | DNS service listen address                                          | Required       |
| `web_addr`       | Web dashboard and DoH service port                                  | `0.0.0.0:8854` |
| `web_auth` | Dashboard HTTP Basic authentication `{"username": "...", "password": "..."}` (DoH keeps `doh_server`) | Optional |
| `web_allowed_hosts` | Extra host names the dashboard may be opened by (e.g. behind a reverse proxy) | `[]` |
| `auto_update` | Install new releases automatically; `false` leaves only manual installation from the dashboard | `true` |
| `client_name_server` | DNS server answering PTR queries for LAN clients (usually the DHCP server, e.g. `192.0.2.1`), used to show device names | Optional |
| `ecs` | Global ECS CIDR inherited by upstreams | Empty (no ECS) |
| `ecs_blackhole_fallback` | Retry ECS answers containing special-use addresses (e.g. `169.254.0.2`) or REFUSED without ECS | `true` |
| `timeout`        | Upstream timeout in seconds                                         | `4`            |
| `max_concurrent_queries` | Maximum pending cache misses, including coalesced waiters; overload returns SERVFAIL or eligible stale cache | `64` |
| `max_active_connections` | Maximum active connections per TCP/DoT pool or DoH upstream | `50` |
| `max_idle_connections` | Maximum idle connections per TCP/DoT pool or DoH upstream | `20` |
| `built_in_cache` | Enable persistent Badger cache and in-memory hot cache              | `false`        |
| `cache_max_ttl` | Maximum time in seconds an answer stays fresh in the cache; shorter DNS TTLs are always honored | `86400` |
| `socks_proxy`    | SOCKS5 proxy address                                                | Optional       |
| `bootstrap` | IP-addressed DNS servers for upstream hostnames without local A or AAAA overrides | As needed |
| `upstreams`      | Upstream DNS list                                                   | Required       |
| `doh_server`     | DoH server configuration                                           | Optional       |
| `custom_records` | Local DNS overrides, before filters, caches and upstreams | `[]` |
| `filter_lists`   | Local files or HTTPS subscription URLs (multiple supported)          | Optional       |
| `filter_update_interval_hours` | Refresh interval in hours; `-1` disables periodic refresh | `24` |

**Upstream DNS options:**
- `ecs`: Upstream ECS CIDR; omitted or `null` inherits the global setting, `""` disables ECS, and a CIDR overrides it.
- `proxy_enabled`: Connect through SOCKS5 proxy
- `priority`: Integer from 0 to 65535, default 0. Higher values win.
- `match`: Match domain names or suffixes, ignoring case.
- `match_lists`: Domain list subscriptions (HTTPS) or files under `data/`, combined with `match`

**Domain matching rules:**
- `.` matches all domains
- `a.com` matches only a.com
- `.a.com` matches a.a.com, c.a.com, e.d.a.com, etc.

Bootstrap and ordinary queries share one in-memory hot cache and one persistent Badger cache, both controlled by `built_in_cache`; disabling it disables caching for both. Unexpired disk entries remain reusable after restart. Cache keys distinguish upstream and ECS policies; matching policies can reuse each other’s answers. Entries follow DNS TTLs, capped by `cache_max_ttl` (one day by default, like Unbound); records with shorter TTLs, such as DDNS names, expire on time. Expired answers follow RFC 8767, like Unbound's `serve-expired-client-timeout`: they are never preferred over a working upstream, and are served (with a 30-second TTL) only when the upstream has not answered within 1.8 seconds or every upstream failed; a late upstream answer still refreshes the cache. Expired answers are kept for one day and never served to DNSSEC (DO or CD) queries. Answering expired data immediately ("optimistic caching") is deliberately not offered, so short-TTL records such as DDNS names stay accurate while upstreams work. A cache hit in the last tenth of an entry's lifetime (lifetimes of at least 10 seconds) refreshes it in the background (prefetch), so frequently queried names rarely miss; prefetching yields to client queries when `max_concurrent_queries` is reached. When every upstream fails, the failure is cached as RFC 9520 recommends: for 5 seconds, doubling with each consecutive failure of the same query up to 60 seconds, and cleared by the next success. Clients retrying meanwhile receive SERVFAIL (or a stale answer when one is cached) without new upstream queries. Overload rejections are not cached, and bootstrap lookups of upstream hostnames are always retried. The cache hit rate counts only queries that consult the cache: blocked queries and custom records are excluded, and an expired entry counts as a miss. Zero-TTL answers and failures are not written to cache; negative answers with an SOA follow their negative TTL. Concurrent duplicate lookups are still coalesced.

Bootstrap and ordinary DNS queries share `custom_records`, checked before caches and upstream requests. For example, to pin Google DNS:

```json
{
  "custom_records": [
    {"name":"dns.google","type":"A","value":"8.8.8.8","ttl":300}
  ]
}
```

Keep `tcp-tls://dns.example:853` or `https://dns.google/dns-query` as the upstream address to preserve TLS hostname verification and HTTP Host. Bootstrap queries A and AAAA concurrently and caches each type separately. IPv6 gets a 200 ms head start. IPv4 can start earlier if no IPv6 address is available or the IPv6 connection fails. Pin an upstream with A, AAAA or both. A local name never falls through to public DNS, and CNAME-only overrides are not followed recursively.

Use `[::1]:8853` and `[::1]:8854` for local IPv6 DNS and web access. On dual-stack systems, `:8853` and `:8854` listen on all interfaces. Restrict inbound access accordingly. IPv6 examples include `udp://[2001:db8::53]:53`, `tcp://[2001:db8::53]:53` and SOCKS5 at `[::1]:1080`. A literal DoT or DoH address requires a certificate valid for that IP.

### Queries and ECS

Only the highest-priority upstreams in the selected group race; the first complete, question-matching NOERROR or NXDOMAIN response wins. Network errors, truncated replies, SERVFAIL and REFUSED cannot win. If all fail, return SERVFAIL. Answers are never merged. There is no IP-country filtering, IP database requirement, or strategy setting.

Global `ecs` accepts an IPv4/IPv6 CIDR; omitted or empty means no ECS. Upstream overrides also apply to bootstrap servers; the example explicitly disables bootstrap ECS. Host bits are masked (e.g. `198.51.100.123/24` becomes `198.51.100.0/24`). Client-supplied ECS is always stripped; only administrator-configured ECS is sent, preserving other EDNS options and DO. Changed resolution policies use separate cache namespaces.

Some services geo-block by ECS: an ECS from a blocked region is answered with an unusable address such as `169.254.0.2`, which dnsmasq rebind protection turns into an empty answer. When an ECS answer contains special-use A/AAAA addresses (0/8, 10/8, 100.64/10, 127/8, 169.254/16, 172.16/12, 192.168/16, 198.18/15, multicast/reserved, `::`, `::1`, `fe80::/10`, `fc00::/7`), the same upstream is asked once more without ECS; the retry is used only if all its addresses are public, and the name then skips ECS for 24 hours. Names that really resolve to LAN addresses stay private either way and are unaffected. Likewise, some GeoDNS names answer REFUSED to every query carrying ECS but resolve without it; such a REFUSED is retried once without ECS instead of reaching clients as SERVFAIL. Services whose GeoDNS ignores ECS and picks regional lines by resolver location only get them from a resolver in that region; route their domains to such an upstream with `match`. The dashboard's "ECS 修复" panel shows the status, repaired answers (cache hits are not recounted) and each domain's blackhole and repaired addresses. Set `ecs_blackhole_fallback` to `false` to disable.

`198.51.100.0/24` is a documentation example, not automatic client location detection. ECS discloses a network hint to resolvers and participating authoritative services and does not guarantee the nearest CDN. All racing resolvers should support ECS; otherwise the winning answer may ignore the location hint. Prefer trusted DoH/DoT, optionally through SOCKS. Encryption does not establish resolver trust; even the fastest NXDOMAIN wins.

Select the group before comparing `priority`. If any `match` or `match_lists` rule matches, consider only the matching dedicated upstreams. Otherwise consider only defaults (neither option set). Within that group, query only the highest priority, racing ties. Failure never triggers a lower tier. Diagnostics follow the same rule. With priorities omitted, all members of the group race. `match: ["."]` is a dedicated catch-all, not a default.

For example, assign `"priority": 10, "ecs": ""` to an upstream matching `pay.example.com`. A priority-0 upstream matching `.example.com` or a list containing that name will never receive the query. Use inline `match` for exceptions that must apply before the first subscription download.

`match_lists` routes large domain lists without listing them by hand, e.g. a subscribed list sent to a dedicated DoH upstream:

```json
{"address": "https://dns.example/dns-query", "match_lists": [
  "https://lists.example/domains.conf"
]}
```

Supported entries: dnsmasq `server=/` `nftset=/` `ipset=/` `address=/` lines, plain domains (`.example.com` and `+.example.com` too), `domain:` and `full:` (exact), and Clash `DOMAIN-SUFFIX,` / `DOMAIN,`; `regexp:` and similar are counted as unsupported. Entries match the domain and its subdomains unless exact. Lists update with `filter_update_interval_hours` and are kept like filter subscriptions: cached under `data/match_lists/`, the last good copy is used when a download fails, and an unchanged list is neither downloaded again (ETag) nor rewritten. A list shared by several upstreams is downloaded once. Until the first download, its names use the default upstreams. Matching costs one label walk per query (about 0.1 µs for 110,000 domains, about 7 MiB of memory).

For both `filter_lists` and `match_lists`, a network error or HTTP 408, 429 or 5xx response triggers up to three background retries. The waits are 30 seconds, 2 minutes and 10 minutes. Only failed downloads are retried. The next scheduled refresh takes precedence. Setting `filter_update_interval_hours` to `-1` disables retries as well as periodic refreshes.

### DNS blocklists

`filter_lists` accepts a mixture of local files and HTTPS URLs, for example `"filter_lists": ["ads.txt", "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts"]`. Relative paths are resolved against `data/`. At startup, local files and last-known-good downloaded copies are loaded without waiting for the network; subscriptions refresh in the background and then every 24 hours by default (local files are also reloaded). If the first download fails, DNS still starts but those remote rules remain inactive until fetched. Later failures retain the last verified list. Downloads are limited to 32 MiB and cannot use HTTP or redirect to HTTP. The dashboard and `/api/filters` show per-source update status, rule counts, and blocked queries. Lookups use an in-memory domain-label index; allow rules take precedence over block rules.

Supported syntax: common AdGuard DNS rules `||example.com^` (including subdomains), exceptions `@@||safe.example.com^`, and hosts entries such as `0.0.0.0 example.com`, `127.0.0.1 example.com`, or `::1 example.com`. Lines beginning with `#` or `!` are comments. Wildcards, regular expressions, `$` modifiers, and the rest of the full AdGuard syntax are **not supported**; the number of skipped rules is logged at startup. Blocked names receive NXDOMAIN without querying upstream. DNS-only filtering cannot reliably remove YouTube ads served from video domains.

With `built_in_cache` enabled, frequently used DNS replies are served from a hot in-memory cache (at most 2,048 entries and approximately 8 MiB of response data); misses use the persistent Badger cache. These limits exclude Go object overhead, Badger, and subscription lists and are **not** a process RSS limit.

## Features

### :chart_with_upwards_trend: Web Monitoring Dashboard
Visit `http://localhost:8854` to view:
- A status line that says whether anything needs attention: an upstream with a high error rate or very slow answers, a burst of failed queries, or a subscription that failed to update
- The last 24 hours: queries, cache hit rate, upstream queries, blocked and failed queries, and expired answers served, with an hourly trend chart. Hourly counters survive restarts
- Rankings for the last 24 hours or the last 7 days: devices, resolved, blocked and failed domains, and domains answered with private addresses. Click a device to see only its domains; click a domain to diagnose it. Failed domains (all upstreams failed) show the reason; private-address answers (the ranges dnsmasq `private_net` rejects) are the ones dnsmasq rebind protection turns into empty replies, to be added to `rebind_domain` when needed. With `client_name_server` set, devices are labeled with their PTR names
- DNS diagnosis: for a name, whether a custom record or filter rule applies, which upstreams it is routed to, each upstream's answer and latency, the cache entry, and what the device receives. Diagnosis asks upstreams directly and changes neither statistics nor the cache
- Upstream servers currently configured, with last-24-hour error rate and average and P95 latency of valid answers; subscription status; and the ECS repair list
- Explanations behind the "?" buttons, so they are also available on phones

Rankings are kept per hour (24 hours) and per UTC day (7 days) in bounded buckets using the Space-Saving algorithm, so a newly popular name enters the ranking; rare names may be slightly undercounted. They are saved with the statistics. Lifetime rankings of versions before v2.7.0 are discarded on upgrade: once full they no longer admitted new names.

The page polls a light snapshot every 3 seconds (`/api/stats?rankings=0`) and the rankings every 30 seconds (`/api/stats?window=24h|7d`, optionally `&client=<address>`), and only redraws what changed.

"检查更新" only reports whether a newer release exists (`POST /api/check-update`); installing it and restarting is a second, confirmed step (`POST /api/update`). See [Updates](#updates).

The dashboard shows which device resolved which domain, so it is protected against other web pages: API responses carry no CORS headers, state-changing requests from other sites are rejected, and requests are only accepted for IP addresses, `localhost`, single-label names and names under `.lan`, `.local`, `.localdomain`, `.home`, `.home.arpa`, `.internal` or `.localhost`, which blocks DNS rebinding. Add other names, such as a reverse-proxy domain, to `web_allowed_hosts`. Set `web_auth` to require a password; it also covers `/api/*` and pprof, but not DoH.

### Updates

Released builds check GitHub for a newer release at startup and every 40 to 60 minutes, install it and exit so the service manager restarts them; set `"auto_update": false` to install only from the dashboard. A release is installed only if it is newer than the running version and the downloaded archive matches the `<archive>.sha256` published with it; a release without that file is refused and the error is logged. The checksum comes from the same release, so it catches corrupted or truncated downloads, not a compromised release.

Version checks and downloads use GitHub REST API `2026-03-10`. Public releases need no token. For authenticated requests, set `GITHUB_TOKEN` in the service environment. The updater no longer reads `github.token` from Git configuration.

### :lock: DoH (DNS over HTTPS)
DoH service shares the same port as the web dashboard, accessible at: `/dns-query`

The built-in listener uses plain HTTP. Put it behind an HTTPS reverse proxy and restrict dashboard access before using DoH or Basic Auth remotely. Both RFC 8484 GET and POST requests are supported.

**Configuration:**
```json
{
  "doh_server": {
    "username": "admin",
    "password": "secret"
  }
}
```

**Test:**
```bash
curl -v -H "Accept: application/dns-message" \
  -u "user:password" \
  "http://localhost:8854/dns-query?dns=AAABAAABAAAAAAAAA3d3dwdleGFtcGxlA2NvbQAAAQAB"
```

**Browser setup (Firefox):**
Settings → Network Settings → Enable DNS over HTTPS → Custom → `http://your-server:8854/dns-query`

## Deployment

### :whale: Docker
```bash
docker run --name nbdns --restart always -d \
  -v /path/to/data:/nbdns/data \
  -p 8853:8853/udp \
  -p 8854:8854 \
  ghcr.io/naiba/nbdns
```

### :package: OpenWRT Auto-start
Download the appropriate binary from releases, extract and place it in `/root`, then run `chmod -R 777 /root/nbdns` to grant permissions. Create `/etc/init.d/nbdns`:

```shell
#!/bin/sh /etc/rc.common
USE_PROCD=1
# After network starts
START=21
# Before network stops
STOP=89

cmd=/root/nbdns/nbdns
name=nbdns
pid_file="/var/run/${name}.pid"

start_service() {
    echo "Starting ${name}"
    procd_open_instance
    procd_set_param command ${cmd}
    procd_set_param respawn

    # respawn automatically if something died, be careful if you have an alternative process supervisor
    # if process exits sooner than respawn_threshold, it is considered crashed and after 5 retries the service is stopped
    # if process finishes later than respawn_threshold, it is restarted unconditionally, regardless of error code
    # notice that this is literal respawning of the process, no in a respawn-on-failure sense
    procd_set_param respawn ${respawn_threshold:-3600} ${respawn_timeout:-5} ${respawn_retry:-5}

    procd_set_param stdout 1             # forward stdout of the command to logd
    procd_set_param stderr 1             # same for stderr
    procd_set_param pidfile ${pid_file}  # write a pid file on instance start and remove it on stop
    procd_close_instance
    echo "${name} has been started"
}
```

Grant execute permission: `chmod +x /etc/init.d/nbdns`, then enable and start: `/etc/init.d/nbdns enable && /etc/init.d/nbdns start`

## Custom DNS records

`custom_records` supports multiple records and multiple values per owner/type. Exact names match case-insensitively, ignoring a trailing dot; wildcards are unsupported. Matched IN queries bypass filters, caches and upstreams. Missing types return NOERROR with no answers and never reach upstreams. Supported types: A, AAAA, CNAME, TXT, MX, SRV, PTR, NS. `value` uses DNS presentation syntax; `ttl` is in seconds (0 disables caching). A CNAME must be the only record at its owner and is returned without recursively resolving its target. Ordinary queries and bootstrap share these overrides; bootstrap uses A and AAAA records to resolve upstream hostnames. Restart after configuration changes.

```json
{
  "custom_records": [
    {
      "name": "nas.home.arpa",
      "type": "A",
      "value": "192.168.0.10",
      "ttl": 60
    },
    {
      "name": "nas.home.arpa",
      "type": "AAAA",
      "value": "fd00::10",
      "ttl": 60
    },
    {
      "name": "alias.home.arpa",
      "type": "CNAME",
      "value": "nas.home.arpa.",
      "ttl": 60
    }
  ]
}
```

### `.local` and mDNS

NbDNS does not currently support mDNS (UDP 5353 multicast), Bonjour / DNS-SD service discovery, or automatic LAN device discovery. Custom records can answer ordinary `.local` DNS queries sent directly to NbDNS, but operating systems may route `.local` queries through mDNS instead. A successful `dig @NbDNS nas.local` does not guarantee resolution in applications. Prefer names such as `nas.home.arpa` for static local overrides.
