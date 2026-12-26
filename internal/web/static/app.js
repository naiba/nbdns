var FAST_REFRESH = 3000;   // Counters, upstreams and health
var SLOW_REFRESH = 30000;  // Rankings, subscriptions and the ECS list
var REPO_URL = 'https://github.com/naiba/nbdns';
var LIST_PREVIEW = 10;     // Rows shown before "显示全部"
var fastTimer, slowTimer;
var resetting = false, diagnosing = false;
var clientNames = {};
var expandedLists = {};
var rendered = {};         // Last rendered JSON per section, to skip identical re-renders
var view = { window: '24h', client: '' };
var latest = { stats: null, filters: null, lists: null };
var currentVersion = '';
var pendingVersion = '';

var THEME_CYCLE = ['auto', 'light', 'dark'];
var THEME_ICON = { auto: '◐', light: '☀', dark: '☾' };

function applyTheme(mode) {
    if (mode === 'auto') document.documentElement.removeAttribute('data-theme');
    else document.documentElement.setAttribute('data-theme', mode);
    var btn = document.getElementById('theme-toggle-btn');
    if (btn) btn.textContent = THEME_ICON[mode];
}

function initTheme() {
    applyTheme(localStorage.getItem('nbdns-theme') || 'auto');
    window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', function() {
        if ((localStorage.getItem('nbdns-theme') || 'auto') === 'auto') applyTheme('auto');
    });
}

function toggleTheme() {
    var cur = localStorage.getItem('nbdns-theme') || 'auto';
    var next = THEME_CYCLE[(THEME_CYCLE.indexOf(cur) + 1) % THEME_CYCLE.length];
    if (next === 'auto') localStorage.removeItem('nbdns-theme');
    else localStorage.setItem('nbdns-theme', next);
    applyTheme(next);
}

function fmt(n) { return (n || 0).toString().replace(/\B(?=(\d{3})+(?!\d))/g, ','); }
function pct(n) { return (n || 0).toFixed(1) + '%'; }
function ratio(part, total) { return total > 0 ? part / total * 100 : 0; }
function byId(id) { return document.getElementById(id); }
function setText(id, value) { byId(id).textContent = value; }
function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
}
function emptyRow(tbody, columns, text) {
    var row = el('tr'); var cell = el('td', 'empty', text);
    cell.colSpan = columns; row.appendChild(cell); tbody.appendChild(row);
}
function validTime(iso) { var t = Date.parse(iso); return iso && !isNaN(t) && t > 0; }
function localTime(iso) { return validTime(iso) ? new Date(iso).toLocaleString() : ''; }

// The page refreshes continuously; rebuilding unchanged tables would drop text
// selections, open client lists and scroll positions for nothing.
function changed(key, data) {
    var json = JSON.stringify(data === undefined ? null : data);
    if (rendered[key] === json) return false;
    rendered[key] = json;
    return true;
}

function relativeTime(iso) {
    if (!validTime(iso)) return '-';
    var sec = Math.max(0, Math.round((Date.now() - Date.parse(iso)) / 1000));
    if (sec < 60) return '刚刚';
    if (sec < 3600) return Math.floor(sec / 60) + ' 分钟前';
    if (sec < 86400) return Math.floor(sec / 3600) + ' 小时前';
    return Math.floor(sec / 86400) + ' 天前';
}

function ms(value) {
    if (value < 0) return '超过 5 秒'; // LatencyOverflow: above the largest histogram bound.
    if (!value) return '-';
    return value >= 100 ? Math.round(value) + ' ms' : value.toFixed(1) + ' ms';
}

// "tcp-tls://dns.example:853" -> "dns.example"; labels stay short in tables.
function hostOf(address) {
    try {
        var host = new URL(address).hostname;
        return host.replace(/^\[|\]$/g, '') || address;
    } catch {
        return address;
    }
}

// Client addresses come from ECS or the socket; names from client_name_server PTR lookups.
function isLoopback(address) { return /^127\./.test(address) || address === '::1'; }
function clientLabel(address) {
    if (!address) return '-';
    if (clientNames[address]) return clientNames[address].replace(/\.lan$/, '');
    if (isLoopback(address)) return '本机';
    return address;
}
function clientTitle(address) {
    var label = clientLabel(address);
    return label === address ? address : label + '（' + address + '）';
}

function clientButton(address, className) {
    var button = el('button', 'link-btn ' + (className || ''), clientLabel(address));
    button.title = clientTitle(address) + '\n点击只看这台设备';
    button.addEventListener('click', function(event) { event.preventDefault(); setClientFilter(address); });
    return button;
}

