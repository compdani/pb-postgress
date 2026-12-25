package core

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"hash/maphash"
	"strings"
	"sync/atomic"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func init() {
	// used for all pgx pools (incl. their clones) and transactions
	dbx.BuilderFuncMap["pgx"] = func(db *dbx.DB, executor dbx.Executor) dbx.Builder {
		e := &queryExecutor{Executor: executor}

		// note: must be always nil for the transactions
		if sqlDB, ok := executor.(*sql.DB); ok {
			if d, ok := sqlDB.Driver().(*statementCacheDriver); ok {
				e.cache = d.cache
			}
		}

		return dbx.NewPgsqlBuilder(db, e)
	}
}

// statementCacheConnector is a regular pgx connector whose pool
// allows caching some of the statements (see [statementCachePolicy]).
type statementCacheConnector struct {
	driver.Connector
	cache *statementCachePolicy
}

// Driver implements the [driver.Connector] interface.
func (c *statementCacheConnector) Driver() driver.Driver {
	return &statementCacheDriver{c.Connector.Driver(), c.cache}
}

// statementCacheDriver is used only to associate a policy with its [sql.DB] pool.
type statementCacheDriver struct {
	driver.Driver
	cache *statementCachePolicy
}

// recordRowsKey is the context key of the [recordRows] of a record query.
type recordRowsKey struct{}

// recordRows connects a [RecordQuery] with the executor that runs it.
//
// The dbx One and All hooks have no access to the rows of the query, but only
// to a function that scans them into a struct or a map, so the executor stores
// them here in order to be scanned directly into Record models.
type recordRows struct {
	rows *sql.Rows

	// fixedPlan reports that the best plan of the query is known not to
	// depend on the parameter values, aka. the statement can be cached.
	fixedPlan bool

	// trusted reports that a fixedPlan query cannot contain any custom
	// conditions, aka. that there is no need to check its SQL.
	trusted bool

	// noCache reports that the query must never be cached.
	noCache bool
}

// attachTo executes op with the rows of q available in rr.
func (rr *recordRows) attachTo(q *dbx.Query, op func() error) error {
	ctx := q.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	q.WithContext(context.WithValue(ctx, recordRowsKey{}, rr))
	defer func() {
		rr.rows = nil
		q.WithContext(ctx) // restore
	}()

	return op()
}

// withFixedPlan marks a query that searches records by their id as suitable
// for statement caching (see [statementCachePolicy]).
func withFixedPlan(query *dbx.SelectQuery) *dbx.SelectQuery {
	return query.WithBuildHook(func(q *dbx.Query) {
		q.WithExecHook(func(q *dbx.Query, op func() error) error {
			return (&recordRows{fixedPlan: true}).attachTo(q, op)
		})
	})
}

// queryExecutor wraps the regular dbx executor of a PostgreSQL pool or transaction.
type queryExecutor struct {
	dbx.Executor

	// nil if the statements must not be cached
	cache *statementCachePolicy
}

// QueryContext implements the [dbx.Executor] interface.
func (e *queryExecutor) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	rr, _ := ctx.Value(recordRowsKey{}).(*recordRows)
	if rr == nil {
		return e.Executor.QueryContext(ctx, query, args...)
	}

	rows, err := e.queryRecords(ctx, rr, query, args)
	rr.rows = rows

	return rows, err
}

func (e *queryExecutor) queryRecords(ctx context.Context, rr *recordRows, query string, args []any) (*sql.Rows, error) {
	if e.cache == nil || !e.cache.allow(rr, query, args) {
		return e.Executor.QueryContext(ctx, query, args...)
	}

	cachedArgs := make([]any, 0, len(args)+1)
	cachedArgs = append(cachedArgs, pgx.QueryExecModeCacheStatement)
	cachedArgs = append(cachedArgs, args...)

	rows, err := e.Executor.QueryContext(ctx, query, cachedArgs...)
	if err == nil || ctx.Err() != nil {
		return rows, err
	}

	// A prepared statement can fail only because it was prepared, for example
	// with "cached plan must not change result type" after a column change.
	// The failed statement is always a SELECT outside of a transaction
	// (and it is dropped from the cache by pgx) so it is safe to run it again.
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return rows, err
	}
	switch pgErr.Code {
	case "26000", "42P05", "08P01": // invalid/duplicate statement name, protocol violation
		// the connections are most likely shared by a pooler like PgBouncer
		// that doesn't support prepared statements
		e.cache.disabled.Store(true)
	}

	return e.Executor.QueryContext(ctx, query, args...)
}

const (
	// statementCacheCapacity is the max number of cached statements per connection.
	statementCacheCapacity = 128

	// statementCacheMinUses is how many times a query has to be executed before
	// being cached because the first use on each connection costs an extra
	// round trip (e.g. it is not worth it when crawling the pages of a list).
	statementCacheMinUses = 8
)

// statementCachePolicy decides which queries to execute as a cached prepared statement.
//
// Everything else is executed as usual, without being prepared, because:
//   - for the prepared statements PostgreSQL could switch to a generic plan that
//     ignores the parameter values, which could be a lot slower
//     (e.g. an array parameter is always estimated to have 10 elements)
//   - an outdated prepared statement will abort the transaction it is used in
type statementCachePolicy struct {
	disabled     atomic.Bool
	userDisabled atomic.Bool

	// approximate number of uses per query, indexed by the query hash
	// (a collision only results in caching a query a little bit earlier)
	seed maphash.Seed
	uses [4096]atomic.Uint32
}

func newStatementCachePolicy() *statementCachePolicy {
	return &statementCachePolicy{seed: maphash.MakeSeed()}
}

func (p *statementCachePolicy) allow(rr *recordRows, query string, args []any) bool {
	if rr.noCache || p.disabled.Load() || p.userDisabled.Load() {
		return false
	}

	if len(args) > 0 {
		if !rr.fixedPlan || (!rr.trusted && !isPlainSelect(query)) {
			return false
		}

		// text parameters are sent in the same way no matter if the
		// statement is prepared, while the encoding of the other ones
		// depends on the parameter type resolved by the server
		for _, arg := range args {
			if _, ok := arg.(string); !ok {
				return false
			}
		}
	}

	uses := &p.uses[maphash.String(p.seed, query)%uint64(len(p.uses))]
	if uses.Load() >= statementCacheMinUses {
		return true
	}
	uses.Add(1)

	return false
}

// isPlainSelect loosely checks that the query reads from a single table.
func isPlainSelect(query string) bool {
	query = strings.ToUpper(query)

	return strings.HasPrefix(query, "SELECT ") &&
		strings.Count(query, "SELECT") == 1 &&
		!strings.Contains(query, "JOIN")
}

// setDBStatementCacheEnabled toggles the user-controlled statement cache flag
// on the underlying PostgreSQL pool driver, if present.
//
// It does not clear a pooler-triggered auto-disable so PgBouncer compatibility
// is preserved across settings reloads.
func setDBStatementCacheEnabled(builder dbx.Builder, enabled bool) {
	if builder == nil {
		return
	}

	db, ok := unwrapBuilder(builder).(*dbx.DB)
	if !ok || db == nil || db.DB() == nil {
		return
	}

	if d, ok := db.DB().Driver().(*statementCacheDriver); ok && d.cache != nil {
		d.cache.userDisabled.Store(!enabled)
	}
}
