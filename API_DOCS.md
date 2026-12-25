# API_DOCS — Go Framework Reference for AI Agents

> **Audience:** AI agents and automated tooling building on **PgBase v0.42.0**.
>
> **Scope:** Go framework API — lifecycle, PostgreSQL pools & transactions, hooks, routes, `core.App`, `*core.BaseApp`, multi-instance & performance helpers, and testing.
> For breaking changes from `v0.41.8` to `v0.42.0` see [docs/api-changelog-v0.42.0.md](docs/api-changelog-v0.42.0.md). For REST endpoints and deployment guides see [README.md](README.md) and [docs/README.md](docs/README.md). For standard upstream PocketBase concepts see [upstream Go docs](https://pocketbase.io/docs/go-overview/).

## Identity

**PgBase** is a PostgreSQL-backed fork of upstream [PocketBase](https://pocketbase.io) with its own Go module, `github.com/compdani/pb-postgress`.

- Import `github.com/compdani/pb-postgress`, `.../core`, `.../apis`, etc. The package layout and most APIs match upstream, but the module path differs so upstream Go code needs its imports updated. See [docs/backports/README.md](docs/backports/README.md) for upstream backport details.
- **PostgreSQL is the only database backend.** There is no SQLite runtime backend (MySQL support was also removed). SQLite is used only to read `data.db` when restoring imported upstream PocketBase backups.
- Configure the database with `--dbDSN`, `PB_DB_DSN`, `pocketbase.Config{DBDSN: ...}`, or `pb_data/db.json` (written by the web installer). Without a DSN, `serve` starts only the setup installer (`/_/#/pbinstall/<token>`).

### Dependency

```sh
go get github.com/compdani/pb-postgress@v0.42.0
```

Requires **Go 1.27.3 or later**. No `replace` directive is needed. (Releases up to `v0.41.7` still declared `github.com/pocketbase/pocketbase` and required a `replace` directive; see [docs/api-changelog-v0.42.0.md](docs/api-changelog-v0.42.0.md) for upgrading from `v0.41.8` to `v0.42.0`.)

---

## Architecture

Everything lives in **one shared PostgreSQL database** (using `UTF8` encoding) so multiple PgBase instances can run against the same database simultaneously:

| Data | Storage | Notes |
| --- | --- | --- |
| Collections, records, views, settings, migrations | Shared PostgreSQL | Standard `_collections`, `_params`, `_migrations`, and per-collection tables |
| Auth satellites & OAuth2 / passkeys | Shared PostgreSQL | `_superusers`, `_mfas`, `_otps`, `_externalAuths`, `_authOrigins`, `_oauth2Codes`, `_passkeys`, `_oauth2ServerRoot` |
| Activity logs | Shared PostgreSQL | `_logs` (scoped per `instanceId`), written in bulk batches on the concurrent pool |
| Multi-instance coordination | Shared PostgreSQL | `_instances`, `_cacheVersions`, `_realtimeBoots`, `_realtimeEvents` |
| File storage metadata & feed | Shared PostgreSQL | `_fileConfig`, `_fileHosts`, `_fileChanges`, `_fileDeleteQueue` |
| Uploaded file blobs | Local disk, remote file server (`cmd/bucket` or full instance), or S3 | Configured once per database; see [docs/file-storage.md](docs/file-storage.md) |
| Local bootstrap config | `pb_data/db.json` | Stores DSN, `instanceId`, and `setupPending` flag (owner-only permissions) |

### Connection pools, transactions & query execution

Source: [core/base.go](core/base.go), [core/database_config.go](core/database_config.go), [core/db_executor.go](core/db_executor.go), [core/db_tx.go](core/db_tx.go)

- **Read / auxiliary pool (`ConcurrentDB()`, `AuxConcurrentDB()`, `AuxNonconcurrentDB()`):** Uses up to `database.maxReadConns` connections (default `120`, min `1`, max `500`; idle default `15`, min `1`, max `100`, configurable at runtime under **Settings → Application → Database** or via `DataMaxOpenConns`/`DataMaxIdleConns`). Activity log batches use `AuxNonconcurrentDB()` on this pool so they never stall main record writes.
- **Write pool (`NonconcurrentDB()`):** Despite the upstream-compatible name, `NonconcurrentDB()` is **not** limited to a single connection. It uses a dedicated pool of up to `database.maxWriteConns` connections (default `20`, min `1`, max `50`, configurable at runtime under **Settings → Application → Database**), so `Save`, `Delete`, and `RunInTransaction` run in parallel.
- **`DB()` / `AuxDB()`:** Route `SELECT`/`WITH` queries to the concurrent pool and writes to the write pool (or return the single active `*dbx.Tx` wrapper when inside a transaction). Always call `.Unwrap()` before asserting `*dbx.DB` or `*dbx.Tx`.
- **Transaction isolation & row locking:** Transactions run in parallel under PostgreSQL's default `READ COMMITTED` isolation. Any read-modify-write inside `RunInTransaction` must lock the row when fetching it with `core.LockForUpdate`:
  ```go
  err := app.RunInTransaction(func(txApp core.App) error {
      record, err := txApp.FindRecordById("counters", id, core.LockForUpdate)
      if err != nil {
          return err
      }
      record.Set("count", record.GetInt("count")+1)
      return txApp.Save(record)
  })
  ```
  Conflicting lock orders can return PostgreSQL deadlock error `SQLSTATE 40P01`.
- **Query execution & selective statement caching:** Defaults to `pgx.QueryExecModeExec` (1 round trip, uncached) plus selective prepared statement caching for frequently repeated read-only record queries (by-ID lookups and parameterless selects outside of transactions, views, and external collections). Stale plans after DDL are retried uncached, and the cache disables itself automatically behind poolers that do not support prepared statements (e.g. PgBouncer in transaction mode). Override via DSN (`default_query_exec_mode=exec` or `default_query_exec_mode=describe_exec`).

---

## App Lifecycle

Source: [pocketbase.go](pocketbase.go), [core/base.go](core/base.go)

| Step | API | Notes |
| --- | --- | --- |
| Create | `pocketbase.New()` or `pocketbase.NewWithConfig(Config)` | App is **not** bootstrapped yet — no DB, settings, or migrations |
| Register hooks | `app.OnServe().BindFunc(...)`, `app.OnRecordCreate(...).BindFunc(...)` | Register **before** `Start()` / `Bootstrap()` |
| Start | `app.Start()` | Registers CLI commands (`serve`, `superuser`, `migrate`, etc.), calls `Bootstrap()`, starts server |
| Manual serve | `app.Bootstrap()` then `apis.Serve(app, config)` | For embedding without CLI ([apis/serve.go](apis/serve.go)) |

### Bootstrap sequence (internal)

1. `initDataDB()` — loads DSN from `Config.DBDSN` → `PB_DB_DSN` → `pb_data/db.json` and opens `concurrentDB` + `nonconcurrentDB` pools
2. `initAuxDB()` — attaches `auxConcurrentDB` / `auxNonconcurrentDB` to the concurrent pool
3. `initLogger()` — initializes batched `_logs` writer (multi-row `INSERT` when no custom `_logs` model hooks are bound)
4. `RunSystemMigrations()` — ensures system tables and schema exist in PostgreSQL
5. `initInstance()` — ensures this instance's row exists in `_instances` and warms the scope cache
6. `ReloadCachedCollections()` — loads `_collections` into the in-memory store (with indexed lookup)
7. `ReloadSettings()` — loads `_params` settings (shared + optional per-instance row)
8. `cacheSync.start()` — starts PostgreSQL `LISTEN pb_cache` + polling sync, realtime auth sweep, and (when `PB_REALTIME_BUS=1`) cross-instance realtime bus

### Minimal canonical example

```go
package main

import (
	"log"
	"os"

	"github.com/compdani/pb-postgress"
	"github.com/compdani/pb-postgress/apis"
	"github.com/compdani/pb-postgress/core"
)

func main() {
	app := pocketbase.NewWithConfig(pocketbase.Config{
		DBDSN: os.Getenv("PB_DB_DSN"), // or pass --dbDSN on the CLI
	})

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		api := se.Router.Group("/api/custom").Bind(apis.RequireAuth("users"))

		api.POST("/increment/{id}", func(re *core.RequestEvent) error {
			return re.App.RunInTransaction(func(txApp core.App) error {
				rec, err := txApp.FindRecordById("counters", re.Request.PathValue("id"), core.LockForUpdate)
				if err != nil {
					return re.NotFoundError("", err)
				}
				rec.Set("value", rec.GetInt("value")+1)
				if err := txApp.Save(rec); err != nil {
					return err
				}
				return re.JSON(200, rec)
			})
		})

		return se.Next()
	})

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}
```

### Entry point types

| Type | File | Role |
| --- | --- | --- |
| `pocketbase.PocketBase` | [pocketbase.go](pocketbase.go) | CLI launcher; embeds `core.App` |
| `pocketbase.Config` | [pocketbase.go](pocketbase.go) | `DBDSN`, `DBDriver`, `DefaultDataDir`, `DefaultDev`, `DefaultEncryptionEnv`, `DefaultQueryTimeout`, `DataMaxOpenConns`, `DataMaxIdleConns`, `AuxMaxOpenConns`, `AuxMaxIdleConns`, `DBConnect`, `HideStartBanner` |
| `core.BaseAppConfig` | [core/base.go](core/base.go) | Underlying app config (also includes `RealtimeBus bool`, overridden by `PB_REALTIME_BUS=1`) |
| `core.App` | [core/app.go](core/app.go) | Main interface — do not implement manually |
| `core.BaseApp` | [core/base.go](core/base.go) | Default implementation; unwrap via `core.AsBaseApp(app)` |

---

## Hook System

Source: [core/base.go](core/base.go), [tools/hook/](tools/hook/)

### Agent-critical patterns

1. **Every handler must call `e.Next()`** or the chain stops.
2. **Tagged hooks** filter by collection ID or name: `app.OnRecordCreate("orders")`.
3. **Priority:** lower `hook.Handler.Priority` runs first.
4. **Bind styles:** `BindFunc(fn)` shorthand, or `Bind(&hook.Handler[T]{Id, Priority, Func})`.

```go
app.OnRecordCreate("orders").BindFunc(func(e *core.RecordEvent) error {
	e.Record.Set("status", "pending")
	return e.Next()
})
```

### Lifecycle hooks

| Hook | Event | When to use |
| --- | --- | --- |
| `OnBootstrap()` / `OnBootstrapClear()` | `*BootstrapEvent` | Post-DB init or teardown work |
| `OnServe()` | `*ServeEvent` | Custom routes, middleware, static files, UI extensions |
| `OnTerminate()` | `*TerminateEvent` | Cleanup on shutdown |
| `OnBackupCreate()` / `OnBackupRestore()` | `*BackupEvent` | Backup / restore hooks |
| `OnSettingsReload()` | `*SettingsReloadEvent` | After settings are replaced |

`ServeEvent` fields: `App`, `Router`, `Server`, `CertManager`, `Listener`, `InstallerFunc`, `UIExtensions`.

### Record hooks (preferred over model hooks)

| Hook | Phase |
| --- | --- |
| `OnRecordValidate` | Before validation |
| `OnRecordCreate` / `OnRecordUpdate` / `OnRecordDelete` | Pre-execute |
| `OnRecordCreateExecute` / `OnRecordUpdateExecute` / `OnRecordDeleteExecute` | At execute time (inside write tx) |
| `OnRecordAfterCreateSuccess` / `OnRecordAfterUpdateSuccess` / `OnRecordAfterDeleteSuccess` | After commit |
| `OnRecordAfterCreateError` / `OnRecordAfterUpdateError` / `OnRecordAfterDeleteError` | On error / rollback |
| `OnRecordEnrich` | Response shaping / computed fields |

Model-level equivalents exist (`OnModelCreate`, `OnModelValidate`, etc.), but prefer record hooks for record work. Note that registering an untagged `OnModelCreate*` / `OnModelValidate` hook forces `_logs` batches off the fast bulk multi-row `INSERT` path onto per-row inserts so those hooks fire.

### Collection & API request hooks

- **Collections:** `OnCollectionValidate`, `OnCollectionCreate*`, `OnCollectionUpdate*`, `OnCollectionDelete*`.
- **CRUD requests:** `OnRecordsListRequest`, `OnRecordViewRequest`, `OnRecordCreateRequest`, `OnRecordUpdateRequest`, `OnRecordDeleteRequest`, `OnCollectionsListRequest`, `OnCollectionViewRequest`, `OnCollectionCreateRequest`, `OnCollectionUpdateRequest`, `OnCollectionDeleteRequest`, `OnCollectionsImportRequest`, `OnBatchRequest`.
- **Auth requests:** `OnRecordAuthRequest`, `OnRecordAuthWithPasswordRequest`, `OnRecordAuthWithOAuth2Request`, `OnRecordAuthRefreshRequest`, `OnRecordRequestPasswordResetRequest`, `OnRecordConfirmPasswordResetRequest`, `OnRecordRequestVerificationRequest`, `OnRecordConfirmVerificationRequest`, `OnRecordRequestEmailChangeRequest`, `OnRecordConfirmEmailChangeRequest`, `OnRecordRequestOTPRequest`, `OnRecordAuthWithOTPRequest`.
- **Files / Settings / Mail / Realtime:** `OnFileDownloadRequest`, `OnFileTokenRequest`, `OnSettingsListRequest`, `OnSettingsUpdateRequest`, `OnMailerSend`, `OnMailerRecord*Send`, `OnRealtimeConnectRequest`, `OnRealtimeMessageSend`, `OnRealtimeSubscribeRequest`.

### Save execution order

```text
OnRecordCreate → OnRecordValidate → OnRecordCreateExecute → INSERT
→ OnRecordAfterCreateSuccess (fires after transaction commit)
```

Update and delete follow the same pattern with their respective hooks.

---

## Custom Routes and Middleware

Sources: [apis/base.go](apis/base.go), [apis/middlewares.go](apis/middlewares.go), [core/event_request.go](core/event_request.go)

### Registering routes

```go
app.OnServe().BindFunc(func(se *core.ServeEvent) error {
	se.Router.GET("/health", func(re *core.RequestEvent) error {
		return re.String(200, "ok")
	})

	api := se.Router.Group("/api/custom").Bind(apis.RequireAuth("users"))
	api.POST("/action", handler)

	return se.Next()
})
```

Built-in API routes live under `/api` (plus `/files/{storagePath...}` for shared file hosting and `/.well-known/*` for OAuth2/OIDC discovery). Custom routes on `se.Router` do **not** get `/api` automatically.

### Default middleware stack (global)

Registered in `apis.NewRouter` (executed in priority order):

1. `activityLogger()`
2. `panicRecover()`
3. `loadAuthToken()`
4. `superuserIPsWhitelist()`
5. `securityHeaders()`
6. `rateLimit()`
7. `BodyLimit(DefaultMaxBodySize)`
8. `rejectUnknownToken()` (runs last at priority `9999`; rejects invalid/expired Bearer tokens with `401`, leaving non-Bearer schemes like `Basic` alone; unbound on sign-in routes)

### Exported middleware (`apis` package)

| Function | Purpose |
| --- | --- |
| `RequireAuth(collections...)` | Record JWT required (optionally restricted by collection name) |
| `RequireSuperuserAuth()` | Superuser only (`_superusers`) |
| `RequireGuestOnly()` | Must NOT have auth token |
| `RequireSuperuserOrOwnerAuth(param)` | Superuser or record owner matching path param |
| `RequireSameCollectionContextAuth(param)` | Auth collection matches route collection param |
| `BodyLimit(bytes)` | Request size cap |
| `CORS(config)` | CORS headers |
| `Gzip()` / `GzipWithConfig()` | Compression |
| `SkipSuccessActivityLog()` | Suppress success activity logs |
| `Static(fsys, indexFallback)` | Static file serving |
| `WrapStdHandler(h)` | Bridge std `http.Handler` |
| `WrapStdMiddleware(m)` | Bridge std middleware |

### `core.RequestEvent`

Embeds `router.Event`. Key helpers: `String`, `JSON`, `HTML`, `XML`, `Blob`, `Stream`, `NoContent`, `Redirect`, `BindBody`, `Next`, `BadRequestError`, `UnauthorizedError`, `ForbiddenError`, `NotFoundError`, `TooManyRequestsError`, `InternalServerError`, `RealIP()`, `RequestInfo()`, `HasSuperuserAuth()`.

Fields: `App`, `Auth *Record`, `Request`, `Response`.

---

## `core.App` Method Groups

Source: [core/app.go](core/app.go) — full godoc lives there.

| Group | Key methods |
| --- | --- |
| Lifecycle | `Bootstrap()`, `ClearBootstrap()`, `IsBootstrapped()`, `DataDir()`, `IsDev()`, `Settings()`, `Store()`, `Cron()`, `ReloadSettings()`, `Restart()` |
| Collections | `FindCollectionByNameOrId`, `FindCachedCollectionByNameOrId`, `FindAllCollections`, `CollectionQuery`, `Save`, `ImportCollections`, `SyncRecordTableSchema`, `TruncateCollection`, `IsCollectionNameUnique` |
| Records | `FindRecordById`, `FindRecordsByIds`, `FindAllRecords`, `FindFirstRecordByData`, `FindRecordsByFilter`, `FindFirstRecordByFilter`, `CountRecords`, `RecordQuery`, `Save`, `SaveNoValidate`, `Delete`, `ExpandRecord`, `ExpandRecords` |
| Auth | `FindAuthRecordByToken`, `FindAuthRecordByEmail`, `CanAccessRecord` |
| Auth satellites | `FindAllMFAsByRecord`, `FindAllOTPsByRecord`, `FindAllExternalAuthsByRecord`, `FindAllAuthOriginsByRecord` |
| DB | `DB()`, `ConcurrentDB()`, `NonconcurrentDB()` (parallel write pool, default 20 conns, configurable 1–50), `AuxDB()`, `AuxConcurrentDB()`, `AuxNonconcurrentDB()` (shares concurrent pool) — call `.Unwrap()` before asserting `*dbx.DB` / `*dbx.Tx` |
| Transactions | `RunInTransaction(fn)` (parallel PostgreSQL `READ COMMITTED`; use `core.LockForUpdate` for read-modify-write), `AuxRunInTransaction(fn)`, `TxInfo().OnComplete(fn)` |
| Files / mail | `NewFilesystem`, `NewFilesystemForCollection`, `NewBackupsFilesystem`, `NewMailClient` |
| Migrations | `RunSystemMigrations`, `RunAppMigrations`, `RunAllMigrations` — register via `core.AppMigrations` |
| Realtime | `SubscriptionsBroker()` |
| Context | `Context()`, `WithContext(ctx)` — shallow copy whose queries, transactions, saves, and backups use `ctx` |
| Backups | `CreateBackup(name)`, `RestoreBackup(name)`, `RestoreBackupWithOptions(name, opts)` — portable backups (and restore of PocketBase v0.23.0–v0.41.x backups) |
| Unsafe | `UnsafeWithoutHooks()` — shallow copy without hooks; do not use for normal CRUD |

### Collection types

```go
core.CollectionTypeBase = "base"
core.CollectionTypeAuth = "auth"
core.CollectionTypeView = "view"
```

### Concurrency & Performance Helpers

| Helper | Package | Purpose |
| --- | --- | --- |
| `core.LockForUpdate` | `core` | Query filter adding `FOR UPDATE` for read-modify-write inside parallel `RunInTransaction` calls (non-view collections only) |
| `core.ExpandRecordsConcurrently(app, records, expands, fetchFunc)` | `core` | Fetches independent top-level `expand` paths concurrently (up to 4) when `fetchFunc` is safe for concurrent use |
| `core.EvalStaticRule(collection, rule, requestInfo)` | `core` | Evaluates pure request-only API rules (e.g. `@request.auth.id != ""`) in Go without a database query |
| `security.DecodeJWT(token)` / `(*UnverifiedJWT).Verify(key)` | `tools/security` | Single-pass JWT parsing when the HMAC verification key depends on token claims |
| `(*Store).View(fn)` | `tools/store` | Reads multiple store entries under a single `RLock` |
| `(*Hook).HasHandlersFor(tags, ignoreIds...)` | `tools/hook` | Checks whether any non-ignored handler matches `tags` before constructing/triggering an event |

---

## PgBase-Specific `*core.BaseApp` APIs

Unwrap `core.App` to `*core.BaseApp` via `core.AsBaseApp(app)` (works on `*pocketbase.PocketBase`, `*core.BaseApp`, context clones, and transaction apps):

```go
ba := core.AsBaseApp(app)
if ba == nil {
	return nil
}
```

### Multi-instance & scope

Sources: [core/instance.go](core/instance.go), [core/settings_query.go](core/settings_query.go), [core/database_config.go](core/database_config.go)

| Method | Purpose |
| --- | --- |
| `InstanceID()` | Returns this instance's ID from `pb_data/db.json` (cached until file changes on disk) |
| `Instances()` | Lists all instances registered in `_instances` |
| `InstanceScope()` / `SetInstanceScope(scope)` | Gets or updates this instance's collection visibility (`all`, `allow`, or `deny`) |
| `CollectionVisible(c)` | Reports whether collection `c` is visible under this instance's scope snapshot |
| `ConfigureReplicaInstance(fromID, name, url)` | Configures this instance as a replica of `fromID` (shared scope & migration group, own settings copy) |
| `ConfigureCleanInstance(name, url)` | Configures this instance with an empty allow-scope and its own migration group |
| `EnableInstanceSettings(fromID)` / `DisableInstanceSettings()` | Switches between per-instance settings and the shared settings row (S3 and backup settings always stay shared) |

### File storage host & mode

Sources: [core/file_mode.go](core/file_mode.go), [core/file_host.go](core/file_host.go), [core/file_changes.go](core/file_changes.go)

| Method | Purpose |
| --- | --- |
| `FileMode()` / `SetFileMode(mode)` | Reads or initializes the immutable storage mode (`local`, `fileServer`, or `s3`) |
| `FileHost()` / `SetFileHost(host)` | Reads or replaces the single registered file host row in `_fileHosts` (`full`, `bucket`, or `s3`) |
| `RetryFileDeletes()` | Processes pending durable file deletions from `_fileDeleteQueue` (run periodically by cron) |

Note: `NewFilesystemForCollection` caches the resolved file mode/host for up to 1 second (cleared immediately on local writes), while `FileMode()` and `FileHost()` always read from PostgreSQL.

### Cache sync & realtime bus

Sources: [core/cache_sync.go](core/cache_sync.go), [core/cache_versions.go](core/cache_versions.go), [core/realtime_bus.go](core/realtime_bus.go)

| Symbol / Env | Purpose |
| --- | --- |
| `PB_REALTIME_BUS=1` / `BaseAppConfig.RealtimeBus` | Enables cross-instance realtime event delivery via `_realtimeEvents` / `_realtimeBoots` |
| `PB_REALTIME_AUTH_SWEEP` | Seconds between periodic realtime client auth re-validation sweeps (default `30`, min `5`) |
| `ba.HoldCollectionCachePublication()` | Defers publishing remote collection cache reloads until the returned release func is called |
| `ba.RebaselineCacheSync()` | Marks the current collections as in-sync after out-of-band fixture/table replacements |
| `ba.BumpCacheVersionsForQuery(sql)` | Bumps `_cacheVersions` after raw SQL that modifies `_collections` or `_params` |
| `apis.RealtimeRemoteDeletesIgnoreEnrichHooks` | Allows remote delete delivery even when `OnRecordEnrich` hooks are registered (set once at startup) |

### Migration review & portable backups

Sources: [core/migrations_review.go](core/migrations_review.go), [core/backup_portable.go](core/backup_portable.go), [core/backup_restore.go](core/backup_restore.go)

| Method | Purpose |
| --- | --- |
| `PendingAppMigrations()` / `PreviewPendingMigrations()` / `ApplyPendingMigrations(ignore)` | Review, preview, and apply pending app migrations on an already-initialized database |
| `MigrationGroup()` / `SetMigrationGroup(group)` / `UseOwnMigrationGroup()` | Control whether replica instances share migration history |
| `CreateBackup(name)` / `RestoreBackup(name)` / `RestoreBackupWithOptions(name, opts)` | Create portable PgBase backups or restore PocketBase v0.23.0–v0.41.x backups into PostgreSQL (use `WithContext(ctx)` to set a timeout) |

### Legacy sidecar compatibility stubs (disabled)

Older versions of this fork supported an optional PostgreSQL sidecar (`PB_POSTGRES_URL`) alongside SQLite. Because PostgreSQL is now the sole database, those helpers remain only as source-compatibility stubs:

- `HasPostgres()` and `IsPostgresBacked(c)` always return `false` (all records already live in the main PostgreSQL database).
- `RecordReadDB(c)` / `RecordWriteDB(c)` delegate to `ConcurrentDB()` / `NonconcurrentDB()`; `RunInPostgresTransaction` / `RunSatelliteCascade` delegate to `RunInTransaction`.
- Do **not** use `PB_POSTGRES_URL`, `PostgresRecords`, `ImportPostgresTable`, or `MigrateCollectionToPostgres` in new code.

---

## Constraints and Common Agent Mistakes

| DO | DON'T |
| --- | --- |
| Configure PostgreSQL via `PB_DB_DSN`, `--dbDSN`, or `pocketbase.Config{DBDSN}` | Set `PB_POSTGRES_URL` or assume a local SQLite database exists |
| Use `app.DB()`, `app.RecordQuery()`, `app.FindRecordById()`, etc. directly | Branch on `IsPostgresBacked(c)` or write SQLite-specific SQL (`sqlite_master`, `PRAGMA`, `COLLATE NOCASE`) |
| Pass `core.LockForUpdate` for read-modify-write inside `RunInTransaction` | Assume transactions execute one at a time per process |
| Call `db.Unwrap()` before type-asserting `*dbx.DB` or `*dbx.Tx` | Type-assert `app.DB().(*dbx.DB)` directly (breaks on `WithContext` and transactions) |
| Pass `string(...)` for text/JSON parameters in raw SQL | Pass `[]byte` into text/JSON columns under default `QueryExecModeExec` (`pgx` sends `[]byte` as `bytea`) |
| Call `e.Next()` in every hook handler | Return early without `e.Next()` unless intentionally aborting the chain |
| Call `ba.BumpCacheVersionsForQuery(sql)` after raw SQL on `_collections` / `_params` | Mutate `_collections` or `_params` with raw SQL without notifying other instances |
| Pass `t` (`testing.TB`) to `tests.NewTestApp(t)` and set `PB_TEST_DB_DSN` | Call `tests.NewTestApp()` with no arguments or expect DB tests to run without PostgreSQL |
| Note `/api/sql` executes against PostgreSQL and is disabled on scoped instances | Assume `/api/sql` is SQLite-only or available on scoped instances |

---

## Testing & Benchmarks

Source: [tests/app.go](tests/app.go), [docs/testing.md](docs/testing.md), [apis/perf_bench_test.go](apis/perf_bench_test.go)

```go
import (
	"testing"

	"github.com/compdani/pb-postgress/tests"
)

func TestExample(t *testing.T) {
	app, err := tests.NewTestApp(t)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()

	// app embeds *core.BaseApp; EventCalls tracks which hooks fired
}
```

- `tests.NewTestApp(tb testing.TB, optTestDataDir ...string)` — allocates a fresh disposable `UTF8` PostgreSQL database on `PB_TEST_DB_DSN`, clones test data into a temp dir, and skips the test if `PB_TEST_DB_DSN` is unset.
- `tests.NewTestAppWithConfig(tb testing.TB, config core.BaseAppConfig)` — same with custom config.
- `app.Cleanup()` — shuts down the app, drops the temporary PostgreSQL database, and removes the temp dir.

Run tests and benchmarks against a disposable PostgreSQL server (whose user has `CREATE DATABASE` permission):

```sh
PB_TEST_DB_DSN="postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable" \
  go test -p 3 -parallel 4 ./...

PB_TEST_DB_DSN="postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable" \
  go test ./apis -run='^$' -bench='^Benchmark(Record|Auth|File|Picker|Inflector)' -benchmem
```

---

## Plugins (optional)

[examples/base/main.go](examples/base/main.go) registers optional plugins:

| Plugin | Package | Purpose |
| --- | --- | --- |
| `jsvm` | [plugins/jsvm/](plugins/jsvm/) | JavaScript hooks & migrations (`pb_hooks`, `pb_migrations`) |
| `migratecmd` | [plugins/migratecmd/](plugins/migratecmd/) | CLI migration scaffolding |
| `ghupdate` | [plugins/ghupdate/](plugins/ghupdate/) | GitHub self-update |

JavaScript hook API is documented upstream at [Extend with JavaScript](https://pocketbase.io/docs/js-overview/).

---

## Further References

- [README.md](README.md) — quick start and project overview
- [docs/database.md](docs/database.md) — PostgreSQL connection pools, transactions, and query execution modes
- [DATABASE_MIGRATION.md](DATABASE_MIGRATION.md) — installer, instance scopes, cache sync, realtime bus, and multi-instance details
- [docs/backups.md](docs/backups.md), [docs/file-storage.md](docs/file-storage.md), [docs/oauth2-server.md](docs/oauth2-server.md), [docs/passkeys.md](docs/passkeys.md), [docs/testing.md](docs/testing.md)
- Upstream PocketBase docs (for unchanged concepts): [Go overview](https://pocketbase.io/docs/go-overview/), [Collection fields](https://pocketbase.io/docs/collections/), [API rules and filters](https://pocketbase.io/docs/api-rules-and-filters/)