function initHelp() {
    document.querySelectorAll('.help-btn').forEach(function(button) {
        button.addEventListener('click', function(event) {
            event.preventDefault();
            var panel = byId(button.getAttribute('aria-controls'));
            panel.hidden = !panel.hidden;
            button.setAttribute('aria-expanded', panel.hidden ? 'false' : 'true');
        });
    });
}

// Long lists show LIST_PREVIEW rows; the button below toggles the rest and the
// choice survives refreshes.
function applyRowLimit(tbodyId, total) {
    var tbody = byId(tbodyId);
    var button = document.querySelector('.more-btn[data-list="' + tbodyId + '"]');
    var expanded = !!expandedLists[tbodyId];
    tbody.classList.toggle('expanded', expanded);
    Array.prototype.forEach.call(tbody.rows, function(row, i) { row.classList.toggle('is-extra', i >= LIST_PREVIEW); });
    if (!button) return;
    button.hidden = total <= LIST_PREVIEW;
    button.textContent = expanded ? '收起' : '显示全部 ' + total + ' 条';
    button.setAttribute('aria-expanded', expanded ? 'true' : 'false');
}

function initMoreButtons() {
    document.querySelectorAll('.more-btn').forEach(function(button) {
        button.addEventListener('click', function() {
            var id = button.getAttribute('data-list');
            expandedLists[id] = !expandedLists[id];
            applyRowLimit(id, byId(id).rows.length);
            if (!expandedLists[id]) button.closest('.card').scrollIntoView({ block: 'nearest' });
        });
    });
}

// ---- Overview --------------------------------------------------------------

function updateRuntime(r) {
    setText('uptime', r.uptime_str || '-');
    setText('mem-alloc', fmt(r.mem_alloc_mb) + ' MB');
    setText('stats-duration', r.stats_duration_str ? '累计 ' + r.stats_duration_str : '累计');
}

function updateLifetime(q) {
    setText('total-queries', fmt(q.total));
    setText('blocked-queries', fmt(q.blocked));
    setText('failed-queries', fmt(q.failed));
}

function updateRecent(r) {
    r = r || { hours: [] };
    setText('recent-queries', fmt(r.queries));
    setText('recent-hit-rate', pct(r.hit_rate));
    setText('recent-misses', fmt(r.cache_misses));
    setText('recent-blocked', fmt(r.blocked));
    setText('recent-stale', fmt(r.stale));
    setText('recent-prefetched', fmt(r.prefetched));
    var failed = byId('recent-failed');
    failed.replaceChildren(document.createTextNode(fmt(r.failed) + ' '), el('span', 'muted', pct(ratio(r.failed, r.queries))));
    failed.classList.toggle('bad', (r.failed || 0) > 0);
    if (changed('trend', r.hours)) drawTrend(r.hours || []);
}

var SVG_NS = 'http://www.w3.org/2000/svg';
function svgRect(x, y, w, h, className) {
    var rect = document.createElementNS(SVG_NS, 'rect');
    rect.setAttribute('x', x); rect.setAttribute('y', y);
    rect.setAttribute('width', w); rect.setAttribute('height', Math.max(h, 0));
    rect.setAttribute('class', className);
    return rect;
}

function drawTrend(hours) {
    var svg = byId('trend-chart');
    var axis = byId('trend-axis');
    svg.replaceChildren(); axis.replaceChildren();
    var width = 720, height = 96, slot = width / Math.max(hours.length, 1), bar = slot * 0.7;
    var peak = hours.reduce(function(m, h) { return Math.max(m, h.queries || 0); }, 0);
    var scale = peak > 0 ? (height - 2) / peak : 0;
    hours.forEach(function(h, i) {
        var x = i * slot + (slot - bar) / 2;
        var group = document.createElementNS(SVG_NS, 'g');
        var title = document.createElementNS(SVG_NS, 'title');
        var start = new Date(h.start);
        title.textContent = start.toLocaleString([], { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }) +
            '\n查询 ' + fmt(h.queries) + '，缓存命中 ' + fmt(h.cache_hits) + '，查询上游 ' + fmt(h.cache_misses) +
            '\n拦截 ' + fmt(h.blocked) + '，失败 ' + fmt(h.failed) + '，过期应答 ' + fmt(h.stale);
        group.appendChild(title);
        // Hover target spans the whole slot so empty hours still show their tooltip.
        group.appendChild(svgRect(i * slot, 0, slot, height, 'trend-hit'));
        var total = (h.queries || 0) * scale, blocked = (h.blocked || 0) * scale, failed = (h.failed || 0) * scale;
        group.appendChild(svgRect(x, height - total, bar, total, 'trend-queries'));
        group.appendChild(svgRect(x, height - blocked, bar, blocked, 'trend-blocked'));
        group.appendChild(svgRect(x, height - blocked - failed, bar, failed, 'trend-failed'));
        svg.appendChild(group);
        if (i % 6 === 0 || i === hours.length - 1) {
            var label = el('span', '', i === hours.length - 1 ? '现在' : String(start.getHours()).padStart(2, '0') + ':00');
            label.style.left = (i * slot + slot / 2) / width * 100 + '%';
            axis.appendChild(label);
        }
    });
}

