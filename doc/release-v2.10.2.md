# v2.10.2 — GitHub REST API update

- Version checks, release downloads and checksum downloads use GitHub REST API `2026-03-10`.
- The updater selects a stable release for the current platform and verifies the ZIP against the matching `.sha256` file before replacing the executable. It will not downgrade or reinstall the current version.
- Public release checks need no credentials. For authenticated requests, set `GITHUB_TOKEN` in the service environment. The updater no longer runs Git to read `github.token`.
- Existing v2 DNS configurations need no migration. Automatic updates may restart the service.
