# v2.9.0 — Upstream priority

Overlapping rules used to send the same question to every matching upstream. A no-ECS exception could still disclose the configured subnet through a broader rule, even if the exception won the race.

```json
{
  "serve_addr": "127.0.0.1:8853",
  "upstreams": [
    {"address": "https://dns.google/dns-query"},
    {"address": "https://dns.example/dns-query", "match": [".example.com"]},
    {"address": "https://1.1.1.1/dns-query", "match": ["pay.example.com", ".pay.example.com"], "priority": 10, "ecs": ""}
  ]
}
```

- Matching dedicated upstreams take precedence over defaults, regardless of priority. Within the selected group only the highest `priority` is queried. Equal priorities race. Neither failure nor dashboard diagnosis sends the query to lower priorities.
- `priority` is an integer from 0 to 65535. Omitted or zero preserves existing race groups and cache namespaces. Changes to priority isolate cached answers.
- Inline rules now ignore DNS letter case. Use inline rules for exceptions that must work before subscription lists load.
- No v2 configuration migration is required. Upgrade before adding priorities: older versions ignore the field. Automatic updates may restart the service.