// healthIssues answers "is anything wrong right now?" from data already on the page.
function healthIssues() {
    var issues = [];
    var s = latest.stats;
    if (!s) return issues;
    (s.upstreams || []).forEach(function(u) {
        if (u.recent_queries < 20) return;
        if (u.recent_error_rate >= 10) issues.push('上游 ' + hostOf(u.address) + ' 近 24 小时错误率 ' + pct(u.recent_error_rate));
        else if (u.p95_latency_ms < 0 || u.p95_latency_ms > 2000) issues.push('上游 ' + hostOf(u.address) + ' 响应慢，P95 延迟 ' + ms(u.p95_latency_ms));
    });
    var hours = (s.recent && s.recent.hours) || [];
    var lastTwo = hours.slice(-2).reduce(function(sum, h) {
        return { queries: sum.queries + (h.queries || 0), failed: sum.failed + (h.failed || 0) };
    }, { queries: 0, failed: 0 });
    if (lastTwo.failed >= 10 && ratio(lastTwo.failed, lastTwo.queries) >= 5) {
        issues.push('最近两小时解析失败偏多：' + fmt(lastTwo.failed) + ' 次，占 ' + pct(ratio(lastTwo.failed, lastTwo.queries)));
    }
    [['拦截订阅', latest.filters], ['域名列表订阅', latest.lists]].forEach(function(group) {
        ((group[1] && group[1].sources) || []).forEach(function(source) {
            if (source.last_error) issues.push(group[0] + '更新失败：' + hostOf(source.source) + (source.from_cache ? '（仍在使用上次的内容）' : ''));
        });
    });
    return issues;
}

function updateHealth() {
    var issues = healthIssues();
    if (!changed('health', issues)) return;
    var box = byId('health');
    var list = byId('health-issues');
    box.className = 'health ' + (issues.length ? 'warn' : 'ok');
    setText('health-title', issues.length ? issues.length + ' 项需要关注' : '运行正常');
    setText('health-detail', issues.length ? '' : '上游、订阅和解析失败率都没有异常');
    list.replaceChildren();
    issues.forEach(function(issue) { list.appendChild(el('li', '', issue)); });
    list.hidden = !issues.length;
}

// ---- Upstreams and subscriptions --------------------------------------------

function updateUpstream(list) {
    if (!changed('upstreams', list)) return;
    var tb = byId('upstream-tbody');
    tb.replaceChildren();
    if (!list || !list.length) { emptyRow(tb, 6, '暂无数据'); return; }
    list.forEach(function(u) {
        var row = el('tr');
        var queries = el('td', 'num', fmt(u.recent_queries));
        queries.title = '累计 ' + fmt(u.total_queries) + ' 次';
        var errors = el('td', 'num' + (u.recent_error_rate >= 10 ? ' bad' : ''), u.recent_queries ? pct(u.recent_error_rate) : '-');
        errors.title = '近 24 小时错误 ' + fmt(u.recent_errors) + ' 次\n累计错误 ' + fmt(u.errors) + ' 次（' + pct(u.error_rate) + '）';
        var p95 = el('td', 'num' + (u.p95_latency_ms < 0 || u.p95_latency_ms > 2000 ? ' bad' : ''), ms(u.p95_latency_ms));
        var used = el('td', 'hide-sm muted', u.last_used ? relativeTime(u.last_used) : '从未');
        used.title = localTime(u.last_used);
        row.append(el('td', 'source-cell mono', u.address || '-'), queries, errors, el('td', 'num hide-sm', ms(u.avg_latency_ms)), p95, used);
        tb.appendChild(row);
    });
}

function subscriptionState(source) {
    if (source.last_error) return source.from_cache ? '更新失败，使用上次的内容' : '更新失败';
    if (source.from_cache) return '使用上次的内容';
    return validTime(source.last_success) ? '正常' : '等待首次下载';
}

