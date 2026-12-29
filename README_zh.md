# NbDNS

[![release](https://img.shields.io/github/v/release/naiba/nbdns?color=brightgreen&label=NbDNS&style=for-the-badge&logo=github)](https://github.com/naiba/nbdns/releases)

:seal: 一个支持上游竞速、按域名分流上游和缓存的 DNS 中继器，自带管理面板，可替代 AdguardHome。

[English](README.md)

![截图](./doc/screenshot.png)

## 快速开始

1. 从 [releases](https://github.com/naiba/nbdns/releases) 下载最新版本
2. 创建配置文件 `data/config.json`（参考下方配置示例）
3. 启动 `./nbdns`（`./nbdns -version` 只打印版本；DNS 端口已被占用时第二个实例在读写 `data/` 前以退出码 1 退出）
4. 访问 `http://localhost:8854` 查看监控面板
5. DNS TCP/UDP `127.0.0.1:8853`, DoH `http://localhost:8854/dns-query`

**文件结构：**
```
|- nbdns
|- data
   |- config.json
```

**测试命令：**
```bash
dig @127.0.0.1 -p 8853 www.baidu.com
dig @127.0.0.1 -p 8853 www.google.com
```
Windows 上的 [dig](https://help.dyn.com/how-to-use-binds-dig-tool/) 工具

## 配置示例

完整配置 JSON Schema：[data/config.schema.json](data/config.schema.json)。编辑器可通过 `$schema` 引用；运行时不自动执行 JSON Schema 校验。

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

### 配置说明

| 字段             | 说明                                                 | 默认值         |
| ---------------- | ---------------------------------------------------- | -------------- |
| `serve_addr`     | DNS 服务监听地址                                     | 必填           |
| `web_addr`       | Web 面板和 DoH 服务端口                              | `0.0.0.0:8854` |
| `web_auth` | 面板 HTTP Basic 认证 `{"username": "...", "password": "..."}`（DoH 仍用 `doh_server`） | 可选 |
| `web_allowed_hosts` | 允许访问面板的其他主机名（如反向代理域名） | `[]` |
| `auto_update` | 自动安装新版本；设为 `false` 后只能在面板里手动安装 | `true` |
| `client_name_server` | 为局域网客户端提供 PTR 反查的 DNS 服务器（通常是 DHCP 服务器，如 `192.0.2.1`），用于显示设备名 | 可选 |
| `ecs` | 全局 ECS CIDR，上游未配置时继承 | 空（不发送） |
| `ecs_blackhole_fallback` | ECS 应答含特殊用途地址（如 `169.254.0.2`）或被拒绝（REFUSED）时去掉 ECS 重查 | `true` |
| `timeout`        | 上游超时时间（秒）                                   | `4`            |
| `max_concurrent_queries` | 等待回源的最大并发数，含合并请求的等待者；超限返回 SERVFAIL 或可用旧缓存 | `64` |
| `max_active_connections` | 每个 TCP/DoT 连接池或 DoH 上游的最大连接数 | `50` |
| `max_idle_connections` | 每个 TCP/DoT 连接池或 DoH 上游的最大空闲连接数 | `20` |
| `built_in_cache` | 启用 Badger 持久缓存与内存热缓存                     | `false`        |
| `cache_max_ttl` | 应答在缓存中保持新鲜的最长时间（秒）；更短的 DNS TTL 照常生效 | `86400` |
| `socks_proxy`    | SOCKS5 代理地址                                      | 可选           |
| `bootstrap` | 引导 DNS（地址使用 IP），为没有本地 A 或 AAAA 记录覆盖的上游主机名提供解析 | 按需 |
| `upstreams`      | 上游 DNS 列表                                        | 必填           |
| `doh_server`     | DoH 服务配置                                         | 可选           |
| `custom_records` | 本地 DNS 覆盖记录，优先于过滤、缓存及上游 | `[]` |
| `filter_lists`   | 本地文件或 HTTPS 订阅 URL（可配置多个）            | 可选           |
| `filter_update_interval_hours` | 自动更新间隔（小时）；`-1` 关闭周期更新 | `24` |

**上游 DNS 配置：**
- `ecs`: 上游 ECS CIDR；省略或 `null` 继承全局，`""` 禁用，其他 CIDR 覆盖全局。
- `proxy_enabled`: 通过 SOCKS5 代理连接
- `priority`: 0–65535 的整数，默认 0，数值越大优先级越高。
- `match`: 按域名或后缀匹配，不区分大小写。
- `match_lists`: 域名列表订阅（HTTPS）或 `data/` 下的文件，与 `match` 合并生效

**域名匹配规则：**
- `.` 匹配所有
- `a.com` 仅匹配 a.com
- `.a.com` 匹配 a.a.com, c.a.com, e.d.a.com 等

Bootstrap 与普通解析共用同一个内存热缓存和 Badger 持久缓存，统一由 `built_in_cache` 控制；关闭后两者均不缓存。重启后仍可复用未过期的磁盘缓存。缓存键区分上游及 ECS 策略，相同策略的结果可以互相复用。缓存寿命遵循 DNS TTL，上限为 `cache_max_ttl`（默认 1 天，与 Unbound 相同）；DDNS 等 TTL 更短的记录按原 TTL 过期。过期条目按 RFC 8767 处理（与 Unbound 的 `serve-expired-client-timeout` 相同）：上游正常时从不返回过期结果，只有上游 1.8 秒内未应答或全部失败时才返回过期结果（TTL 30 秒），上游迟到的应答仍会刷新缓存；过期条目保留 1 天，不会返回给 DNSSEC（DO 或 CD）查询。刻意不提供“过期立即返回”（乐观缓存），以免上游正常时 DDNS 等短 TTL 记录拿到旧地址。条目在寿命最后 1/10 内被查询（寿命至少 10 秒）时会在后台提前刷新（预取），热门域名因此很少未命中；达到 `max_concurrent_queries` 时预取让位于客户端查询。所有上游都失败时，按 RFC 9520 的建议缓存这次失败：先缓存 5 秒，同一查询再次失败时时长翻倍，最长 60 秒，一旦解析成功即清除；期间客户端重试直接收到 SERVFAIL（有过期缓存时返回旧应答），不会再发往上游。并发超限造成的失败不缓存，引导解析上游主机名时总是立即重试。缓存命中率只统计查过缓存的请求：拦截与自定义记录不计入，过期条目计为未命中。TTL 为 0 或解析失败时不写入缓存；有 SOA 的否定应答按负缓存 TTL 缓存。并发重复解析仍会合并。

Bootstrap 和普通 DNS 查询共用 `custom_records`，覆盖优先于缓存和上游查询。例如固定 Google DNS：

```json
{
  "custom_records": [
    {"name":"dns.google","type":"A","value":"8.8.8.8","ttl":300}
  ]
}
```

上游仍使用 `tcp-tls://dns.example:853` 或 `https://dns.google/dns-query`，保留域名证书校验和 HTTP Host。Bootstrap 并发查询 A 和 AAAA 并独立缓存，优先连接 IPv6。IPv4 最多延后 200 毫秒启动，IPv6 没有可用地址或连接失败时立即尝试 IPv4。固定上游可使用 A、AAAA 或两者。已配置的域名不会回退到外部 DNS，也不会递归追踪仅有的 CNAME 记录。

本机 IPv6 可设置 `serve_addr` 为 `[::1]:8853`、`web_addr` 为 `[::1]:8854`。双栈系统使用 `:8853` 和 `:8854` 会监听所有接口，请按需限制访问。上游可填 `udp://[2001:db8::53]:53`、`tcp://[2001:db8::53]:53`，SOCKS5 代理可填 `[::1]:1080`。DoT 或 DoH 直接使用 IP 时，证书必须覆盖该 IP。

### 查询与 ECS

同一组中仅向优先级最高的上游并发查询，采用第一个完整、请求匹配的 NOERROR 或 NXDOMAIN 应答；网络错误、截断响应、SERVFAIL 和 REFUSED 不会抢先胜出，全部失败时返回 SERVFAIL。不合并不同上游的答案，不进行 IP 国家判断，不需要 IP 网段文件，也没有查询模式。

全局 `ecs` 为 IPv4/IPv6 CIDR，省略或空字符串表示不发送 ECS。上游 `ecs` 可以继承、覆盖或显式禁用；bootstrap 使用相同继承规则，示例显式禁用以避免不必要的位置提示。主机位会归零，例如 `198.51.100.123/24` 实际发送 `198.51.100.0/24`。客户端自行携带的 ECS 总会删除，只发送管理员配置的值；其他 EDNS 选项与 DO 标记保留。解析策略改变后使用独立的缓存命名空间。

部分服务按 ECS 屏蔽地区：对被屏蔽地区的 ECS 返回 `169.254.0.2` 等不可用地址，被 dnsmasq 防重绑定丢弃后客户端得到空应答。ECS 应答中的 A/AAAA 含特殊用途地址（0/8、10/8、100.64/10、127/8、169.254/16、172.16/12、192.168/16、198.18/15、组播/保留段、`::`、`::1`、`fe80::/10`、`fc00::/7`）时，向同一上游去掉 ECS 再查一次；仅当重查结果全部为公网地址才采用，并在 24 小时内对该域名直接不带 ECS 查询。真实解析到内网地址的域名不带 ECS 也是内网地址，保持原样。另有部分 GeoDNS 域名只要请求带 ECS 就返回 REFUSED、不带 ECS 则正常解析，此类 REFUSED 同样去掉 ECS 重查一次，不再以 SERVFAIL 返回客户端。若服务的 GeoDNS 不认 ECS、只按解析器位置分配地区线路，只有位于该地区的解析器才能拿到对应线路，可用 `match` 把这些域名交给相应上游。监控面板的“ECS 修复”卡片展示开关状态、修复次数（缓存命中不重复计数）及各域名的黑洞地址与修复后地址。设为 `false` 可关闭。

`198.51.100.0/24` 是文档示例网段，并非自动检测的用户位置。ECS 向解析器及支持它的权威服务披露网段提示，不保证最近 CDN；配置上游必须支持 ECS，否则竞速胜出的答案可能未按指定位置调度。优先使用可信 DoH/DoT，必要时启用 SOCKS；加密不等于解析器内容可信。仅添加可信上游，因为最快的 NXDOMAIN 也会被采用。

先选组，再比较 `priority`。`match` 或 `match_lists` 命中时只考虑命中的专用上游，否则只考虑两者都未配置的默认上游。组内仅最高优先级的上游参与竞速，失败不降级，诊断也遵循此规则。省略优先级时同组全部竞速。`match: ["."]` 是匹配所有域名的专用规则，不是默认上游。

例如，给 `pay.example.com` 配置 `"priority": 10, "ecs": ""`，即使它也命中优先级为 0 的 `.example.com` 或订阅列表，后者也不会收到查询。需要保证首次启动就生效的例外请使用 `match`，不要依赖尚未下载的订阅。

`match_lists` 用于按大型域名列表分流，无需手写规则，例如把订阅的域名列表交给专用 DoH 上游：

```json
{"address": "https://dns.example/dns-query", "match_lists": [
  "https://lists.example/domains.conf"
]}
```

支持 dnsmasq 的 `server=/`、`nftset=/`、`ipset=/`、`address=/` 行，纯域名（含 `.example.com`、`+.example.com`），`domain:`、`full:`（精确匹配），以及 Clash 的 `DOMAIN-SUFFIX,`、`DOMAIN,`；`regexp:` 等记为不支持。除精确匹配外，条目同时匹配其子域名。列表随 `filter_update_interval_hours` 更新，与过滤订阅相同：缓存在 `data/match_lists/`，下载失败时使用上一份有效副本；列表未变化时不重复下载（ETag）、不重写缓存；多个上游共用同一列表时只下载一次。首次下载完成前，这些域名使用默认上游。每次查询只做一次标签树查找（11 万域名约 0.1 微秒，约 7 MiB 内存）。

`filter_lists` 和 `match_lists` 的下载遇到网络错误或 HTTP 408、429、5xx 时，后台依次等待 30 秒、2 分钟、10 分钟，最多重试 3 次。仅重新下载失败的来源。若先到达常规更新时间，则直接执行正常更新。设置 `filter_update_interval_hours` 为 `-1` 会同时关闭定期更新和重试。

### DNS 广告拦截名单

`filter_lists` 可以混合配置本地文件和 HTTPS URL，例如 `"filter_lists": ["ads.txt", "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts"]`；相对路径以 `data/` 为基准。启动时先加载本地文件和上次成功下载的订阅缓存，随后在后台获取最新名单，默认每 24 小时自动更新（本地文件也会重新读取）。首次无缓存且网络不可用时 DNS 仍会启动，远程规则要等下载成功才生效；下载失败则保留上一份有效规则。单个远程响应上限为 32 MiB，不接受 HTTP URL 或降级到 HTTP 的重定向。每个来源的规则数、最近更新时间、错误及本次运行拦截数在面板和 `/api/filters` 中查看。查询时只访问内存中的域名标签索引，白名单规则优先于拦截规则。

支持常见 AdGuard DNS 规则 `||example.com^`（含子域名）、例外规则 `@@||safe.example.com^`，以及 hosts 文件中的 `0.0.0.0 example.com`、`127.0.0.1 example.com`、`::1 example.com`；`#`、`!` 开头的注释会跳过。**目前不支持**通配符、正则、`$` 修饰符等完整 AdGuard 语法；启动日志会报告跳过的规则数。命中时返回 NXDOMAIN，不向上游发起查询。此功能无法稳定拦截与正常视频共用域名的 YouTube 广告。

启用 `built_in_cache` 后，常用 DNS 应答优先从内存热缓存读取（最多 2048 条、估算应答数据 8 MiB），未命中时回退到 Badger 持久缓存。上述热缓存额度不包含 Go 对象、Badger 和订阅名单，因此**不是进程内存的硬上限**。

## 功能特性

### :chart_with_upwards_trend: Web 监控面板
访问 `http://localhost:8854` 查看：
- 顶部的状态结论：有没有需要关注的问题，例如某个上游错误率高或响应很慢、解析失败突然增多、订阅更新失败
- 近 24 小时：查询数、缓存命中率、查询上游次数、拦截数、解析失败数、过期应答次数及每小时趋势图。按小时计数，重启后保留
- 近 24 小时或近 7 天的排行：设备、已解析、已拦截、解析失败的域名，以及解析到内网地址的域名。点设备只看它查询的域名，点域名直接诊断。解析失败（上游全部失败）会标出原因；解析到内网地址（dnsmasq `private_net` 判定的网段）的域名经开启防重绑定的 dnsmasq 转发时只会得到空结果，需要时加入 `rebind_domain` 白名单。配置 `client_name_server` 后设备显示 PTR 名称
- 解析诊断：一个域名是否命中自定义记录或拦截规则、交给哪些上游、各上游的结果与耗时、缓存条目，以及设备最终收到什么。诊断直接询问上游，不影响统计和缓存
- 当前配置的上游（近 24 小时错误率、有效应答的平均与 P95 延迟）、订阅状态和 ECS 修复列表
- 各处的说明放在“?”按钮里，手机上也能看到

排行按小时（24 小时）和按 UTC 自然日（7 天）分桶保存，每个桶容量有限并使用 Space-Saving 算法，新出现的热门域名能进入排行；冷门域名的次数可能略少于实际。排行随统计一起保存。v2.7.0 之前的累计排行在升级时丢弃：它写满后不再接纳新域名。

页面每 3 秒拉取一次轻量快照（`/api/stats?rankings=0`），每 30 秒拉取一次排行（`/api/stats?window=24h|7d`，可加 `&client=<地址>`），只重绘发生变化的部分。

“检查更新”只查询有没有新版本（`POST /api/check-update`）；安装并重启是需要确认的第二步（`POST /api/update`）。见[更新](#更新)。

面板能看到哪台设备解析了哪些域名，因此对其他网页做了防护：API 不返回 CORS 头，拒绝其他网站发起的写操作；只接受以 IP 地址、`localhost`、单标签主机名，以及 `.lan`、`.local`、`.localdomain`、`.home`、`.home.arpa`、`.internal`、`.localhost` 结尾的主机名访问，以防 DNS 重绑定。反向代理域名等其他名称需加入 `web_allowed_hosts`。设置 `web_auth` 后访问面板需要密码，同时保护 `/api/*` 和 pprof，不影响 DoH。

### 更新

正式发布的版本在启动时和之后每 40–60 分钟检查一次 GitHub 上的新版本，安装后退出，由服务管理器重启；设置 `"auto_update": false` 后只能在面板里手动安装。只有比当前版本新、且下载的发布包与同时发布的 `<发布包>.sha256` 一致时才会安装；没有该文件的版本会被拒绝并记入日志。校验和与发布包来自同一个 Release，能发现下载损坏或不完整，但防不了 Release 本身被篡改。

版本检查和下载使用 GitHub REST API `2026-03-10`。公开发布包无需令牌。需要认证时可在服务环境中设置 `GITHUB_TOKEN`。更新程序不再调用 Git 读取 `github.token`。

### :lock: DoH (DNS over HTTPS)
DoH 服务与 Web 面板共用端口，访问路径：`/dns-query`

内置服务只监听 HTTP；在非本机使用 DoH 或 Basic Auth 时，请在前面部署 HTTPS 反向代理并限制管理面板访问。支持 RFC 8484 的 GET 与 POST 请求。

**配置示例：**
```json
{
  "doh_server": {
    "username": "admin",
    "password": "secret"
  }
}
```

**测试：**
```bash
curl -v -H "Accept: application/dns-message" \
  -u "user:password" \
  "http://localhost:8854/dns-query?dns=AAABAAABAAAAAAAAA3d3dwdleGFtcGxlA2NvbQAAAQAB"
```

**浏览器配置（Firefox）：**
设置 → 网络设置 → 启用基于 HTTPS 的 DNS → 自定义 → `http://your-server:8854/dns-query`

## 部署

### :whale: Docker
```bash
docker run --name nbdns --restart always -d \
  -v /path/to/data:/nbdns/data \
  -p 8853:8853/udp \
  -p 8854:8854 \
  ghcr.io/naiba/nbdns
```

### :package: OpenWRT 自启动
首先在 release 下载对应的二进制解压 zip 包后放置到 `/root`，然后 `chmod -R 777 /root/nbdns` 赋予执行权限，然后创建 `/etc/init.d/nbdns`：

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

赋予执行权限 `chmod +x /etc/init.d/nbdns` 然后启动服务 `/etc/init.d/nbdns enable && /etc/init.d/nbdns start`

## 自定义解析记录

`custom_records` 可配置多条记录，同域名同类型可返回多个值。精确匹配域名，忽略大小写和末尾点，不支持通配符。IN 查询命中后优先于过滤、缓存与上游直接返回；没有对应类型时返回 NOERROR 空答案，不访问上游。支持 A、AAAA、CNAME、TXT、MX、SRV、PTR、NS；`value` 使用标准 DNS 文本格式，`ttl` 单位为秒（0 表示不缓存）。CNAME 必须是该域名唯一的记录；返回别名但不递归追踪目标。普通查询和 bootstrap 共用此配置；bootstrap 使用其中的 A 和 AAAA 记录解析上游主机名。配置修改后需重启。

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

### `.local` 与 mDNS

NbDNS 当前不支持 mDNS（UDP 5353 组播）或 Bonjour / DNS-SD 服务发现，也不会自动发现局域网设备。自定义记录可以应答直接发送给 NbDNS 的 `.local` 普通 DNS 查询，但系统可能将 `.local` 查询交给 mDNS 而不访问 NbDNS；因此 `dig @NbDNS nas.local` 成功不代表系统应用能解析。静态内网名称建议使用 `nas.home.arpa`。
