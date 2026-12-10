# v2.7.0 — Rolling rankings, verified updates and a reworked dashboard

No configuration migration is required. Existing installations with automatic updates may install this release and restart. **Lifetime rankings are discarded on upgrade** (see below); counters are kept.

## Fixes

- **Rankings were frozen.** A full ranking replaced its lowest entry with every unseen name and restarted that name at one, so the newcomer was evicted next: once 200 names were tracked, a name queried thousands of times never entered the ranking and the dashboard showed old history. Rankings now cover the last 24 hours (hourly buckets) and the last 7 days (daily UTC buckets), each bucket bounded with the Space-Saving algorithm, which lets new names in. Rare names may be slightly undercounted; inherited counts are never reported. The old lifetime rankings are not migrated. Rolling windows also stop keeping every device's history indefinitely and limit the effect of an IP address moving to another device.
- **Self-update installed unverified downloads.** Every release now publishes `<archive>.sha256` next to each archive, and an update is installed only when the downloaded archive matches it. A release without the file, with a malformed file or with a mismatching archive is refused, the running binary is left untouched and the error is logged. This catches corrupted or truncated downloads; it does not protect against a compromised release, since the checksum comes from the same place. `checksums.txt` is no longer published.
- Updates never downgrade: a "latest" release older than the running version is ignored.
- Failed updates are logged once per distinct error instead of only in debug logs.
- "检查更新" on the dashboard installed the update and restarted while reporting that no update existed. `POST /api/check-update` now only reports the newest version; `POST /api/update` installs it. The dashboard asks for confirmation, then reloads when the new version runs or shows why the update failed (`update_attempts` and `update_error` in `/api/version`).

## Changes

- New `auto_update` setting (default `true`). `false` stops the periodic check; updates can still be installed from the dashboard.
- `/api/stats` accepts `window=24h|7d` and `client=<address>` for the rankings, and `rankings=0` for a light snapshot without rankings and the ECS repair list. The response gains `ranking_window`, `ranking_client`, and `domain_count` / `last_fixed` in `ecs_blackhole`.
- Dashboard:
  - A status line states whether anything needs attention: an upstream with an error rate of 10% or more or a P95 above two seconds, failed queries above 5% over the last two hours, or a subscription that failed to update.
  - Rankings moved to the top with a 24-hour / 7-day switch. Clicking a device restricts the rankings to it; clicking a domain diagnoses it. The failed-domain and private-address rankings appear only when they have entries, and the ECS repair list is collapsed until opened.
  - Explanations moved from hover-only tooltips, which do not work on phones, to "?" buttons; labels use plain wording.
  - The page polls a light snapshot every 3 seconds and the rankings every 30 seconds instead of the full statistics every 3 seconds, and redraws only what changed, which keeps text selections and opened lists.
  - Lifetime totals are reduced to queries, blocked and failed; the lifetime hit rate mixed several counting methods and is no longer shown.
- Recording a query costs about 250 ns for a known name (was about 145 ns) because it is counted in an hourly and a daily bucket; an unseen name in full buckets costs about 8 µs.

## Validation

Tests cover a new name entering a full ranking and reporting no more than its true count, bounded buckets and client lists, window roll-over with an injected clock, per-client rankings, persistence and expiry of buckets, discarding legacy rankings, the light snapshot, installing a verified release against a local GitHub API server, refusing tampered, truncated, unverified or malformed releases, never downgrading, check and install endpoints, update status in `/api/version`, the new `/api/stats` parameters and the `auto_update` setting. A GoReleaser snapshot confirmed the per-archive checksum files. The dashboard was checked in a browser at 1280, 1000 and 390 pixels, including the device filter, window switch, click-to-diagnose, help buttons, status warnings, and the update flow for an available, a failing and a successful update. Local release checks run `go test -race ./...`, `go vet ./...`, `go build ./...` and the 32-bit CI targets.