function subscriptionRow(source, columns) {
    var row = el('tr');
    var state = el('td', source.last_error ? 'bad' : '', subscriptionState(source));
    if (source.last_error) state.title = source.last_error;
    var success = el('td', 'hide-sm muted', validTime(source.last_success) ? relativeTime(source.last_success) : '-');
    success.title = localTime(source.last_success);
    row.appendChild(el('td', 'source-cell mono', source.source || '-'));
    columns.forEach(function(value) { row.appendChild(el('td', 'num', fmt(value))); });
    row.append(state, success);
    return row;
}

function updateFilters(data) {
    if (!changed('filters', data)) return;
    var sources = data.sources || [];
    var summary = fmt(data.rules) + ' 条规则';
    if (data.unsupported) summary += '，另有 ' + fmt(data.unsupported) + ' 条写法不支持';
    setText('filter-summary', sources.length ? summary : '');
    byId('filter-sources-wrap').hidden = !sources.length;
    byId('filter-empty').hidden = !!sources.length;
    var tbody = byId('filter-sources');
    tbody.replaceChildren();
    sources.forEach(function(source) { tbody.appendChild(subscriptionRow(source, [source.rules, source.unsupported])); });
}

function updateMatchLists(data) {
    if (!changed('lists', data)) return;
    var sources = (data && data.sources) || [];
    byId('match-lists').hidden = !sources.length;
    var tbody = byId('match-lists-tbody');
    tbody.replaceChildren();
    sources.forEach(function(source) { tbody.appendChild(subscriptionRow(source, [source.rules])); });
}

// ---- ECS repairs -----------------------------------------------------------

var ECS_FIX_STATUS = {
    enabled: { label: '已开启', empty: '还没有需要修复的域名' },
    disabled: { label: '已关闭', empty: '自动修复已关闭' },
    no_ecs: { label: '未使用 ECS', empty: '没有配置 ECS，不需要修复' }
};

function makeAddressList(addresses, kind, emptyText, emptyTitle) {
    var wrap = el('div', 'addr-list');
    var list = addresses || [];
    if (!list.length) {
        var none = el('span', 'muted', emptyText || '-');
        if (emptyTitle) none.title = emptyTitle;
        wrap.appendChild(none); return wrap;
    }
    list.slice(0, 3).forEach(function(address) { wrap.appendChild(el('span', 'addr ' + kind, address)); });
    if (list.length > 3) {
        var more = el('span', 'addr more', '+' + (list.length - 3));
        more.title = list.slice(3).join('\n');
        wrap.appendChild(more);
    }
    return wrap;
}

function updateECSSummary(e) {
    e = e || {};
    var info = ECS_FIX_STATUS[e.status] || { label: '' };
    var status = byId('ecs-fix-status');
    status.textContent = info.label; status.setAttribute('data-status', e.status || '');
    setText('ecs-fix-summary', e.domain_count ? '累计修复 ' + fmt(e.fixed) + ' 次，最近一次 ' + relativeTime(e.last_fixed) : '');
}

function updateECSFixes(e) {
    e = e || {};
    if (!changed('ecs', [e.status, e.domains])) return;
    var info = ECS_FIX_STATUS[e.status] || { empty: '暂无修复记录' };
    var domains = e.domains || [];
    var tb = byId('ecs-fix-tbody');
    tb.replaceChildren();
    domains.forEach(function(d) {
        var row = el('tr');
        var shown = (d.domain || '-').replace(/\.$/, '');
        var name = el('td'); name.appendChild(domainButton(shown));
        // Small screens hide the original-answer column; show it under the domain instead.
        name.appendChild(el('div', 'addr-inline-sm', d.reason === 'refused' ? '被拒绝' : (d.blackhole_addresses || []).join(', ')));
        var original = el('td', 'hide-sm');
        // Refused names have no blackhole addresses: show the rejection itself.
        original.appendChild(makeAddressList(d.reason === 'refused' ? ['被拒绝'] : d.blackhole_addresses, 'blackhole'));
        // HTTPS/AAAA repairs often succeed with no records (NODATA): name the query
        // types so an empty cell is not mistaken for a failed repair.
        var types = d.query_types || [];
        var fixed = el('td');
        fixed.appendChild(makeAddressList(d.public_addresses, 'public', types.length ? '无地址（' + types.join('、') + ' 查询）' : '无地址'));
        var seen = el('td', 'hide-sm muted', relativeTime(d.last_seen));
        seen.title = localTime(d.last_seen) + (d.upstream ? '\n上游：' + d.upstream : '');
        row.append(name, original, fixed, el('td', 'num', fmt(d.count)), seen);
        tb.appendChild(row);
    });
    if (!domains.length) emptyRow(tb, 5, info.empty);
    applyRowLimit('ecs-fix-tbody', domains.length);
}

