# famly-calendar

Export one child's parent-visible school events and closures as a read-only
iCalendar feed. The Go binary uses Chrome only for local login. The server
reads Famly directly and requires neither a browser nor a school API key.

## Desktop setup

Use Go 1.27.5 or newer and Chrome or Chromium. Set CHROME to the browser
executable if automatic discovery fails.

```sh
go build .
./famly-calendar login
./famly-calendar export
./famly-calendar serve
```

Sign in directly with Famly and open the desired child's Calendar. The first
matching child calendar request selects the child. The exporter checks the
session with a separate read before saving it. Inspect `.state/school.ics`
locally before publishing. You can also import this file into Google Calendar
for a one-time copy.

Treat `.state/session.json` like a password. It holds a parent session token,
child ID and selected client headers. It may authorize other actions as the
parent. Repeat login on expiry and replace the session on the server.
Famly's [internal API](https://help.famly.co/en-us/articles/13859542-api-access)
can change. The exporter only publishes titles and times, including one all-day
entry per closure date. It skips meals, care records, attendance and notes.

## Google Calendar subscription

Serve the HTTP endpoint behind an internet-reachable HTTPS reverse proxy.
In Google Calendar on a computer choose **Other calendars → + → From URL**.
Use `https://calendar.example.org/KEY.ics` with your hostname and the contents
of `.state/feed-key`. Anyone with this URL can read the calendar. Disable
request path logging at the proxy, keep the state directory private, and
rotate the key and resubscribe if the URL leaks.

The server refreshes at startup and every six hours. Google controls how
often it polls. The window spans 28 days back through 365 days ahead. Failed
refreshes preserve the last good snapshot. Monitor logs for failures, since
readiness checks only confirm that a feed exists.

| Variable | Default | Purpose |
| --- | --- | --- |
| STATE_DIR | .state | Writable private directory for snapshots and local credentials |
| SESSION_FILE | STATE_DIR/session.json | Session path, re-read on refresh |
| FEED_KEY | Generated in STATE_DIR/feed-key | 32 random bytes encoded as 64 hex characters |
| HTTP_ADDR | 127.0.0.1:8787 | Listen address, PORT overrides the default port |
| SCHOOL_TZ | America/Los_Angeles | IANA zone for calendar display, date ranges and local timestamps |
| ALLOW_EMPTY | 0 | Set to 1 to permit empty exports |

## Flux deployment

[deploy](deploy/) contains example resources for the bjw-s app-template
chart, External Secrets with OpenBao and Ceph block storage. Set the image tag
to an available GHCR release and pin its digest. Configure registry pull access
if the package is private. Supply the OpenBao item `famly-calendar` with
`session_json` (the full session file as a string) and `feed_key` (hex only).
The pod mounts the session read-only, runs as UID 65532 and stores the last
snapshot on a separate PVC. The service listens on port 8080. Use /healthz
for liveness and /readyz for readiness. Add the Flux Kustomization and HTTPS
route in the cluster repository. No public route is included here.

## Maintenance

Run `go test -race ./...` and `go vet ./...`. Tests use synthetic responses.

Install Renovate and the release GitHub App on the repository. Enable squash
merging and auto-merge. Require the go and build checks on main. Set the
Actions variable DADDY_RO_CLIENT_ID and secret DADDY_RO_PRIVATE_KEY for the
App with contents, issues and pull requests write access.

Renovate groups Go toolchain updates and auto-merges minor, patch and digest
updates. Use Conventional Commits. Release Please maintains a release PR on
main and requests a squash merge on Mondays at 15:23 UTC or by manual
dispatch. Version tags publish signed linux/amd64 and linux/arm64 images
with provenance and an SBOM at ghcr.io/jfroy/famly-calendar.

## Monitoring

Scrape `/metrics` internally with Prometheus or VictoriaMetrics. Keep this path
off public routes. The endpoint exposes no event details or identifiers.

- Alert when `famly_calendar_credentials_rejected == 1` (latest refresh got
  HTTP 401 or 403). Renew the session with `login` and replace the session
  file while preserving the feed key.
- Alert when `time() - famly_calendar_last_success_timestamp_seconds > 25200`
  for ten minutes. Zero means no successful export. Restarts recover the
  timestamp from the snapshot file, so an old cache cannot appear fresh.
- Use `absent_over_time(famly_calendar_last_success_timestamp_seconds[15m])`
  to detect a missing target. Inspect `famly_calendar_export_failures_total`
  and `famly_calendar_last_attempt_timestamp_seconds` when troubleshooting.
