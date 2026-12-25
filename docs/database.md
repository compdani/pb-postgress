# Database

PgBase **v0.42.0** replaces the embedded SQLite database with a shared **PostgreSQL** server, so several PgBase instances can run against one database. It also adds an OAuth2 server for auth collections and usernameless passkeys. It needs **Go 1.27.3 or later**. SQLite is used only to read `data.db` from imported PocketBase backups.

Upstream sync: includes the fixes from PocketBase up to **v0.43.1** that fit this fork (app-wide `WithContext`, hidden relation expand protection, strict unknown-token rejection, S3 multipart error checks, log/mailer/cron fixes, `Event.Extra`), and restores backups made by PocketBase v0.23.0 to v0.41.x. See [docs/api-changelog-v0.42.0.md](api-changelog-v0.42.0.md) for breaking changes from `v0.41.8` to `v0.42.0`.

## Connect a database

```sh
./pgbase serve --dbDSN "postgres://user:pass@localhost:5432/mydb?sslmode=disable"
# or: PB_DB_DSN=... ./pgbase serve
```

PostgreSQL is the only supported database (MySQL support was removed). The database should use the `UTF8` encoding. `--dbDriver` / `PB_DB_DRIVER` are optional and only accept `postgres`. In Go use `pocketbase.Config{DBDSN}`.

Without a database, `serve` starts only the installer and prints a setup URL (`/_/#/pbinstall/<token>`) where you test the connection, create the first superuser and choose file storage (local, file server or S3). The installer details, instance scopes (`/api/instance/scope`) and remaining work are in [DATABASE_MIGRATION.md](../DATABASE_MIGRATION.md).

## Connections, transactions & query execution

- **Connection pools & runtime settings:** `ConcurrentDB()` uses up to `database.maxReadConns` connections (default `120`, min `1`, max `500`; idle default `15`, min `1`, max `100`) and is shared with `AuxConcurrentDB()` / `AuxNonconcurrentDB()` (e.g. batched activity log writes). `NonconcurrentDB()` uses a separate write pool of up to `database.maxWriteConns` connections (default `20`, min `1`, max `50`), so write transactions run in parallel rather than one at a time. All pool limits, the optional query timeout override (`database.queryTimeout`, `0–300s`), and the prepared statement cache toggle (`database.statementCache`) can be adjusted live without restarting under **Settings → Application → Database** (or via `PATCH /api/settings`). When running multiple PgBase instances against one PostgreSQL server, keep total connections across all instances within PostgreSQL's `max_connections`.
- **Transaction isolation & row locking:** `RunInTransaction` executes transactions concurrently under PostgreSQL's default `READ COMMITTED` isolation level. Code that reads a record, modifies it based on its current state (e.g. incrementing a counter), and saves it back must lock the row with `core.LockForUpdate`:
  ```go
  record, err := txApp.FindRecordById("example", id, core.LockForUpdate)
  ```
  Transactions that lock the same rows in conflicting orders can be aborted by PostgreSQL with deadlock error `SQLSTATE 40P01`.
- **Query execution mode & statement caching:** PgBase defaults to `pgx.QueryExecModeExec` (single round trip, uncached) and selectively enables prepared statement caching for frequently repeated read-only record queries (by-ID lookups and parameterless selects outside of transactions, views, and external collections). Stale plans after schema changes are retried uncached, and statement caching disables itself automatically behind poolers that do not support prepared statements (such as PgBouncer in transaction mode).
  - Set `default_query_exec_mode=exec` in the DSN to disable selective statement caching explicitly, or `default_query_exec_mode=describe_exec` to restore the legacy two-round-trip mode.
  - Under `exec` mode, custom Go raw SQL queries passing `[]byte` into text or JSON columns should pass `string(...)` instead (so `pgx` does not send the parameter as `bytea`).