// ---- Rankings --------------------------------------------------------------

function domainButton(name) {
    var button = el('button', 'link-btn domain-text', name);
    button.title = name + '\n点击诊断这个域名';
    button.addEventListener('click', function() { diagnoseDomain(name); });
    return button;
}

function updateTopClients(list) {
    if (!changed('clients', [list, clientNames])) return;
    var ol = byId('top-clients-list');
    ol.replaceChildren();
    if (!list || !list.length) { ol.appendChild(el('li', 'empty', '这段时间没有查询')); return; }
    var top = list[0].count || 1;
    list.slice(0, 10).forEach(function(c, i) {
        var item = el('li');
        var bar = el('span', 'client-bar'); bar.style.width = Math.max(2, (c.count || 0) / top * 100) + '%';
        item.append(el('span', 'rank-no', String(i + 1)), clientButton(c.key, 'client-name'), el('span', 'client-total', fmt(c.count)), bar);
        ol.appendChild(item);
    });
}

function clientListFor(domain) {
    if (Array.isArray(domain.top_clients) && domain.top_clients.length) return domain.top_clients.slice(0, 10);
    if (domain.top_client) return [{ client: domain.top_client, count: domain.top_client_count || 0 }];
    return [];
}

function makeClientBreakdown(domain, wasOpen) {
    var clients = clientListFor(domain);
    if (!clients.length) return el('span', 'muted', '-');
    var count = el('span', 'client-count', fmt(clients[0].count));
    if (clients.length === 1) {
        var single = el('div', 'client-summary single');
        single.append(clientButton(clients[0].client, 'client-primary'), count);
        return single;
    }
    var details = el('details', 'client-breakdown'); details.open = wasOpen;
    var summary = el('summary', 'client-summary');
    summary.title = '查看全部设备';
    summary.append(el('span', 'client-primary', clientLabel(clients[0].client)), count, el('span', 'client-more', '等 ' + clients.length + ' 台'));
    var list = el('ol', 'client-detail');
    clients.forEach(function(item) {
        var row = el('li');
        row.append(clientButton(item.client), el('b', '', fmt(item.count)));
        list.appendChild(row);
    });
    details.append(summary, list);
    return details;
}

function failureReasonText(reason) {
    if (reason === 'overload') return '同时查询太多，未处理';
    if (reason === 'no_upstream') return '没有可用的上游';
    if (reason === 'cached_failure') return '刚失败过，暂未重试';
    return '上游 ' + reason.split(', ').map(hostOf).join('、') + ' 没有给出结果';
}

function makeFailureReasons(domain) {
    var reasons = domain.reasons || [];
    var note = el('span', 'domain-note');
    note.textContent = reasons.map(function(r) {
        return failureReasonText(r.reason) + (reasons.length > 1 ? ' ' + fmt(r.count) + ' 次' : '');
    }).join('；');
    note.title = note.textContent;
    return note;
}

function updateDomainRanking(list, tbodyId, withReasons, cardId) {
    list = (list || []).slice(0, 50);
    if (cardId) byId(cardId).hidden = !list.length;
    if (!changed(tbodyId, [list, clientNames])) return;
    var tb = byId(tbodyId);
    var openDomains = {};
    Array.prototype.forEach.call(tb.querySelectorAll('tr[data-domain]'), function(row) {
        if (row.querySelector('details[open]')) openDomains[row.getAttribute('data-domain')] = true;
    });
    tb.replaceChildren();
    list.forEach(function(domain, i) {
        var row = el('tr');
        var domainName = (domain.key || '-').replace(/\.$/, '');
        row.setAttribute('data-domain', domainName);
        var name = el('td');
        name.appendChild(domainButton(domainName));
        if (withReasons) name.appendChild(makeFailureReasons(domain));
        var clients = el('td', 'client-cell');
        clients.appendChild(makeClientBreakdown(domain, !!openDomains[domainName]));
        row.append(el('td', 'rank', String(i + 1)), name, el('td', 'num', fmt(domain.count)), clients);
        tb.appendChild(row);
    });
    if (!list.length) emptyRow(tb, 4, view.client ? '这台设备在这段时间没有记录' : '这段时间没有记录');
    applyRowLimit(tbodyId, list.length);
}

