package core

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"ganigeorgiev.com/pocketbase/dbx"
)

// RunInTransaction wraps fn into a transaction for the regular app database.
//
// It is safe to nest RunInTransaction calls as long as you use the callback's txApp.
//
// The transactions run in parallel with the default PostgreSQL READ COMMITTED isolation level.
// If fn changes a record based on its current state (e.g. increments a counter), then lock
// the record when fetching it in order to not overwrite the changes of other transactions:
//
//	record, err := txApp.FindRecordById("example", "RECORD_ID", core.LockForUpdate)
func (app *BaseApp) RunInTransaction(fn func(txApp App) error) error {
	return app.runInTransaction(app.NonconcurrentDB(), fn, false)
}

// AuxRunInTransaction wraps fn into a transaction for the auxiliary app database.
//
// It is safe to nest RunInTransaction calls as long as you use the callback's txApp.
func (app *BaseApp) AuxRunInTransaction(fn func(txApp App) error) error {
	return app.runInTransaction(app.AuxNonconcurrentDB(), fn, true)
}

func (app *BaseApp) runInTransaction(db dbx.Builder, fn func(txApp App) error, isForAuxDB bool) error {
	switch txOrDB := unwrapBuilder(db).(type) {
	case *dbx.Tx:
		// run as part of the already existing transaction
		return fn(app)
	case *dbx.DB:
		var txApp *BaseApp
		var dirtyCaches []string
		var realtimeGap bool

		// held from the numbering of the realtime events until the transaction
		// ends, so that they are always committed in order (see realtime_bus.go)
		unlockRealtimeCommit := func() {}
		defer func() { unlockRealtimeCommit() }()

		// the transaction can touch collections in many places (imports,
		// cascades), so the cache sync must not publish a reload while it runs
		defer func() {
			if txApp != nil && txApp.txInfo != nil {
				txApp.txInfo.releaseCollectionWrite(app)
			}
		}()

		txErr := txOrDB.TransactionalContext(app.Context(), nil, func(tx *dbx.Tx) error {
			txApp = app.createTxApp(tx, isForAuxDB)
			if err := fn(txApp); err != nil {
				dirtyCaches = txApp.txInfo.takeDirtyCaches()
				return err
			}

			// the shared cache versions are written last, as the final statements
			// of the outermost transaction (see cache_versions.go)
			dirtyCaches = txApp.txInfo.takeDirtyCaches()
			if err := txApp.flushCacheVersions(tx, dirtyCaches); err != nil {
				return err
			}

			// the realtime events go last (see realtime_bus.go)
			if !isForAuxDB {
				events, overflow := txApp.txInfo.takeRealtimeEvents()
				if len(events) > 0 {
					app.cacheSync.realtimeCommit.Lock()
					unlockRealtimeCommit = sync.OnceFunc(app.cacheSync.realtimeCommit.Unlock)
				}
				gap, err := txApp.flushRealtimeEvents(tx, events, overflow)
				realtimeGap = gap
				return err
			}

			return nil
		})
		unlockRealtimeCommit()

		// events that could not be published (or were dropped): the other
		// instances must re-validate their clients
		if txErr == nil && realtimeGap {
			app.signalRealtimeGap()
		}

		// only a committed transaction changes what the others will see
		if txErr == nil && app.cacheSync != nil {
			app.cacheSync.applyBaselineChanges(txApp.txInfo.takeBaselineChanges())
		}

		// execute all after event calls on transaction complete
		if txApp != nil && txApp.txInfo != nil {
			afterFuncErr := txApp.txInfo.runAfterFuncs(txErr)
			if afterFuncErr != nil {
				return errors.Join(txErr, afterFuncErr)
			}
		}

		return txErr
	default:
		return errors.New("failed to start transaction (unknown db type)")
	}
}

// LockForUpdate is a query filter that locks the selected rows until the end of
// the transaction, waiting for the other transactions that already changed them.
//
// It must be used only inside a transaction and it is not supported for view collections.
func LockForUpdate(q *dbx.SelectQuery) error {
	q.PostFragment("FOR UPDATE")
	return nil
}

// collectionsWriteLockClass is the first key of the PostgreSQL advisory locks that
// serialize the transactions that change collections (the second one is the app).
const collectionsWriteLockClass int32 = 0x70626363 // "pbcc"

