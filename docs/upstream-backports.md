# PocketBase backports in PgBase

This log records upstream changes that landed in PgBase and the fork behavior
each port needs to preserve. PgBase release tags identify fork releases. Use
source and fork commits to establish which upstream behavior is present.

## Landed backports

The v0.40.6-era port at `ecb62fec` is summarized in the
[changelog](../CHANGELOG.md#v0406-postgres-fork-backports). It includes bootstrap
cleanup, JSVM lifecycle and dependency updates, filesystem and thumbnail
handling, the BugStage updater, and smaller API fixes. The port keeps PgBase's
database pools, query routing, generated JSVM types and backup implementation.
The [v0.42.3 review](UPSTREAM_v0.42.3_REVIEW.md) captures the earlier inventory
and candidate analysis as of that review.

The following v0.42.x changes landed in `793f9fd8` (merged in `656b31ad`).

| Upstream change | PgBase implementation and compatibility |
|---|---|
| Reject stale or unknown auth tokens, including the dashboard recovery follow-up (v0.42.0–v0.42.1, `6ff009c2`, `457ae171`, `7a41c7b5`) | Preserves PgBase's bare session tokens and gives non-Bearer schemes such as OAuth client Basic auth to the route handler. Follow-up `3556f21b` lets sign-in, account recovery and the OAuth2 realtime subscription proceed with a stale token. See [request middleware](../apis/middlewares.go) and [stale-token tests](../apis/stale_token_test.go). |
| Accept realtime subscription IP changes while binding the OAuth redirect to a known IP (v0.42.3, `7b0cac5b`, `0a2caef0`) | The redirect accepts either the connection IP or the first OAuth subscription IP. Authenticated subscription identity checks and PostgreSQL-backed cross-instance event delivery are still in place. See [realtime](../apis/realtime.go) and [OAuth redirect](../apis/record_auth_with_oauth2_redirect.go). |
| Report S3 multipart completion errors inside an HTTP 200 response (v0.42.3, `6760e8ea`) | Shared S3 uploader behavior. See [multipart tests](../tools/filesystem/internal/s3blob/s3/uploader_test.go). |
| Guard cron shutdown against delayed ticker startup (v0.42.0, `3595f22c`) | Database-independent. A PgBase audit found a remaining start/stop race on the shared ticker. The local follow-up gives each start its own ticker and cancellation signal. See [cron implementation](../tools/cron/cron.go) and [tests](../tools/cron/cron_test.go). |
| Log benign client disconnects on successful responses at INFO (v0.42.0–v0.42.3, `fc871aec`, `f67b8feb`, `a9577e7f`, `b6f792e2`) | The request logger retains PgBase's instance scoping and PostgreSQL-safe log writes. See [request middleware](../apis/middlewares.go) and [log storage](../core/log_query.go). |
| Add `App.CountLogs` (v0.42.0, `7e0f8919`) | Adopted the count API. Kept PgBase's PostgreSQL log cleanup without upstream's SQLite checkpoint or automatic vacuum. See [log queries](../core/log_query.go). |

### Compatibility check at PgBase `7ae2ff9b`

The targeted tests passed on PostgreSQL 14 for stale-token handling, native
OAuth2 and SSO, realtime and OAuth redirects, log counts, backup/restore, and
extension asset hosting. The S3 multipart regression also passed. The cron
race was reproduced with `go test -race ./tools/cron -run '^TestCronStartStop$'`.
After the local scheduler correction, `go test -race -count=10 ./tools/cron`
passed. PocketBase MCP's native discovery, PKCE registration, route ownership,
and multi-instance isolation tests also passed against the local PgBase
checkout. The database checks used disposable PostgreSQL instances.

## Reviewed upstream releases

PocketBase v0.43.0 (`928fa9bcfc4744c5c3dc057d3766dd28984c2e99`) was reviewed
against v0.42.3 and PgBase `7ae2ff9b`. The review was static. Its candidates
remain pending.

- **JOIN alias generation** (`b82f4d6`) is the first candidate. Adapt quoting
  and alias length for PostgreSQL, then test joined rules and visibility
  across two instances.
- **OAuth2 callback confirmation** (`bcdd326`) needs a PgBase adaptation limited
  to the realtime callback. Verify native SSO, issuer discovery, and routing
  to the instance that owns the realtime subscription.
- **App-wide context and dbx APIs** (`b192382`, `8cd2680`) are deferred. Their
  interface changes affect MCP consumers and need to preserve shared
  transactions, cache publication, and backup/restore.
- **`x/net` update** (`067a463`) can be evaluated independently of the dbx
  change.

## Recording future backports

For each landed change, record the upstream tag and commit, the PgBase
commit, the behavior adopted, any fork-specific adjustments, and the tests
that ran. Keep proposed or skipped changes in the version review until they
land. For SQLite-specific changes, check for a PostgreSQL equivalent before
porting the behavior.

For changes on shared paths, verify the matching PgBase integration before
recording the port as complete.

- **Database and schema** use PostgreSQL migrations and test existing shared
  databases, instance scoping, and cross-instance cache and realtime behavior.
- **Auth and routing** exercise native OAuth2 and SSO, token exchange, passkeys,
  stale-token recovery, and MCP discovery as applicable.
- **Dashboard** rebuild the embedded bundle and check the extension loader,
  independent Settings and Extensions navigation, and routes affected by the port.
- **Storage and lifecycle** exercise PgBase's portable backup and restore,
  S3 compatibility, logs, and startup or shutdown as applicable.