function updateRankings(d) {
    clientNames = d.client_names || {};
    updateTopClients(d.top_clients);
    updateDomainRanking(d.top_domains, 'top-domains-tbody');
    updateDomainRanking(d.top_blocked_domains, 'top-blocked-domains-tbody');
    updateDomainRanking(d.top_failed_domains, 'top-failed-domains-tbody', true, 'failed-card');
    updateDomainRanking(d.top_private_answer_domains, 'top-private-answer-domains-tbody', false, 'private-card');
    var chip = byId('client-filter');
    chip.hidden = !view.client;
    if (view.client) { setText('client-filter-label', '设备：' + clientLabel(view.client)); chip.title = view.client; }
}

function setClientFilter(address) {
    view.client = address || '';
    loadSlow();
    if (address) byId('rankings-title').scrollIntoView({ block: 'nearest' });
}

function initRankingControls() {
    document.querySelectorAll('.segmented button').forEach(function(button) {
        button.addEventListener('click', function() {
            view.window = button.getAttribute('data-window');
            document.querySelectorAll('.segmented button').forEach(function(other) {
                other.setAttribute('aria-pressed', other === button ? 'true' : 'false');
            });
            loadSlow();
        });
    });
    byId('client-filter-clear').addEventListener('click', function() { setClientFilter(''); });
    var ecs = byId('ecs-card');
    ecs.open = localStorage.getItem('nbdns-ecs-open') === '1';
    ecs.addEventListener('toggle', function() { localStorage.setItem('nbdns-ecs-open', ecs.open ? '1' : '0'); });
}

// ---- Diagnosis -------------------------------------------------------------

var SOURCE_LABEL = { custom: '自定义记录', cache: '缓存' };

// servedSource mirrors HandleDnsMsg precedence: custom records, then filter
// rules, then a fresh cache entry, then the fastest valid upstream answer.
function servedSource(result) {
    var sources = result.sources || [];
    var custom = sources.filter(function(s) { return s.kind === 'custom'; })[0];
    if (custom) return custom;
    if (result.blocked) return null;
    var cache = sources.filter(function(s) { return s.kind === 'cache' && s.ttl_seconds > 0; })[0];
    if (cache) return cache;
    var valid = sources.filter(function(s) { return s.kind === 'upstream' && !s.error && (s.rcode === 'NOERROR' || s.rcode === 'NXDOMAIN'); });
    valid.sort(function(a, b) { return a.latency_ms - b.latency_ms; });
    return valid[0] || null;
}

var RCODE_TEXT = { NOERROR: '成功', NXDOMAIN: '域名不存在', SERVFAIL: '上游出错', REFUSED: '被拒绝' };

function renderDiagnosis(result) {
    var box = byId('diagnose-result');
    box.replaceChildren(); box.hidden = false;
    var summary = el('ul', 'diagnose-summary');
    summary.appendChild(el('li', '', result.route === 'dedicated' ? '命中了配置里的域名规则，交给专用上游' : '没有专门的规则，交给默认上游'));
    var sources = result.sources || [];
    if (sources.some(function(s) { return s.kind === 'custom'; })) summary.appendChild(el('li', '', '配置了自定义记录：直接返回，不查询上游，也不受拦截规则影响'));
    else if (result.blocked) summary.appendChild(el('li', 'bad', '被拦截规则拦下：设备会得到“域名不存在”'));
    var served = servedSource(result);
    if (served) {
        var answer = served.answers && served.answers.length ? served.answers.join('，') : (RCODE_TEXT[served.rcode] || served.rcode || '空结果');
        summary.appendChild(el('li', '', '设备会收到（来自' + (SOURCE_LABEL[served.kind] || ' ' + hostOf(served.address)) + '）：' + answer));
        if (served.rebind_blocked) {
            summary.appendChild(el('li', 'bad', '结果里有内网地址：如果前面有开启防重绑定的 dnsmasq，它会丢弃这个结果。需要访问时把域名加入 dnsmasq 的 rebind_domain 白名单'));
        }
    } else if (!result.blocked) {
        summary.appendChild(el('li', 'bad', '没有上游给出有效结果：设备会收到“解析失败”（缓存里有过期结果时返回旧结果）'));
    }
    box.appendChild(summary);

    var wrap = el('div', 'tbl-wrap');
    var table = el('table', 'diagnose-table');
    var head = el('tr');
    [['来源', ''], ['结果', ''], ['记录', ''], ['耗时 / 剩余有效期', 'num'], ['dnsmasq 防重绑定', 'hide-sm']].forEach(function(h) { head.appendChild(el('th', h[1], h[0])); });
    var thead = el('thead'); thead.appendChild(head);
    var tbody = el('tbody');
    sources.forEach(function(s) {
        var row = el('tr');
        var label = el('td', '', SOURCE_LABEL[s.kind] || hostOf(s.address) || '-');
        if (s.address) label.title = s.address;
        var failed = s.error || (s.rcode && s.rcode !== 'NOERROR' && s.rcode !== 'NXDOMAIN');
        var outcome = el('td', failed ? 'bad' : '', s.error ? (/deadline|timeout/i.test(s.error) ? '超时' : '出错') : (RCODE_TEXT[s.rcode] || s.rcode || '-'));
        outcome.title = s.error || s.rcode || '';
        var answers = el('td');
        if (s.error) answers.appendChild(el('span', 'muted', '-'));
        else answers.appendChild(makeAddressList(s.answers, 'public', '无记录'));
        var timing = el('td', 'num');
        if (s.kind === 'upstream') timing.textContent = ms(s.latency_ms);
        else if (s.kind === 'cache') timing.textContent = s.ttl_seconds > 0 ? s.ttl_seconds + ' 秒' : '已过期';
        else timing.textContent = '-';
        var rebind = el('td', 'hide-sm ' + (s.rebind_blocked ? 'bad' : 'muted'), s.rebind_blocked ? '会被丢弃' : '不受影响');
        row.append(label, outcome, answers, timing, rebind);
        tbody.appendChild(row);
    });
    if (!sources.length) emptyRow(tbody, 5, '没有可查询的上游');
    table.append(thead, tbody); wrap.appendChild(table); box.appendChild(wrap);
}

