# API Changelog & Breaking Changes: v0.41.8 → v0.42.0

This guide summarizes all **breaking API changes**, **notable behavior changes**, and **new APIs** when upgrading a Go, JSVM, or HTTP client application from **PgBase v0.41.x (`v0.41.7` / `v0.41.8`)** to **PgBase v0.42.0** (which also incorporates upstream PocketBase v0.42.0–v0.43.1 backports and PostgreSQL performance work).

> **Version note:** PgBase `v0.42.0` requires **Go 1.27.3 or later** (Go 1.27.5 recommended for release builds). See [CHANGELOG.md](../CHANGELOG.md#v0420) for the full release notes and [docs/backports/v0.43.md](backports/v0.43.md) for detailed upstream backport notes.

---

## 1. Breaking Changes (Go & JSVM)

### 1.1 New Go module path (`github.com/compdani/pb-postgress`)
PgBase now publishes under its own module path instead of aliasing `github.com/pocketbase/pocketbase`.

- **Action required:**
  1. Replace every `github.com/pocketbase/pocketbase` import across your `.go` files (including generated files in `migrations/`) with `github.com/compdani/pb-postgress`.
  2. Drop the old `require` and `replace` directives from `go.mod` and depend on PgBase directly:
     ```sh
     go mod edit -droprequire github.com/pocketbase/pocketbase -dropreplace github.com/pocketbase/pocketbase
     go get github.com/compdani/pb-postgress@v0.42.0
     ```
  3. Update any build flags from `-X github.com/pocketbase/pocketbase.Version=...` to `-X github.com/compdani/pb-postgress.Version=...`.

### 1.2 `dbx` module path & `Unwrap()` requirement
PgBase upgraded `dbx` to `ganigeorgiev.com/pocketbase/dbx` v1.14.0.

- **Action required:**
  1. Replace `github.com/pocketbase/dbx` imports with `ganigeorgiev.com/pocketbase/dbx` and run `go mod tidy`.
  2. On `app.WithContext(ctx)` copies and inside transactions, `DB()`, `ConcurrentDB()`, `NonconcurrentDB()`, `AuxDB()`, `AuxConcurrentDB()`, and `AuxNonconcurrentDB()` return wrapper builders. Always call `.Unwrap()` before type-asserting `*dbx.DB` or `*dbx.Tx`:
     ```go
     // Before
     db := app.ConcurrentDB().(*dbx.DB)

     // After
     db := app.ConcurrentDB().Unwrap().(*dbx.DB)
     ```

### 1.3 App-wide `Context()` / `WithContext(ctx)` (removed `*WithContext` methods & `ctx` parameters)
Context propagation now flows through `app.WithContext(ctx)` instead of per-method `ctx` arguments or event fields.

| Removed (`v0.41.x`) | Replacement (`v0.42.0`) |
| --- | --- |
| `app.SaveWithContext(ctx, m)` | `app.WithContext(ctx).Save(m)` |
| `app.SaveNoValidateWithContext(ctx, m)` | `app.WithContext(ctx).SaveNoValidate(m)` |
| `app.DeleteWithContext(ctx, m)` | `app.WithContext(ctx).Delete(m)` |
| `app.ValidateWithContext(ctx, m)` | `app.WithContext(ctx).Validate(m)` |
| `app.AuxSaveWithContext(ctx, m)` (and `AuxSaveNoValidate*`, `AuxDelete*`) | `app.WithContext(ctx).AuxSave(m)` (and `AuxSaveNoValidate`, `AuxDelete`) |
| `app.CreateBackup(ctx, name)` | `app.WithContext(ctx).CreateBackup(name)` |
| `app.RestoreBackup(ctx, name)` | `app.WithContext(ctx).RestoreBackup(name)` |
| `app.RestoreBackupWithOptions(ctx, name, opts)` | `app.WithContext(ctx).RestoreBackupWithOptions(name, opts)` |
| `e.Context` on `ModelEvent`, `RecordEvent`, `CollectionEvent`, `BackupEvent` | `e.App.Context()` |
| `PreValidate(ctx, app)` / `PostValidate(ctx, app)` | `PreValidate(app)` / `PostValidate(app)` (use `app.Context()`) |
| `Field.ValidateValue(ctx, app, record)` | `Field.ValidateValue(app, record)` |
| `Field.ValidateSettings(ctx, app, collection)` | `Field.ValidateSettings(app, collection)` |
| `RecordInterceptor.Intercept(ctx, app, record, action, next)` | `RecordInterceptor.Intercept(app, record, action, next)` |
| `forms.RecordUpsert.SetContext(ctx)` | Pass `app.WithContext(ctx)` to `forms.NewRecordUpsert` / `form.SetApp` |

- **JSVM:** Use `$app.withContext(new TimeoutContext(seconds))` and call `ctx.cancel()` when finished (PgBase also accepts fractional seconds and throws a catchable `TypeError` on invalid timeouts).

### 1.4 `ExpandFetchFunc` signature change & hidden relation expand restriction
Non-superusers can no longer expand hidden `relation` fields (directly or via `<collection>_via_<field>` back-relations).

- **Action required (Go & JSVM):** Custom fetch callbacks passed to `app.ExpandRecord` / `app.ExpandRecords` now receive `*core.RelationField` instead of `*core.Collection`:
  ```go
  // Before
  func(relCollection *core.Collection, relIds []string) ([]*core.Record, error)

  // After
  func(relField *core.RelationField, relIds []string) ([]*core.Record, error) {
      relCollection, err := app.FindCachedCollectionByNameOrId(relField.CollectionId)
      ...
  }
  ```

---

## 2. Behavioral & Security Changes (Review Before Upgrading)

### 2.1 Parallel PostgreSQL write transactions (`READ COMMITTED`)
`NonconcurrentDB()` and `RunInTransaction` no longer serialize all writes on a single connection per process; they now run in parallel on a dedicated write pool defaulting to **20 connections** (configurable live from **1 to 50** under **Settings → Application → Database** / `database.maxWriteConns`), and `AuxNonconcurrentDB()` shares `ConcurrentDB()`.

- **Lost-update risk in custom hooks/handlers:** Any transaction that reads a record, computes a new value from it (e.g., incrementing a counter or debiting a balance), and saves it back **must lock the row** using `core.LockForUpdate`:
  ```go
  record, err := txApp.FindRecordById("counters", id, core.LockForUpdate)
  ```
- **Deadlocks:** Parallel transactions locking rows in opposite orders can fail with PostgreSQL `SQLSTATE 40P01` (not automatically retried).
- **PostgreSQL `max_connections`:** Each PgBase instance can now open up to `database.maxWriteConns` (default `20`, max `50`) write connections in addition to `database.maxReadConns` (default `120`, max `500`). Tune these live under **Settings → Application → Database** and size PostgreSQL's `max_connections` accordingly in multi-instance deployments.

### 2.2 `pgx` query execution mode (`exec`) & selective statement caching
PgBase switched the default `pgx` execution mode from `describe_exec` (2 round trips) to `exec` (1 round trip) and enables selective prepared statement caching for repeated read-only record queries (auto-disables behind PgBouncer-style transaction poolers).

- **Raw SQL `[]byte` parameters (Go):** Under `exec` mode, `pgx` encodes `[]byte` as `bytea`. Custom Go raw SQL queries binding `[]byte` into `TEXT` or `JSONB` columns must pass `string(b)` instead (or set `default_query_exec_mode=describe_exec` in the DSN).
- **Disabling statement caching:** Toggle `Enable prepared statement cache` off under **Settings → Application → Database** (`database.statementCache: false`), or add `default_query_exec_mode=exec` to the DSN to keep single-round-trip execution without prepared statement caching.

### 2.3 Strict auth token rejection, hosted OAuth2 & passkey hardening (HTTP)
- **Unknown/expired tokens:** Requests with an invalid or expired `Authorization` Bearer token now return **`401 Unauthorized`** via `pbRejectUnknownToken` instead of falling back to guest access. Sign-in / account-recovery endpoints and the `@oauth2` realtime subscription ignore stale tokens; non-Bearer schemes (e.g. `Basic`) pass through to route handlers.
- **Hosted OAuth2 forms:** Sign-in and logout form posts require an `Origin` header matching the public origin. Behind an HTTPS reverse proxy, preserve `Host` and forward `X-Forwarded-Proto: https` (or configure a same-host HTTPS Application URL). Cross-site logout requests require confirmation, and hosted sign-in shares auth endpoint rate limits.
- **Passkeys:** Custom origins require an explicit RP ID, and verified challenges are single-use.

### 2.4 Record validation, updates, `?fields=` picker, and caching nuances
- **Unchanged relation IDs on update:** `RelationField.ValidateValue` no longer re-queries the database for relation IDs that were already saved on the record (only newly added IDs are checked).
- **Updating deleted records:** `app.Save(record)` on an existing record deleted concurrently now returns `sql.ErrNoRows` (checked via `RowsAffected()`).
- **`?fields=` picker:** Only requested fields are validated/converted (invalid data in unrequested fields no longer errors), and errors returned by custom picker modifiers are now propagated instead of ignored.
- **File storage host/mode cache:** `NewFilesystemForCollection` caches `_fileConfig` / `_fileHosts` for up to **1 second** (cleared immediately on local writes), so host changes from another instance take up to 1 second to appear. `FileMode()` and `FileHost()` still query PostgreSQL directly.
- **Filter JOIN aliases:** Internal JOIN alias delimiter changed from `_` to `-`, and aliases exceeding PostgreSQL's 63-byte identifier limit are shortened with a deterministic hash (only affects code inspecting generated SQL).
- **Sibling `expand` enrich hook order:** Independent top-level `expand` paths now fetch in parallel; `OnRecordEnrich` hooks still run one at a time per request, but their relative order across sibling expand branches is no longer fixed.

---

## 3. New Go APIs in v0.42.0

| API | Package | Description |
| --- | --- | --- |
| `app.Context()` / `app.WithContext(ctx)` | `core` | App-wide context propagation for queries, transactions, saves, filesystems, and backups |
| `core.LockForUpdate` | `core` | `FOR UPDATE` query filter for safe read-modify-write inside parallel transactions |
| `core.ExpandRecordsConcurrently(...)` | `core` | Concurrent expansion of independent top-level relation paths |
| `core.EvalStaticRule(col, rule, info)` | `core` | In-Go evaluation of pure request-only API rules without a DB query |
| `app.CountLogs(exprs...)` | `core` | Count matching rows in `_logs` scoped to the current instance |
| `security.DecodeJWT` / `(*UnverifiedJWT).Verify` | `tools/security` | Single-pass JWT decode and HMAC-SHA256 verification |
| `(*Store).View(fn)` | `tools/store` | Read multiple entries from a `Store` under a single read lock |
| `(*Hook).HasHandlersFor(tags, ignoreIds...)` | `tools/hook` | Check whether non-ignored handlers match tags before firing an event |