// lockCollectionsWrite waits for the other transactions of the app that change
// collections and blocks the new ones until the current transaction ends.
//
// The schema changes touch many tables (views, scopes, etc.) and reload the shared
// collections cache from inside of the transaction, so without the lock 2 parallel
// ones could deadlock or replace the cache with a list that misses the other's change.
//
// The other instances of the database are not blocked, because they have their
// own cache that follows the committed changes (see cache_sync.go).
//
// It is a database lock and not a mutex so that PostgreSQL can detect
// a deadlock with the other locks that the transactions may already hold.
func lockCollectionsWrite(txApp App) error {
	ba := asBaseApp(txApp)
	if ba == nil {
		return nil
	}

	_, err := txApp.DB().NewQuery("SELECT pg_advisory_xact_lock(CAST({:class} AS INTEGER), CAST({:app} AS INTEGER))").
		Bind(dbx.Params{"class": collectionsWriteLockClass, "app": ba.cacheSync.collectionsLockKey}).
		Execute()

	return err
}

// createTxApp shallow clones the current app and assigns a new tx state.
func (app *BaseApp) createTxApp(tx *dbx.Tx, isForAuxDB bool) *BaseApp {
	clone := *app

	// note: PostgreSQL keeps the main and auxiliary data in the same database,
	// so both pairs share the transaction
	txDB := &contextDBBuilder{tx, app.Context()}
	clone.concurrentDB = txDB
	clone.nonconcurrentDB = txDB
	clone.auxConcurrentDB = txDB
	clone.auxNonconcurrentDB = txDB

	clone.txInfo = &TxAppInfo{
		parent:     app,
		isForAuxDB: isForAuxDB,
	}

	// the transaction reads the scope itself and never shares its cache with
	// the parent; the parent's cache is dropped once the transaction ends
	txCache := &scopeCache{}
	clone.scopeCache = txCache
	clone.txInfo.OnComplete(func(error) error {
		// only when the transaction wrote the scope (its generation moved)
		if txCache.generation() > 0 {
			app.resetScopeCache()
		}
		return nil
	})

	return &clone
}

// TxAppInfo represents an active transaction context associated to an existing app instance.
type TxAppInfo struct {
	parent     *BaseApp
	afterFuncs []func(txErr error) error
	mu         sync.Mutex
	isForAuxDB bool

	// whether the transaction changed the file mode or host (see file_host.go)
	fileStorageChanged atomic.Bool

	// shared cache versions to bump when the transaction ends (see cache_versions.go)
	dirtyCaches map[string]struct{}

	// whether this transaction holds the cache sync's collection write lock
	collectionWriteHeld bool

	// local auth collection secret changes, applied to the cache sync's
	// baseline once the transaction commits
	baselineChanges []baselineChange

	// record events buffered for the realtime bus (see realtime_bus.go)
	realtimeEvents   []realtimeBusEvent
	realtimeIndex    map[string]struct{}
	realtimeNonAuth  int
	realtimeOverflow bool
}

// OnComplete registers the provided callback that will be invoked
// once the related transaction ends (either completes successfully or rollbacked with an error).
//
// The callback receives the transaction error (if any) as its argument.
// Any additional errors returned by the OnComplete callbacks will be
// joined together with txErr when returning the final transaction result.
func (a *TxAppInfo) OnComplete(fn func(txErr error) error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.afterFuncs = append(a.afterFuncs, fn)
}

// hasCollectionWrite reports whether a collection was changed as part of the
// transaction, aka. whether the cached collections may not match its state.
func (a *TxAppInfo) hasCollectionWrite() bool {
	if a == nil {
		return false
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	return a.collectionWriteHeld
}

// note: can be called only once because TxAppInfo is cleared
func (a *TxAppInfo) runAfterFuncs(txErr error) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	var errs []error

	for _, call := range a.afterFuncs {
		if err := call(txErr); err != nil {
			errs = append(errs, err)
		}
	}

	a.afterFuncs = nil

	if len(errs) > 0 {
		return fmt.Errorf("transaction afterFunc errors: %w", errors.Join(errs...))
	}

	return nil
}