async function runDiagnosis() {
    if (diagnosing) return;
    var name = byId('diagnose-name').value.trim();
    if (!name) return;
    var type = byId('diagnose-type').value;
    var btn = byId('diagnose-btn');
    var box = byId('diagnose-result');
    try {
        diagnosing = true; btn.disabled = true; btn.textContent = '诊断中…';
        var r = await fetch('/api/diagnose?name=' + encodeURIComponent(name) + '&type=' + encodeURIComponent(type));
        if (!r.ok) {
            box.hidden = false; box.replaceChildren(el('p', 'bad', r.status === 400 ? '域名或记录类型不正确' : '诊断失败：' + (await r.text())));
            return;
        }
        renderDiagnosis(await r.json());
    } catch (e) {
        box.hidden = false; box.replaceChildren(el('p', 'bad', '诊断失败，无法连接 NbDNS'));
    } finally { diagnosing = false; btn.disabled = false; btn.textContent = '诊断'; }
}

function diagnoseDomain(name) {
    byId('diagnose-name').value = name;
    byId('diagnose-type').value = 'A';
    byId('diagnose-card').scrollIntoView({ block: 'start', behavior: 'smooth' });
    runDiagnosis();
}

// ---- Loading ---------------------------------------------------------------

var offline = false;
function showConnection(ok) {
    if (ok) {
        if (offline) { offline = false; rendered.health = undefined; }
        return;
    }
    if (offline) return;
    offline = true;
    byId('health').className = 'health bad';
    setText('health-title', '无法连接 NbDNS');
    setText('health-detail', '页面上的数据可能已经过时');
    byId('health-issues').hidden = true;
}

async function loadFast() {
    try {
        var r = await fetch('/api/stats?rankings=0');
        if (!r.ok) throw 0;
        var d = await r.json();
        latest.stats = d;
        showConnection(true);
        updateRuntime(d.runtime);
        updateLifetime(d.queries);
        updateRecent(d.recent);
        updateUpstream(d.upstreams);
        updateECSSummary(d.ecs_blackhole);
        updateHealth();
    } catch (e) {
        showConnection(false);
    }
}

async function loadSlow() {
    try {
        var query = '/api/stats?window=' + encodeURIComponent(view.window) + (view.client ? '&client=' + encodeURIComponent(view.client) : '');
        var responses = await Promise.all([fetch(query), fetch('/api/filters'), fetch('/api/match-lists')]);
        if (responses[0].ok) {
            var d = await responses[0].json();
            updateRankings(d);
            updateECSFixes(d.ecs_blackhole);
        }
        if (responses[1].ok) { latest.filters = await responses[1].json(); updateFilters(latest.filters); }
        if (responses[2].ok) { latest.lists = await responses[2].json(); updateMatchLists(latest.lists); }
        updateHealth();
    } catch (e) { /* loadFast reports connection problems */ }
}

