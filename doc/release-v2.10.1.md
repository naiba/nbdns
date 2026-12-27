# v2.10.1 — Subscription retries

- Temporary network errors and HTTP 408, 429 and 5xx responses trigger up to three retries for affected filter and routing lists. NbDNS waits 30 seconds, then 2 minutes, then 10 minutes.
- The active rules stay available while downloads recover. Successful subscriptions keep their normal update schedule.
- Setting `filter_update_interval_hours` to `-1` disables both periodic refreshes and retries. Existing v2 configurations need no migration. Automatic updates may restart the service.