function start() {
    stop();
    fastTimer = setInterval(loadFast, FAST_REFRESH);
    slowTimer = setInterval(loadSlow, SLOW_REFRESH);
}
function stop() {
    if (fastTimer) { clearInterval(fastTimer); fastTimer = null; }
    if (slowTimer) { clearInterval(slowTimer); slowTimer = null; }
}

// ---- Version and updates ---------------------------------------------------

async function loadVer() {
    try {
        var r = await fetch('/api/version');
        if (!r.ok) throw 0;
        var d = await r.json();
        currentVersion = d.version;
        var link = byId('version-display');
        link.textContent = 'v' + d.version;
        if (d.version && d.version !== '0.0.0') link.href = REPO_URL + '/releases/tag/v' + encodeURIComponent(d.version);
    } catch (e) {}
}

function updateStatus(text, className) {
    var status = byId('update-status');
    status.textContent = text; status.className = className || 'muted';
}

// Checking only asks which version is the newest; installing restarts DNS and
// therefore needs a second, explicit click.
async function checkOrInstallUpdate() {
    var btn = byId('check-update-btn');
    if (btn.disabled) return;
    if (pendingVersion) { installUpdate(btn); return; }
    try {
        btn.disabled = true; updateStatus('正在检查…');
        var r = await fetch('/api/check-update', { method: 'POST' });
        var d = await r.json();
        if (!r.ok) { updateStatus(d.message || '检查失败', 'bad'); return; }
        if (d.has_update) {
            pendingVersion = d.latest_version;
            updateStatus('有新版本');
            btn.textContent = '安装 v' + d.latest_version;
        } else {
            updateStatus(d.message || '已是最新版本');
            setTimeout(function() { if (!pendingVersion) updateStatus(''); }, 6000);
        }
    } catch (e) { updateStatus('检查失败，无法连接 NbDNS', 'bad'); }
    finally { btn.disabled = false; }
}

async function installUpdate(btn) {
    if (!confirm('安装 v' + pendingVersion + ' 并重启 NbDNS？重启时 DNS 解析会中断几秒。')) return;
    try {
        btn.disabled = true;
        var before = await (await fetch('/api/version')).json();
        var r = await fetch('/api/update', { method: 'POST' });
        if (!r.ok) throw 0;
        updateStatus('正在下载并安装，完成后页面会自动刷新…');
        var deadline = Date.now() + 180000;
        var poll = setInterval(async function() {
            try {
                var v = await (await fetch('/api/version')).json();
                if (v.version !== before.version) { clearInterval(poll); location.reload(); return; }
                // The attempt finished without a new version: it failed or found nothing newer.
                if (v.update_attempts > before.update_attempts) {
                    clearInterval(poll); btn.disabled = false;
                    updateStatus(v.update_error ? '更新失败：' + v.update_error : '没有可安装的新版本', v.update_error ? 'bad' : 'muted');
                    if (!v.update_error) { pendingVersion = ''; btn.textContent = '检查更新'; }
                    return;
                }
            } catch (e) { /* restarting */ }
            if (Date.now() > deadline) {
                clearInterval(poll); btn.disabled = false;
                updateStatus('没有完成更新，请查看 NbDNS 的日志', 'bad');
            }
        }, 2000);
    } catch (e) { btn.disabled = false; updateStatus('无法开始更新', 'bad'); }
}

async function resetStats() {
    if (resetting) return;
    if (!confirm('清空全部统计？近 24 小时的数据、累计数字和所有排行都会被删除，无法恢复。')) return;
    var btn = byId('reset-stats-btn');
    try {
        resetting = true; btn.disabled = true;
        var r = await fetch('/api/stats/reset', { method: 'POST' });
        if (!r.ok) throw 0;
        rendered = {};
        await Promise.all([loadFast(), loadSlow()]);
    } catch (e) { btn.textContent = '清空失败，点击重试'; }
    finally { resetting = false; btn.disabled = false; }
}

document.addEventListener('DOMContentLoaded', function() {
    initTheme();
    initHelp();
    initMoreButtons();
    initRankingControls();
    loadFast(); loadSlow(); loadVer(); start();
    byId('theme-toggle-btn').addEventListener('click', toggleTheme);
    byId('check-update-btn').addEventListener('click', checkOrInstallUpdate);
    byId('reset-stats-btn').addEventListener('click', resetStats);
    byId('diagnose-form').addEventListener('submit', function(event) { event.preventDefault(); runDiagnosis(); });
    document.addEventListener('visibilitychange', function() {
        if (document.hidden) stop(); else { loadFast(); loadSlow(); start(); }
    });
});

window.addEventListener('beforeunload', stop);
