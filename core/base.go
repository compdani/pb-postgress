package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/compdani/pb-postgress/tools/cron"
	"github.com/compdani/pb-postgress/tools/filesystem"
	"github.com/compdani/pb-postgress/tools/hook"
	"github.com/compdani/pb-postgress/tools/logger"
	"github.com/compdani/pb-postgress/tools/mailer"
	"github.com/compdani/pb-postgress/tools/routine"
	"github.com/compdani/pb-postgress/tools/store"
	"github.com/compdani/pb-postgress/tools/subscriptions"
	"github.com/compdani/pb-postgress/tools/types"
	"github.com/fatih/color"
	"github.com/spf13/cast"
	"golang.org/x/sync/semaphore"
)

const (
	DefaultDataMaxOpenConns  int           = 120
	DefaultDataMaxIdleConns  int           = 15
	DefaultDataMaxWriteConns int           = 20
	DefaultAuxMaxOpenConns   int           = 20
	DefaultAuxMaxIdleConns   int           = 3
	DefaultQueryTimeout      time.Duration = 30 * time.Second

	LocalStorageDirName       string = "storage"
	LocalBackupsDirName       string = "backups"
	LocalAutocertCacheDirName string = ".autocert_cache"
	LocalNotifyDirName        string = ".notify"            // optional watched directory that is used as a cross-platform workaround for synchronizing various runtime states between multiple PgBase instances pointing to the same pb_data
	LocalTempDirName          string = ".pb_temp_to_delete" // temp pb_data sub directory that will be deleted on each app.Bootstrap()

	// @todo consider removing after backups refactoring
	lostFoundDirName string = "lost+found"
)

// base dummy context to ensure that it will be different from the other non-app contexts.
//
//nolint:staticcheck
var baseAppCtx = context.WithValue(context.Background(), "pbBaseApp", true)

// FilesManager defines an interface with common methods that files manager models should implement.
type FilesManager interface {
	// BaseFilesPath returns the storage dir path used by the interface instance.
	BaseFilesPath() string
}

// DBConnectFunc defines a database connection initialization function.
type DBConnectFunc func(dbPath string) (*dbx.DB, error)

// BaseAppConfig defines a BaseApp configuration option
type BaseAppConfig struct {
	DBDriver         string
	DBDSN            string
	DBConnect        DBConnectFunc
	DataDir          string
	EncryptionEnv    string
	QueryTimeout     time.Duration
	DataMaxOpenConns int
	DataMaxIdleConns int
	AuxMaxOpenConns  int
	AuxMaxIdleConns  int
	IsDev            bool

	// RealtimeBus makes the instances that share the database publish the record
	// events of their writes to each other's realtime clients (see realtime_bus.go).
	// The PB_REALTIME_BUS=1 environment variable enables it too.
	RealtimeBus bool
}

// ensures that the BaseApp implements the App interface.
var _ App = (*BaseApp)(nil)

// note: keep the hooks in a separate struct to make app shallow copying lighter
type appHooks struct {
	// app event hooks
	onBootstrap      *hook.Hook[*BootstrapEvent]
	onBootstrapClear *hook.Hook[*BootstrapEvent]
	onServe          *hook.Hook[*ServeEvent]
	onTerminate      *hook.Hook[*TerminateEvent]
	onBackupCreate   *hook.Hook[*BackupEvent]
	onBackupRestore  *hook.Hook[*BackupEvent]

	// db model hooks
	onModelValidate           *hook.Hook[*ModelEvent]
	onModelCreate             *hook.Hook[*ModelEvent]
	onModelCreateExecute      *hook.Hook[*ModelEvent]
	onModelAfterCreateSuccess *hook.Hook[*ModelEvent]
	onModelAfterCreateError   *hook.Hook[*ModelErrorEvent]
	onModelUpdate             *hook.Hook[*ModelEvent]
	onModelUpdateWrite        *hook.Hook[*ModelEvent]
	onModelAfterUpdateSuccess *hook.Hook[*ModelEvent]
	onModelAfterUpdateError   *hook.Hook[*ModelErrorEvent]
	onModelDelete             *hook.Hook[*ModelEvent]
	onModelDeleteExecute      *hook.Hook[*ModelEvent]
	onModelAfterDeleteSuccess *hook.Hook[*ModelEvent]
	onModelAfterDeleteError   *hook.Hook[*ModelErrorEvent]

	// db record hooks
	onRecordEnrich             *hook.Hook[*RecordEnrichEvent]
	onRecordValidate           *hook.Hook[*RecordEvent]
	onRecordCreate             *hook.Hook[*RecordEvent]
	onRecordCreateExecute      *hook.Hook[*RecordEvent]
	onRecordAfterCreateSuccess *hook.Hook[*RecordEvent]
	onRecordAfterCreateError   *hook.Hook[*RecordErrorEvent]
	onRecordUpdate             *hook.Hook[*RecordEvent]
	onRecordUpdateExecute      *hook.Hook[*RecordEvent]
	onRecordAfterUpdateSuccess *hook.Hook[*RecordEvent]
	onRecordAfterUpdateError   *hook.Hook[*RecordErrorEvent]
	onRecordDelete             *hook.Hook[*RecordEvent]
	onRecordDeleteExecute      *hook.Hook[*RecordEvent]
	onRecordAfterDeleteSuccess *hook.Hook[*RecordEvent]
	onRecordAfterDeleteError   *hook.Hook[*RecordErrorEvent]

	// db collection hooks
	onCollectionValidate           *hook.Hook[*CollectionEvent]
	onCollectionCreate             *hook.Hook[*CollectionEvent]
	onCollectionCreateExecute      *hook.Hook[*CollectionEvent]
	onCollectionAfterCreateSuccess *hook.Hook[*CollectionEvent]
	onCollectionAfterCreateError   *hook.Hook[*CollectionErrorEvent]
	onCollectionUpdate             *hook.Hook[*CollectionEvent]
	onCollectionUpdateExecute      *hook.Hook[*CollectionEvent]
	onCollectionAfterUpdateSuccess *hook.Hook[*CollectionEvent]
	onCollectionAfterUpdateError   *hook.Hook[*CollectionErrorEvent]
	onCollectionDelete             *hook.Hook[*CollectionEvent]
	onCollectionDeleteExecute      *hook.Hook[*CollectionEvent]
	onCollectionAfterDeleteSuccess *hook.Hook[*CollectionEvent]
	onCollectionAfterDeleteError   *hook.Hook[*CollectionErrorEvent]

	// mailer event hooks
	onMailerSend                    *hook.Hook[*MailerEvent]
	onMailerRecordPasswordResetSend *hook.Hook[*MailerRecordEvent]
	onMailerRecordVerificationSend  *hook.Hook[*MailerRecordEvent]
	onMailerRecordEmailChangeSend   *hook.Hook[*MailerRecordEvent]
	onMailerRecordOTPSend           *hook.Hook[*MailerRecordEvent]
	onMailerRecordAuthAlertSend     *hook.Hook[*MailerRecordEvent]

	// realtime api event hooks
	onRealtimeConnectRequest   *hook.Hook[*RealtimeConnectRequestEvent]
	onRealtimeMessageSend      *hook.Hook[*RealtimeMessageEvent]
	onRealtimeSubscribeRequest *hook.Hook[*RealtimeSubscribeRequestEvent]

	// settings event hooks
	onSettingsListRequest   *hook.Hook[*SettingsListRequestEvent]
	onSettingsUpdateRequest *hook.Hook[*SettingsUpdateRequestEvent]
	onSettingsReload        *hook.Hook[*SettingsReloadEvent]

	// file api event hooks
	onFileDownloadRequest *hook.Hook[*FileDownloadRequestEvent]
	onFileTokenRequest    *hook.Hook[*FileTokenRequestEvent]

	// record auth API event hooks
	onRecordAuthRequest                 *hook.Hook[*RecordAuthRequestEvent]
	onRecordAuthWithPasswordRequest     *hook.Hook[*RecordAuthWithPasswordRequestEvent]
	onRecordAuthWithOAuth2Request       *hook.Hook[*RecordAuthWithOAuth2RequestEvent]
	onRecordAuthRefreshRequest          *hook.Hook[*RecordAuthRefreshRequestEvent]
	onRecordRequestPasswordResetRequest *hook.Hook[*RecordRequestPasswordResetRequestEvent]
	onRecordConfirmPasswordResetRequest *hook.Hook[*RecordConfirmPasswordResetRequestEvent]
	onRecordRequestVerificationRequest  *hook.Hook[*RecordRequestVerificationRequestEvent]
	onRecordConfirmVerificationRequest  *hook.Hook[*RecordConfirmVerificationRequestEvent]
	onRecordRequestEmailChangeRequest   *hook.Hook[*RecordRequestEmailChangeRequestEvent]
	onRecordConfirmEmailChangeRequest   *hook.Hook[*RecordConfirmEmailChangeRequestEvent]
	onRecordRequestOTPRequest           *hook.Hook[*RecordCreateOTPRequestEvent]
	onRecordAuthWithOTPRequest          *hook.Hook[*RecordAuthWithOTPRequestEvent]

	// record crud API event hooks
	onRecordsListRequest  *hook.Hook[*RecordsListRequestEvent]
	onRecordViewRequest   *hook.Hook[*RecordRequestEvent]
	onRecordCreateRequest *hook.Hook[*RecordRequestEvent]
	onRecordUpdateRequest *hook.Hook[*RecordRequestEvent]
	onRecordDeleteRequest *hook.Hook[*RecordRequestEvent]

	// collection API event hooks
	onCollectionsListRequest   *hook.Hook[*CollectionsListRequestEvent]
	onCollectionViewRequest    *hook.Hook[*CollectionRequestEvent]
	onCollectionCreateRequest  *hook.Hook[*CollectionRequestEvent]
	onCollectionUpdateRequest  *hook.Hook[*CollectionRequestEvent]
	onCollectionDeleteRequest  *hook.Hook[*CollectionRequestEvent]
	onCollectionsImportRequest *hook.Hook[*CollectionsImportRequestEvent]

	onBatchRequest *hook.Hook[*BatchRequestEvent]
}

// BaseApp implements core.App and defines the base PgBase app structure.
type BaseApp struct {
	// cached scope of this instance (see instance.go)
	scopeCache *scopeCache

	// cached db.json instance id and shared file mode/host (see file_host.go)
	instanceIDCache  *instanceIDCache
	fileStorageCache *fileStorageCache

	// runtime query timeout override in nanoseconds from application settings (0 = use config.QueryTimeout)
	queryTimeoutOverride *atomic.Int64

	// keeps the cached collections and settings in line with the changes
	// made by the other instances of the shared database (see cache_sync.go)
	cacheSync *cacheSync

	// collections (id or name) whose writes are skipped; set only on the
	// app clone a reviewed migration runs with (see migrations_review.go)
	ignoredCollections map[string]bool

	ctx                     context.Context
	config                  *BaseAppConfig
	txInfo                  *TxAppInfo
	collectionsIndex        *cachedCollectionsIndex
	store                   *store.Store[string, any]
	cron                    *cron.Cron
	settings                *Settings
	subscriptionsBroker     *subscriptions.Broker
	hooks                   *appHooks
	logger                  *slog.Logger
	concurrentDB            dbx.Builder
	nonconcurrentDB         dbx.Builder
	auxConcurrentDB         dbx.Builder
	auxNonconcurrentDB      dbx.Builder
	postgresConcurrentDB    dbx.Builder
	postgresNonconcurrentDB dbx.Builder
	postgresConfig          PostgresConfig
}

// NewBaseApp creates and returns a new BaseApp instance
// configured with the provided arguments.
//
// To initialize the app, you need to call `app.Bootstrap()`.
func NewBaseApp(config BaseAppConfig) *BaseApp {
	app := &BaseApp{
		ctx:                 baseAppCtx,
		hooks:               &appHooks{},
		settings:            newDefaultSettings(),
		scopeCache:           &scopeCache{},
		instanceIDCache:      &instanceIDCache{},
		fileStorageCache:     &fileStorageCache{},
		queryTimeoutOverride: &atomic.Int64{},
		store:                store.New[string, any](nil),
		collectionsIndex:    &cachedCollectionsIndex{},
		cron:                cron.New(),
		subscriptionsBroker: subscriptions.NewBroker(),
		config:              &config,
	}
	app.cacheSync = newCacheSync(app)
	if os.Getenv("PB_REALTIME_BUS") == "1" {
		app.config.RealtimeBus = true
	}

	if config.DataMaxOpenConns > 0 {
		app.settings.Database.MaxReadConns = min(max(config.DataMaxOpenConns, MinDatabaseMaxReadConns), MaxDatabaseMaxReadConns)
	}
	if config.DataMaxIdleConns > 0 {
		app.settings.Database.MaxIdleConns = min(max(config.DataMaxIdleConns, MinDatabaseMaxIdleConns), MaxDatabaseMaxIdleConns)
	}

	// apply config defaults

	if app.config.DataMaxOpenConns <= 0 {
		app.config.DataMaxOpenConns = DefaultDataMaxOpenConns
	}
	if app.config.DataMaxIdleConns <= 0 {
		app.config.DataMaxIdleConns = DefaultDataMaxIdleConns
	}
	if app.config.AuxMaxOpenConns <= 0 {
		app.config.AuxMaxOpenConns = DefaultAuxMaxOpenConns
	}
	if app.config.AuxMaxIdleConns <= 0 {
		app.config.AuxMaxIdleConns = DefaultAuxMaxIdleConns
	}
	if app.config.QueryTimeout <= 0 {
		app.config.QueryTimeout = DefaultQueryTimeout
	}

	app.initHooks()
	app.registerBaseHooks()

	return app
}

// initHooks initializes all app hook handlers.
func (app *BaseApp) initHooks() {
	app.hooks = &appHooks{}

	// app event hooks
	app.hooks.onBootstrap = &hook.Hook[*BootstrapEvent]{}
	app.hooks.onBootstrapClear = &hook.Hook[*BootstrapEvent]{}
	app.hooks.onServe = &hook.Hook[*ServeEvent]{}
	app.hooks.onTerminate = &hook.Hook[*TerminateEvent]{}
	app.hooks.onBackupCreate = &hook.Hook[*BackupEvent]{}
	app.hooks.onBackupRestore = &hook.Hook[*BackupEvent]{}

	// db model hooks
	app.hooks.onModelValidate = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelCreate = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelCreateExecute = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelAfterCreateSuccess = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelAfterCreateError = &hook.Hook[*ModelErrorEvent]{}
	app.hooks.onModelUpdate = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelUpdateWrite = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelAfterUpdateSuccess = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelAfterUpdateError = &hook.Hook[*ModelErrorEvent]{}
	app.hooks.onModelDelete = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelDeleteExecute = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelAfterDeleteSuccess = &hook.Hook[*ModelEvent]{}
	app.hooks.onModelAfterDeleteError = &hook.Hook[*ModelErrorEvent]{}

	// db record hooks
	app.hooks.onRecordEnrich = &hook.Hook[*RecordEnrichEvent]{}
	app.hooks.onRecordValidate = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordCreate = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordCreateExecute = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordAfterCreateSuccess = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordAfterCreateError = &hook.Hook[*RecordErrorEvent]{}
	app.hooks.onRecordUpdate = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordUpdateExecute = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordAfterUpdateSuccess = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordAfterUpdateError = &hook.Hook[*RecordErrorEvent]{}
	app.hooks.onRecordDelete = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordDeleteExecute = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordAfterDeleteSuccess = &hook.Hook[*RecordEvent]{}
	app.hooks.onRecordAfterDeleteError = &hook.Hook[*RecordErrorEvent]{}

	// db collection hooks
	app.hooks.onCollectionValidate = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionCreate = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionCreateExecute = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionAfterCreateSuccess = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionAfterCreateError = &hook.Hook[*CollectionErrorEvent]{}
	app.hooks.onCollectionUpdate = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionUpdateExecute = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionAfterUpdateSuccess = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionAfterUpdateError = &hook.Hook[*CollectionErrorEvent]{}
	app.hooks.onCollectionDelete = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionAfterDeleteSuccess = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionDeleteExecute = &hook.Hook[*CollectionEvent]{}
	app.hooks.onCollectionAfterDeleteError = &hook.Hook[*CollectionErrorEvent]{}

	// mailer event hooks
	app.hooks.onMailerSend = &hook.Hook[*MailerEvent]{}
	app.hooks.onMailerRecordPasswordResetSend = &hook.Hook[*MailerRecordEvent]{}
	app.hooks.onMailerRecordVerificationSend = &hook.Hook[*MailerRecordEvent]{}
	app.hooks.onMailerRecordEmailChangeSend = &hook.Hook[*MailerRecordEvent]{}
	app.hooks.onMailerRecordOTPSend = &hook.Hook[*MailerRecordEvent]{}
	app.hooks.onMailerRecordAuthAlertSend = &hook.Hook[*MailerRecordEvent]{}

	// realtime API event hooks
	app.hooks.onRealtimeConnectRequest = &hook.Hook[*RealtimeConnectRequestEvent]{}
	app.hooks.onRealtimeMessageSend = &hook.Hook[*RealtimeMessageEvent]{}
	app.hooks.onRealtimeSubscribeRequest = &hook.Hook[*RealtimeSubscribeRequestEvent]{}

	// settings event hooks
	app.hooks.onSettingsListRequest = &hook.Hook[*SettingsListRequestEvent]{}
	app.hooks.onSettingsUpdateRequest = &hook.Hook[*SettingsUpdateRequestEvent]{}
	app.hooks.onSettingsReload = &hook.Hook[*SettingsReloadEvent]{}

	// file API event hooks
	app.hooks.onFileDownloadRequest = &hook.Hook[*FileDownloadRequestEvent]{}
	app.hooks.onFileTokenRequest = &hook.Hook[*FileTokenRequestEvent]{}

	// record auth API event hooks
	app.hooks.onRecordAuthRequest = &hook.Hook[*RecordAuthRequestEvent]{}
	app.hooks.onRecordAuthWithPasswordRequest = &hook.Hook[*RecordAuthWithPasswordRequestEvent]{}
	app.hooks.onRecordAuthWithOAuth2Request = &hook.Hook[*RecordAuthWithOAuth2RequestEvent]{}
	app.hooks.onRecordAuthRefreshRequest = &hook.Hook[*RecordAuthRefreshRequestEvent]{}
	app.hooks.onRecordRequestPasswordResetRequest = &hook.Hook[*RecordRequestPasswordResetRequestEvent]{}
	app.hooks.onRecordConfirmPasswordResetRequest = &hook.Hook[*RecordConfirmPasswordResetRequestEvent]{}
	app.hooks.onRecordRequestVerificationRequest = &hook.Hook[*RecordRequestVerificationRequestEvent]{}
	app.hooks.onRecordConfirmVerificationRequest = &hook.Hook[*RecordConfirmVerificationRequestEvent]{}
	app.hooks.onRecordRequestEmailChangeRequest = &hook.Hook[*RecordRequestEmailChangeRequestEvent]{}
	app.hooks.onRecordConfirmEmailChangeRequest = &hook.Hook[*RecordConfirmEmailChangeRequestEvent]{}
	app.hooks.onRecordRequestOTPRequest = &hook.Hook[*RecordCreateOTPRequestEvent]{}
	app.hooks.onRecordAuthWithOTPRequest = &hook.Hook[*RecordAuthWithOTPRequestEvent]{}

	// record crud API event hooks
	app.hooks.onRecordsListRequest = &hook.Hook[*RecordsListRequestEvent]{}
	app.hooks.onRecordViewRequest = &hook.Hook[*RecordRequestEvent]{}
	app.hooks.onRecordCreateRequest = &hook.Hook[*RecordRequestEvent]{}
	app.hooks.onRecordUpdateRequest = &hook.Hook[*RecordRequestEvent]{}
	app.hooks.onRecordDeleteRequest = &hook.Hook[*RecordRequestEvent]{}

	// collection API event hooks
	app.hooks.onCollectionsListRequest = &hook.Hook[*CollectionsListRequestEvent]{}
	app.hooks.onCollectionViewRequest = &hook.Hook[*CollectionRequestEvent]{}
	app.hooks.onCollectionCreateRequest = &hook.Hook[*CollectionRequestEvent]{}
	app.hooks.onCollectionUpdateRequest = &hook.Hook[*CollectionRequestEvent]{}
	app.hooks.onCollectionDeleteRequest = &hook.Hook[*CollectionRequestEvent]{}
	app.hooks.onCollectionsImportRequest = &hook.Hook[*CollectionsImportRequestEvent]{}

	app.hooks.onBatchRequest = &hook.Hook[*BatchRequestEvent]{}
}

// UnsafeWithoutHooks returns a shallow copy of the current app WITHOUT any registered hooks.
//
// NB! Note that using the returned app instance may cause data integrity errors
// since the Record validations and data normalizations (including files uploads)
// rely on the app hooks to work.
func (app *BaseApp) UnsafeWithoutHooks() App {
	clone := *app

	// reset all hook handlers
	clone.initHooks()

	return &clone
}

// Context returns the context associated with the current app instance.
func (app *BaseApp) Context() context.Context {
	return app.ctx
}

// WithContext creates a new shallow copy of the current app with its context set to the given one.
//
// WithContext is often used to customize the default timeouts and/or group the
// execution duration of DB queries, transactions and any other app related operation.
//
// Keep in mind that this context will be used by all queries executed by the new app
// instance meaning that technically you can provide a context.Background() for no limits.
// Be careful with that!
//
// For example:
//
//	ctx, cancel := context.WithTimeout(app.Context(), 5*time.Second)
//	defer cancel()
//
//	ctxApp := app.WithContext(ctx)
//
//	// run your queries using the newly created ctxApp
//	// (in the below example both the Find and Save operations share the same context)
//	record, err := ctxApp.FindRecordById("example", "123")
//	record.Set("name", "abc")
//	err = ctxApp.Save(record)
func (app *BaseApp) WithContext(ctx context.Context) App {
	clone := *app

	clone.ctx = ctx

	// wrap each distinct builder only once so that the identity relations
	// between them are preserved (e.g. in PgBase the aux builders are
	// the same as the main ones and in a transaction all of them are the same tx)
	wrapped := map[dbx.Builder]dbx.Builder{}
	wrap := func(b dbx.Builder) dbx.Builder {
		if b == nil {
			return nil // not initialized (or the optional PostgreSQL connection is disabled)
		}
		if w, ok := wrapped[b]; ok {
			return w
		}
		w := &contextDBBuilder{b, ctx}
		wrapped[b] = w
		return w
	}

	clone.concurrentDB = wrap(app.concurrentDB)
	clone.nonconcurrentDB = wrap(app.nonconcurrentDB)
	clone.auxConcurrentDB = wrap(app.auxConcurrentDB)
	clone.auxNonconcurrentDB = wrap(app.auxNonconcurrentDB)
	clone.postgresConcurrentDB = wrap(app.postgresConcurrentDB)
	clone.postgresNonconcurrentDB = wrap(app.postgresNonconcurrentDB)

	return &clone
}

// Logger returns the default app logger.
//
// If the application is not bootstrapped yet, fallbacks to slog.Default().
func (app *BaseApp) Logger() *slog.Logger {
	if app.logger == nil {
		return slog.Default()
	}

	return app.logger
}

// TxInfo returns the transaction associated with the current app instance (if any).
//
// Could be used if you want to execute indirectly a function after
// the related app transaction completes using `app.TxInfo().OnAfterFunc(callback)`.
func (app *BaseApp) TxInfo() *TxAppInfo {
	return app.txInfo
}

// IsTransactional checks if the current app instance is part of a transaction.
func (app *BaseApp) IsTransactional() bool {
	return app.TxInfo() != nil
}

// IsBootstrapped checks if the application was initialized
// (aka. whether Bootstrap() was called).
func (app *BaseApp) IsBootstrapped() bool {
	return app.concurrentDB != nil && app.auxConcurrentDB != nil
}

// Bootstrap initializes the application
// (aka. create data dir, open db connections, load settings, etc.).
//
// It calls ClearBootstrap() if the application was already bootstrapped.
func (app *BaseApp) Bootstrap() error {
	event := &BootstrapEvent{}
	event.App = app

	err := app.OnBootstrap().Trigger(event, func(e *BootstrapEvent) error {
		// clear previous bootstrap state (if any)
		if err := app.ClearBootstrap(); err != nil {
			return err
		}

		// ensure that data dir exist
		if err := os.MkdirAll(app.DataDir(), os.ModePerm); err != nil {
			return err
		}

		if err := app.initDataDB(); err != nil {
			return err
		}

		if err := app.initAuxDB(); err != nil {
			return err
		}

		if err := app.initLogger(); err != nil {
			return err
		}

		if err := app.RunSystemMigrations(); err != nil {
			return err
		}

		if err := app.initInstance(); err != nil {
			return err
		}
		if err := app.ReloadCachedCollections(); err != nil {
			return err
		}

		if err := app.ReloadSettings(); err != nil {
			return err
		}

		// try to cleanup the pb_data temp directory (if any)
		_ = os.RemoveAll(filepath.Join(app.DataDir(), LocalTempDirName))

		return nil
	})

	// add a more user friendly message in case users forgot to call
	// e.Next() as part of their bootstrap hook
	if err == nil && !app.IsBootstrapped() {
		app.Logger().Warn("OnBootstrap hook didn't fail but the app is still not bootstrapped - maybe missing e.Next()?")
	}

	return err
}

// Deprecated: use [ClearBootstrap].
func (app *BaseApp) ResetBootstrapState() error {
	return app.ClearBootstrap()
}

// ClearBootstrap releases the initialized core app resources
// (closing db connections, stopping cron ticker, etc.).
//
// This method is no-op if the application is not bootstrapped yet.
func (app *BaseApp) ClearBootstrap() error {
	if !app.IsBootstrapped() {
		return nil
	}

	event := &BootstrapEvent{}
	event.App = app

	return app.OnBootstrapClear().Trigger(event, func(e *BootstrapEvent) error {
		type closer interface {
			Close() error
		}

		var errs []error

		dbs := []*dbx.Builder{
			&app.concurrentDB,
			&app.nonconcurrentDB,

			&app.postgresConcurrentDB,
			&app.postgresNonconcurrentDB,
		}

		for _, db := range dbs {
			if db == nil || *db == nil {
				continue
			}
			if v, ok := (*db).Unwrap().(closer); ok {
				if err := v.Close(); err != nil {
					errs = append(errs, err)
				}
			}
			*db = nil
		}

		// note: the aux builders share the already closed main pools
		app.auxConcurrentDB = nil
		app.auxNonconcurrentDB = nil

		app.fileStorageCache.reset()

		if len(errs) > 0 {
			return errors.Join(errs...)
		}

		return nil
	})
}

// DB returns the default app data.db builder instance.
//
// It automatically routes the
// SELECT queries to the underlying concurrent db pool and everything
// else to the nonconcurrent one.
//
// For more finer control over the used connections pools you can
// call directly ConcurrentDB() or NonconcurrentDB().
func (app *BaseApp) DB() dbx.Builder {
	// transactional or both are nil
	if app.concurrentDB == app.nonconcurrentDB {
		return app.concurrentDB
	}

	return &dualDBBuilder{
		concurrentDB:    app.concurrentDB,
		nonconcurrentDB: app.nonconcurrentDB,
	}
}

// ConcurrentDB returns the concurrent app data.db builder instance.
//
// This method is used mainly internally for executing db read
// operations in a concurrent/non-blocking manner.
//
// Most users should use simply DB() as it will automatically
// route the query execution to ConcurrentDB() or NonconcurrentDB().
//
// In a transaction the ConcurrentDB() and NonconcurrentDB() refer to the same *dbx.TX instance.
func (app *BaseApp) ConcurrentDB() dbx.Builder {
	return app.concurrentDB
}

// NonconcurrentDB returns the app data.db builder instance used for write operations.
//
// Despite its name (kept for compatibility), the returned db instance is NOT
// limited to a single open connection. It has its own connections pool and the
// write operations and transactions can run in parallel (see [BaseApp.RunInTransaction]).
//
// This method is used mainly internally and in the tests to execute write
// (save/delete) db operations to coordinate writes within a transaction.
//
// Most users should use simply DB() as it will automatically
// route the query execution to ConcurrentDB() or NonconcurrentDB().
//
// In a transaction the ConcurrentDB() and NonconcurrentDB() refer to the same *dbx.TX instance.
func (app *BaseApp) NonconcurrentDB() dbx.Builder {
	return app.nonconcurrentDB
}

// AuxDB returns the app auxiliary.db builder instance.
//
// It automatically routes the
// SELECT queries to the underlying concurrent db pool and everything
// else to the nonconcurrent one.
//
// For more finer control over the used connections pools you can
// call directly AuxConcurrentDB() or AuxNonconcurrentDB().
func (app *BaseApp) AuxDB() dbx.Builder {
	// transactional or both are nil
	if app.auxConcurrentDB == app.auxNonconcurrentDB {
		return app.auxConcurrentDB
	}

	return &dualDBBuilder{
		concurrentDB:    app.auxConcurrentDB,
		nonconcurrentDB: app.auxNonconcurrentDB,
	}
}

// AuxConcurrentDB returns the concurrent app auxiliary.db builder instance.
//
// This method is used mainly internally for executing db read
// operations in a concurrent/non-blocking manner.
//
// Most users should use simply AuxDB() as it will automatically
// route the query execution to AuxConcurrentDB() or AuxNonconcurrentDB().
//
// In a transaction the AuxConcurrentDB() and AuxNonconcurrentDB() refer to the same *dbx.TX instance.
func (app *BaseApp) AuxConcurrentDB() dbx.Builder {
	return app.auxConcurrentDB
}

// AuxNonconcurrentDB returns the app auxiliary.db builder instance used for write operations.
//
// Despite its name (kept for compatibility), the returned db instance is NOT
// limited to a single open connection. It shares the connections pool of
// ConcurrentDB() so that the auxiliary writes don't contend with the main ones.
//
// This method is used mainly internally and in the tests to execute write
// (save/delete) db operations to coordinate writes within a transaction.
//
// Most users should use simply AuxDB() as it will automatically
// route the query execution to AuxConcurrentDB() or AuxNonconcurrentDB().
//
// In a transaction the AuxConcurrentDB() and AuxNonconcurrentDB() refer to the same *dbx.TX instance.
func (app *BaseApp) AuxNonconcurrentDB() dbx.Builder {
	return app.auxNonconcurrentDB
}

// DataDir returns the app data directory path.
func (app *BaseApp) DataDir() string {
	return app.config.DataDir
}

// EncryptionEnv returns the name of the app secret env key
// (currently used primarily for optional settings encryption but this may change in the future).
func (app *BaseApp) EncryptionEnv() string {
	return app.config.EncryptionEnv
}

// IsDev returns whether the app is in dev mode.
//
// When enabled logs, executed sql statements, etc. are printed to the stderr.
func (app *BaseApp) IsDev() bool {
	return app.config.IsDev
}

// Settings returns the loaded app settings.
func (app *BaseApp) Settings() *Settings {
	return app.settings
}

// Store returns the app runtime store.
func (app *BaseApp) Store() *store.Store[string, any] {
	return app.store
}

// Cron returns the app cron instance.
func (app *BaseApp) Cron() *cron.Cron {
	return app.cron
}

// SubscriptionsBroker returns the app realtime subscriptions broker instance.
func (app *BaseApp) SubscriptionsBroker() *subscriptions.Broker {
	return app.subscriptionsBroker
}

// NewMailClient creates and returns a new SMTP or Sendmail client
// based on the current app settings.
func (app *BaseApp) NewMailClient() mailer.Mailer {
	var client mailer.Mailer

	// init mailer client
	if app.Settings().SMTP.Enabled {
		client = &mailer.SMTPClient{
			Host:       app.Settings().SMTP.Host,
			Port:       app.Settings().SMTP.Port,
			Username:   app.Settings().SMTP.Username,
			Password:   app.Settings().SMTP.Password,
			TLS:        app.Settings().SMTP.TLS,
			AuthMethod: app.Settings().SMTP.AuthMethod,
			LocalName:  app.Settings().SMTP.LocalName,
		}
	} else {
		client = &mailer.Sendmail{}
	}

	// register the app level hook
	if h, ok := client.(mailer.SendInterceptor); ok {
		h.OnSend().Bind(&hook.Handler[*mailer.SendEvent]{
			Id: "__pbMailerOnSend__",
			Func: func(e *mailer.SendEvent) error {
				appEvent := new(MailerEvent)
				appEvent.App = app
				appEvent.Mailer = client
				appEvent.Message = e.Message

				return app.OnMailerSend().Trigger(appEvent, func(ae *MailerEvent) error {
					e.Message = ae.Message

					// print the mail in the console to assist with the debugging
					if app.IsDev() {
						logDate := new(strings.Builder)
						log.New(logDate, "", log.LstdFlags).Print()

						mailLog := new(strings.Builder)
						mailLog.WriteString(strings.TrimSpace(logDate.String()))
						mailLog.WriteString(" Mail sent\n")
						fmt.Fprintf(mailLog, "├─ From: %v\n", ae.Message.From)
						fmt.Fprintf(mailLog, "├─ To: %v\n", ae.Message.To)
						fmt.Fprintf(mailLog, "├─ Cc: %v\n", ae.Message.Cc)
						fmt.Fprintf(mailLog, "├─ Bcc: %v\n", ae.Message.Bcc)
						fmt.Fprintf(mailLog, "├─ Subject: %v\n", ae.Message.Subject)

						if len(ae.Message.Attachments) > 0 {
							attachmentKeys := make([]string, 0, len(ae.Message.Attachments))
							for k := range ae.Message.Attachments {
								attachmentKeys = append(attachmentKeys, k)
							}
							fmt.Fprintf(mailLog, "├─ Attachments: %v\n", attachmentKeys)
						}

						if len(ae.Message.InlineAttachments) > 0 {
							attachmentKeys := make([]string, 0, len(ae.Message.InlineAttachments))
							for k := range ae.Message.InlineAttachments {
								attachmentKeys = append(attachmentKeys, k)
							}
							fmt.Fprintf(mailLog, "├─ InlineAttachments: %v\n", attachmentKeys)
						}

						const indentation = "        "
						if ae.Message.Text != "" {
							textParts := strings.Split(strings.TrimSpace(ae.Message.Text), "\n")
							textIndented := indentation + strings.Join(textParts, "\n"+indentation)
							fmt.Fprintf(mailLog, "└─ Text:\n%s", textIndented)
						} else {
							htmlParts := strings.Split(strings.TrimSpace(ae.Message.HTML), "\n")
							htmlIndented := indentation + strings.Join(htmlParts, "\n"+indentation)
							fmt.Fprintf(mailLog, "└─ HTML:\n%s", htmlIndented)
						}

						color.HiBlack("%s", mailLog.String())
					}

					// send the email with the new mailer in case it was replaced
					if client != ae.Mailer {
						return ae.Mailer.Send(e.Message)
					}

					return e.Next()
				})
			},
		})
	}

	return client
}

// NewFilesystem creates a new local or S3 filesystem instance
// for managing regular app files (ex. record uploads)
// based on the current app settings.
//
// NB! Make sure to call Close() on the returned result
// after you are done working with it.
func (app *BaseApp) NewFilesystem() (*filesystem.System, error) {
	return app.NewFilesystemForCollection(nil)
}

// NewFilesystemForCollection creates a new local or S3 filesystem instance
// for managing regular app files based on the collection storage options.
//
// NB! Make sure to call Close() on the returned result
// after you are done working with it.
func (app *BaseApp) NewFilesystemForCollection(c *Collection) (*filesystem.System, error) {
	kind, host, err := app.fileStorageKind(c)
	if err != nil {
		return nil, err
	}

	var fsys *filesystem.System
	switch kind {
	case fileStorageS3:
		fsys, err = app.newS3Filesystem()
	case fileStorageRemote:
		fsys, err = filesystem.NewRemote(host.URL, host.Secret)
	default:
		fsys, err = filesystem.NewLocal(filepath.Join(app.DataDir(), LocalStorageDirName))
	}
	if err != nil {
		return nil, err
	}

	fsys.SetContext(app.Context())

	return fsys, nil
}

const (
	fileStorageLocal  = "local"
	fileStorageS3     = "s3"
	fileStorageRemote = "remote"
)

// fileStorageKind reports where the record files of c (or the app files
// when c is nil) are stored. host is set only for fileStorageRemote.
func (app *BaseApp) fileStorageKind(c *Collection) (string, *FileHost, error) {
	var state *fileStorageState
	if app.IsBootstrapped() {
		var err error
		state, err = app.fileStorageState()
		if err != nil {
			return "", nil, err
		}
	}

	if state != nil {
		mode, host := state.mode, state.host
		if mode == "s3" {
			return fileStorageS3, nil, nil
		}
		// A full PgBase host serves the other instances in any mode. A
		// bucket serves only fileServer mode, so a bucket started next to
		// local-mode instances cannot silently move their files.
		if host != nil && (host.Mode == "full" || (host.Mode == "bucket" && mode == "fileServer")) {
			id, err := app.InstanceID()
			if err != nil {
				return "", nil, err
			}
			if id != host.InstanceID {
				return fileStorageRemote, host, nil
			}
		}
	}

	useS3 := false
	if c != nil {
		useS3 = c.UsesS3Files(app)
	} else if app.settings != nil {
		useS3 = app.settings.S3.Enabled
	}

	if useS3 {
		return fileStorageS3, nil, nil
	}

	return fileStorageLocal, nil, nil
}

func (app *BaseApp) newS3Filesystem() (*filesystem.System, error) {
	if app.settings != nil && app.settings.S3.Enabled {
		return filesystem.NewS3(
			app.settings.S3.Bucket,
			app.settings.S3.Region,
			app.settings.S3.Endpoint,
			app.settings.S3.AccessKey,
			app.settings.S3.Secret,
			app.settings.S3.ForcePathStyle,
		)
	}

	return nil, errors.New("S3 storage is not configured")
}

// NewBackupsFilesystem creates a new local or S3 filesystem instance
// for managing app backups based on the current app settings.
//
// NB! Make sure to call Close() on the returned result
// after you are done working with it.
func (app *BaseApp) NewBackupsFilesystem() (fsys *filesystem.System, err error) {
	if app.settings != nil && app.settings.Backups.S3.Enabled {
		fsys, err = filesystem.NewS3(
			app.settings.Backups.S3.Bucket,
			app.settings.Backups.S3.Region,
			app.settings.Backups.S3.Endpoint,
			app.settings.Backups.S3.AccessKey,
			app.settings.Backups.S3.Secret,
			app.settings.Backups.S3.ForcePathStyle,
		)
	} else {
		// fallback to local filesystem
		fsys, err = filesystem.NewLocal(filepath.Join(app.DataDir(), LocalBackupsDirName))
	}
	if err != nil {
		return nil, err
	}

	fsys.SetContext(app.Context())

	return fsys, nil
}

// Restart restarts (aka. replaces) the current running application process.
//
// NB! It relies on execve which is supported only on UNIX based systems.
func (app *BaseApp) Restart() error {
	if runtime.GOOS == "windows" {
		return errors.New("restart is not supported on windows")
	}

	execPath, err := os.Executable()
	if err != nil {
		return err
	}

	event := &TerminateEvent{}
	event.App = app
	event.IsRestart = true

	return app.OnTerminate().Trigger(event, func(e *TerminateEvent) error {
		_ = e.App.ClearBootstrap()

		// attempt to restart the bootstrap process in case execve returns an error for some reason
		defer func() {
			if err := e.App.Bootstrap(); err != nil {
				app.Logger().Error("Failed to rebootstrap the application after failed app.Restart()", "error", err)
			}
		}()

		return execve(execPath, os.Args, os.Environ())
	})
}

// RunSystemMigrations applies all new migrations registered in the [core.SystemMigrations] list.
func (app *BaseApp) RunSystemMigrations() error {
	_, err := NewMigrationsRunner(app, SystemMigrations).Up()
	return err
}

// RunAppMigrations applies all new migrations registered in the [core.AppMigrations] list.
func (app *BaseApp) RunAppMigrations() error {
	_, err := NewMigrationsRunner(app, AppMigrations).Up()
	return err
}

// RunAllMigrations applies all system and app migrations
// (aka. from both [core.SystemMigrations] and [core.AppMigrations]).
func (app *BaseApp) RunAllMigrations() error {
	list := MigrationsList{}
	list.Copy(SystemMigrations)
	list.Copy(AppMigrations)
	_, err := NewMigrationsRunner(app, list).Up()
	return err
}

// -------------------------------------------------------------------
// App event hooks
// -------------------------------------------------------------------

func (app *BaseApp) OnBootstrap() *hook.Hook[*BootstrapEvent] {
	return app.hooks.onBootstrap
}

func (app *BaseApp) OnBootstrapClear() *hook.Hook[*BootstrapEvent] {
	return app.hooks.onBootstrapClear
}

func (app *BaseApp) OnServe() *hook.Hook[*ServeEvent] {
	return app.hooks.onServe
}

func (app *BaseApp) OnTerminate() *hook.Hook[*TerminateEvent] {
	return app.hooks.onTerminate
}

func (app *BaseApp) OnBackupCreate() *hook.Hook[*BackupEvent] {
	return app.hooks.onBackupCreate
}

func (app *BaseApp) OnBackupRestore() *hook.Hook[*BackupEvent] {
	return app.hooks.onBackupRestore
}

// ---------------------------------------------------------------

func (app *BaseApp) OnModelCreate(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelCreate, tags...)
}

func (app *BaseApp) OnModelCreateExecute(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelCreateExecute, tags...)
}

func (app *BaseApp) OnModelAfterCreateSuccess(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelAfterCreateSuccess, tags...)
}

func (app *BaseApp) OnModelAfterCreateError(tags ...string) *hook.TaggedHook[*ModelErrorEvent] {
	return hook.NewTaggedHook(app.hooks.onModelAfterCreateError, tags...)
}

func (app *BaseApp) OnModelUpdate(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelUpdate, tags...)
}

func (app *BaseApp) OnModelUpdateExecute(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelUpdateWrite, tags...)
}

func (app *BaseApp) OnModelAfterUpdateSuccess(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelAfterUpdateSuccess, tags...)
}

func (app *BaseApp) OnModelAfterUpdateError(tags ...string) *hook.TaggedHook[*ModelErrorEvent] {
	return hook.NewTaggedHook(app.hooks.onModelAfterUpdateError, tags...)
}

func (app *BaseApp) OnModelValidate(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelValidate, tags...)
}

func (app *BaseApp) OnModelDelete(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelDelete, tags...)
}

func (app *BaseApp) OnModelDeleteExecute(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelDeleteExecute, tags...)
}

func (app *BaseApp) OnModelAfterDeleteSuccess(tags ...string) *hook.TaggedHook[*ModelEvent] {
	return hook.NewTaggedHook(app.hooks.onModelAfterDeleteSuccess, tags...)
}

func (app *BaseApp) OnModelAfterDeleteError(tags ...string) *hook.TaggedHook[*ModelErrorEvent] {
	return hook.NewTaggedHook(app.hooks.onModelAfterDeleteError, tags...)
}

func (app *BaseApp) OnRecordEnrich(tags ...string) *hook.TaggedHook[*RecordEnrichEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordEnrich, tags...)
}

func (app *BaseApp) OnRecordValidate(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordValidate, tags...)
}

func (app *BaseApp) OnRecordCreate(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordCreate, tags...)
}

func (app *BaseApp) OnRecordCreateExecute(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordCreateExecute, tags...)
}

func (app *BaseApp) OnRecordAfterCreateSuccess(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAfterCreateSuccess, tags...)
}

func (app *BaseApp) OnRecordAfterCreateError(tags ...string) *hook.TaggedHook[*RecordErrorEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAfterCreateError, tags...)
}

func (app *BaseApp) OnRecordUpdate(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordUpdate, tags...)
}

func (app *BaseApp) OnRecordUpdateExecute(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordUpdateExecute, tags...)
}

func (app *BaseApp) OnRecordAfterUpdateSuccess(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAfterUpdateSuccess, tags...)
}

func (app *BaseApp) OnRecordAfterUpdateError(tags ...string) *hook.TaggedHook[*RecordErrorEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAfterUpdateError, tags...)
}

func (app *BaseApp) OnRecordDelete(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordDelete, tags...)
}

func (app *BaseApp) OnRecordDeleteExecute(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordDeleteExecute, tags...)
}

func (app *BaseApp) OnRecordAfterDeleteSuccess(tags ...string) *hook.TaggedHook[*RecordEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAfterDeleteSuccess, tags...)
}

func (app *BaseApp) OnRecordAfterDeleteError(tags ...string) *hook.TaggedHook[*RecordErrorEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAfterDeleteError, tags...)
}

func (app *BaseApp) OnCollectionValidate(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionValidate, tags...)
}

func (app *BaseApp) OnCollectionCreate(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionCreate, tags...)
}

func (app *BaseApp) OnCollectionCreateExecute(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionCreateExecute, tags...)
}

func (app *BaseApp) OnCollectionAfterCreateSuccess(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionAfterCreateSuccess, tags...)
}

func (app *BaseApp) OnCollectionAfterCreateError(tags ...string) *hook.TaggedHook[*CollectionErrorEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionAfterCreateError, tags...)
}

func (app *BaseApp) OnCollectionUpdate(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionUpdate, tags...)
}

func (app *BaseApp) OnCollectionUpdateExecute(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionUpdateExecute, tags...)
}

func (app *BaseApp) OnCollectionAfterUpdateSuccess(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionAfterUpdateSuccess, tags...)
}

func (app *BaseApp) OnCollectionAfterUpdateError(tags ...string) *hook.TaggedHook[*CollectionErrorEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionAfterUpdateError, tags...)
}

func (app *BaseApp) OnCollectionDelete(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionDelete, tags...)
}

func (app *BaseApp) OnCollectionDeleteExecute(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionDeleteExecute, tags...)
}

func (app *BaseApp) OnCollectionAfterDeleteSuccess(tags ...string) *hook.TaggedHook[*CollectionEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionAfterDeleteSuccess, tags...)
}

func (app *BaseApp) OnCollectionAfterDeleteError(tags ...string) *hook.TaggedHook[*CollectionErrorEvent] {
	return hook.NewTaggedHook(app.hooks.onCollectionAfterDeleteError, tags...)
}

// -------------------------------------------------------------------
// Mailer event hooks
// -------------------------------------------------------------------

func (app *BaseApp) OnMailerSend() *hook.Hook[*MailerEvent] {
	return app.hooks.onMailerSend
}

func (app *BaseApp) OnMailerRecordPasswordResetSend(tags ...string) *hook.TaggedHook[*MailerRecordEvent] {
	return hook.NewTaggedHook(app.hooks.onMailerRecordPasswordResetSend, tags...)
}

func (app *BaseApp) OnMailerRecordVerificationSend(tags ...string) *hook.TaggedHook[*MailerRecordEvent] {
	return hook.NewTaggedHook(app.hooks.onMailerRecordVerificationSend, tags...)
}

func (app *BaseApp) OnMailerRecordEmailChangeSend(tags ...string) *hook.TaggedHook[*MailerRecordEvent] {
	return hook.NewTaggedHook(app.hooks.onMailerRecordEmailChangeSend, tags...)
}

func (app *BaseApp) OnMailerRecordOTPSend(tags ...string) *hook.TaggedHook[*MailerRecordEvent] {
	return hook.NewTaggedHook(app.hooks.onMailerRecordOTPSend, tags...)
}

func (app *BaseApp) OnMailerRecordAuthAlertSend(tags ...string) *hook.TaggedHook[*MailerRecordEvent] {
	return hook.NewTaggedHook(app.hooks.onMailerRecordAuthAlertSend, tags...)
}

// -------------------------------------------------------------------
// Realtime API event hooks
// -------------------------------------------------------------------

func (app *BaseApp) OnRealtimeConnectRequest() *hook.Hook[*RealtimeConnectRequestEvent] {
	return app.hooks.onRealtimeConnectRequest
}

func (app *BaseApp) OnRealtimeMessageSend() *hook.Hook[*RealtimeMessageEvent] {
	return app.hooks.onRealtimeMessageSend
}

func (app *BaseApp) OnRealtimeSubscribeRequest() *hook.Hook[*RealtimeSubscribeRequestEvent] {
	return app.hooks.onRealtimeSubscribeRequest
}

// -------------------------------------------------------------------
// Settings API event hooks
// -------------------------------------------------------------------

func (app *BaseApp) OnSettingsListRequest() *hook.Hook[*SettingsListRequestEvent] {
	return app.hooks.onSettingsListRequest
}

func (app *BaseApp) OnSettingsUpdateRequest() *hook.Hook[*SettingsUpdateRequestEvent] {
	return app.hooks.onSettingsUpdateRequest
}

func (app *BaseApp) OnSettingsReload() *hook.Hook[*SettingsReloadEvent] {
	return app.hooks.onSettingsReload
}

// -------------------------------------------------------------------
// File API event hooks
// -------------------------------------------------------------------

func (app *BaseApp) OnFileDownloadRequest(tags ...string) *hook.TaggedHook[*FileDownloadRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onFileDownloadRequest, tags...)
}

func (app *BaseApp) OnFileTokenRequest(tags ...string) *hook.TaggedHook[*FileTokenRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onFileTokenRequest, tags...)
}

// -------------------------------------------------------------------
// Record auth API event hooks
// -------------------------------------------------------------------

func (app *BaseApp) OnRecordAuthRequest(tags ...string) *hook.TaggedHook[*RecordAuthRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAuthRequest, tags...)
}

func (app *BaseApp) OnRecordAuthWithPasswordRequest(tags ...string) *hook.TaggedHook[*RecordAuthWithPasswordRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAuthWithPasswordRequest, tags...)
}

func (app *BaseApp) OnRecordAuthWithOAuth2Request(tags ...string) *hook.TaggedHook[*RecordAuthWithOAuth2RequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAuthWithOAuth2Request, tags...)
}

func (app *BaseApp) OnRecordAuthRefreshRequest(tags ...string) *hook.TaggedHook[*RecordAuthRefreshRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAuthRefreshRequest, tags...)
}

func (app *BaseApp) OnRecordRequestPasswordResetRequest(tags ...string) *hook.TaggedHook[*RecordRequestPasswordResetRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordRequestPasswordResetRequest, tags...)
}

func (app *BaseApp) OnRecordConfirmPasswordResetRequest(tags ...string) *hook.TaggedHook[*RecordConfirmPasswordResetRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordConfirmPasswordResetRequest, tags...)
}

func (app *BaseApp) OnRecordRequestVerificationRequest(tags ...string) *hook.TaggedHook[*RecordRequestVerificationRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordRequestVerificationRequest, tags...)
}

func (app *BaseApp) OnRecordConfirmVerificationRequest(tags ...string) *hook.TaggedHook[*RecordConfirmVerificationRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordConfirmVerificationRequest, tags...)
}

func (app *BaseApp) OnRecordRequestEmailChangeRequest(tags ...string) *hook.TaggedHook[*RecordRequestEmailChangeRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordRequestEmailChangeRequest, tags...)
}

func (app *BaseApp) OnRecordConfirmEmailChangeRequest(tags ...string) *hook.TaggedHook[*RecordConfirmEmailChangeRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordConfirmEmailChangeRequest, tags...)
}

func (app *BaseApp) OnRecordRequestOTPRequest(tags ...string) *hook.TaggedHook[*RecordCreateOTPRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordRequestOTPRequest, tags...)
}

func (app *BaseApp) OnRecordAuthWithOTPRequest(tags ...string) *hook.TaggedHook[*RecordAuthWithOTPRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordAuthWithOTPRequest, tags...)
}

// -------------------------------------------------------------------
// Record CRUD API event hooks
// -------------------------------------------------------------------

func (app *BaseApp) OnRecordsListRequest(tags ...string) *hook.TaggedHook[*RecordsListRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordsListRequest, tags...)
}

func (app *BaseApp) OnRecordViewRequest(tags ...string) *hook.TaggedHook[*RecordRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordViewRequest, tags...)
}

func (app *BaseApp) OnRecordCreateRequest(tags ...string) *hook.TaggedHook[*RecordRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordCreateRequest, tags...)
}

func (app *BaseApp) OnRecordUpdateRequest(tags ...string) *hook.TaggedHook[*RecordRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordUpdateRequest, tags...)
}

func (app *BaseApp) OnRecordDeleteRequest(tags ...string) *hook.TaggedHook[*RecordRequestEvent] {
	return hook.NewTaggedHook(app.hooks.onRecordDeleteRequest, tags...)
}

// -------------------------------------------------------------------
// Collection API event hooks
// -------------------------------------------------------------------

func (app *BaseApp) OnCollectionsListRequest() *hook.Hook[*CollectionsListRequestEvent] {
	return app.hooks.onCollectionsListRequest
}

func (app *BaseApp) OnCollectionViewRequest() *hook.Hook[*CollectionRequestEvent] {
	return app.hooks.onCollectionViewRequest
}

func (app *BaseApp) OnCollectionCreateRequest() *hook.Hook[*CollectionRequestEvent] {
	return app.hooks.onCollectionCreateRequest
}

func (app *BaseApp) OnCollectionUpdateRequest() *hook.Hook[*CollectionRequestEvent] {
	return app.hooks.onCollectionUpdateRequest
}

func (app *BaseApp) OnCollectionDeleteRequest() *hook.Hook[*CollectionRequestEvent] {
	return app.hooks.onCollectionDeleteRequest
}

func (app *BaseApp) OnCollectionsImportRequest() *hook.Hook[*CollectionsImportRequestEvent] {
	return app.hooks.onCollectionsImportRequest
}

func (app *BaseApp) OnBatchRequest() *hook.Hook[*BatchRequestEvent] {
	return app.hooks.onBatchRequest
}

// -------------------------------------------------------------------
// Helpers
// -------------------------------------------------------------------

func (app *BaseApp) initDataDB() error {
	if err := app.loadDatabaseConfig(); err != nil {
		return err
	}
	dbPath := app.config.DBDSN
	connect := app.config.DBConnect
	if connect == nil {
		connect = func(dsn string) (*dbx.DB, error) { return ConnectDatabase(app.config.DBDriver, dsn) }
	}

	concurrentDB, err := connect(dbPath)
	if err != nil {
		return err
	}
	concurrentDB = concurrentDB.WithContext(app.Context())
	concurrentDB.DB().SetMaxOpenConns(app.config.DataMaxOpenConns)
	concurrentDB.DB().SetMaxIdleConns(app.config.DataMaxIdleConns)
	concurrentDB.DB().SetConnMaxIdleTime(3 * time.Minute)

	// The writes have their own pool because a transaction could need a second
	// connection for a read outside of it (e.g. from a hook that uses the parent app).
	// With a shared pool enough parallel transactions will block each other forever.
	nonconcurrentDB, err := connect(dbPath)
	if err != nil {
		_ = concurrentDB.Close()
		return err
	}
	nonconcurrentDB = nonconcurrentDB.WithContext(app.Context())
	nonconcurrentDB.DB().SetMaxOpenConns(min(app.config.DataMaxOpenConns, DefaultDataMaxWriteConns))
	nonconcurrentDB.DB().SetMaxIdleConns(min(app.config.DataMaxIdleConns, DefaultDataMaxWriteConns))
	nonconcurrentDB.DB().SetConnMaxIdleTime(3 * time.Minute)

	if app.IsDev() {
		nonconcurrentDB.QueryLogFunc = func(ctx context.Context, t time.Duration, sql string, rows *sql.Rows, err error) {
			color.HiBlack("[%.2fms] %v\n", float64(t.Milliseconds()), normalizeSQLLog(sql))
		}
		nonconcurrentDB.ExecLogFunc = func(ctx context.Context, t time.Duration, sql string, result sql.Result, err error) {
			color.HiBlack("[%.2fms] %v\n", float64(t.Milliseconds()), normalizeSQLLog(sql))
		}
		concurrentDB.QueryLogFunc = nonconcurrentDB.QueryLogFunc
		concurrentDB.ExecLogFunc = nonconcurrentDB.ExecLogFunc
	}

	app.concurrentDB = concurrentDB
	app.nonconcurrentDB = nonconcurrentDB

	return nil
}

func (app *BaseApp) effectiveQueryTimeout() time.Duration {
	if app.queryTimeoutOverride != nil {
		if d := time.Duration(app.queryTimeoutOverride.Load()); d > 0 {
			return d
		}
	}

	return app.config.QueryTimeout
}

// applyDatabaseSettings updates the live PostgreSQL connection pools,
// statement cache policy, and query timeout override from the loaded settings.
func (app *BaseApp) applyDatabaseSettings() {
	if app.IsTransactional() {
		return
	}

	s := app.Settings()
	s.mu.RLock()
	cfg := s.Database
	s.mu.RUnlock()

	maxRead := cfg.MaxReadConns
	if maxRead <= 0 {
		maxRead = app.config.DataMaxOpenConns
	}
	maxWrite := cfg.MaxWriteConns
	if maxWrite <= 0 {
		maxWrite = DefaultDatabaseMaxWriteConns
	}
	maxIdle := cfg.MaxIdleConns
	if maxIdle <= 0 {
		maxIdle = app.config.DataMaxIdleConns
	}

	if db, ok := unwrapBuilder(app.concurrentDB).(*dbx.DB); ok && db != nil && db.DB() != nil {
		db.DB().SetMaxOpenConns(maxRead)
		db.DB().SetMaxIdleConns(min(maxIdle, maxRead))
	}
	if db, ok := unwrapBuilder(app.nonconcurrentDB).(*dbx.DB); ok && db != nil && db.DB() != nil {
		db.DB().SetMaxOpenConns(maxWrite)
		db.DB().SetMaxIdleConns(min(maxIdle, maxWrite))
	}

	setDBStatementCacheEnabled(app.concurrentDB, cfg.StatementCache)
	setDBStatementCacheEnabled(app.nonconcurrentDB, cfg.StatementCache)

	if app.queryTimeoutOverride != nil {
		if cfg.QueryTimeout > 0 {
			app.queryTimeoutOverride.Store(int64(time.Duration(cfg.QueryTimeout) * time.Second))
		} else {
			app.queryTimeoutOverride.Store(0)
		}
	}
}

var sqlLogReplacements = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`\[\[([^\[\]\{\}\.]+)\.([^\[\]\{\}\.]+)\]\]`), "`$1`.`$2`"},
	{regexp.MustCompile(`\{\{([^\[\]\{\}\.]+)\.([^\[\]\{\}\.]+)\}\}`), "`$1`.`$2`"},
	{regexp.MustCompile(`([^'"])?\{\{`), "$1`"},
	{regexp.MustCompile(`\}\}([^'"])?`), "`$1"},
	{regexp.MustCompile(`([^'"])?\[\[`), "$1`"},
	{regexp.MustCompile(`\]\]([^'"])?`), "`$1"},
	{regexp.MustCompile(`<nil>`), "NULL"},
}

// normalizeSQLLog replaces common query builder characters with their plain SQL version for easier debugging.
// The query is still not suitable for execution and should be used only for log and debug purposes
// (the normalization is done here to avoid breaking changes in dbx).
func normalizeSQLLog(sql string) string {
	for _, item := range sqlLogReplacements {
		sql = item.pattern.ReplaceAllString(sql, item.replacement)
	}

	return sql
}

func (app *BaseApp) initAuxDB() error {
	app.auxConcurrentDB = app.concurrentDB

	// The aux writes (e.g. the activity logs) don't have to be coordinated
	// with the main ones, so they use the concurrent pool to not take
	// connections from the write one.
	//
	// The builder is cloned in order to still be distinguishable from the
	// auxConcurrentDB one, which is how a transaction is recognized.
	concurrentDB, ok := app.concurrentDB.(*dbx.DB)
	if !ok {
		return fmt.Errorf("unexpected concurrent db type %T", app.concurrentDB)
	}
	app.auxNonconcurrentDB = concurrentDB.WithContext(app.Context())

	return nil
}

// @todo remove after refactoring the FilesManager interface
func supportFiles(m Model) bool {
	var collection *Collection
	switch v := m.(type) {
	case *Collection:
		collection = v
	case *Record:
		collection = v.Collection()
	case RecordProxy:
		if v.ProxyRecord() != nil {
			collection = v.ProxyRecord().Collection()
		}
	}

	if collection == nil {
		return true
	}

	for _, f := range collection.Fields {
		if f.Type() == FieldTypeFile {
			return true
		}
	}

	return false
}

const (
	systemHookIdCollectionGuard     = "__pbCollectionGuardSystemHook__"
	systemHookIdCollectionScopeJoin = "__pbCollectionScopeJoinSystemHook__"
)

func (app *BaseApp) registerBaseHooks() {
	// Reject hidden metadata writes before collection-specific hooks can run.
	guardCollection := func(e *ModelEvent) error {
		if c, ok := e.Model.(*Collection); ok {
			ba := asBaseApp(e.App)
			// brand new collections have nothing to hide yet, so only
			// existing ones are checked against the instance scope
			if !c.IsNew() {
				if !ba.CollectionVisible(c) {
					return errors.New("collection is outside this instance scope")
				}
				old, err := e.App.FindCollectionByNameOrId(cast.ToString(c.LastSavedPK()))
				if err != nil {
					return err
				}
				if !ba.CollectionVisible(old) {
					return errors.New("collection is outside this instance scope")
				}
			}
		}
		return e.Next()
	}
	app.OnModelValidate().Bind(&hook.Handler[*ModelEvent]{Id: systemHookIdCollectionGuard, Func: guardCollection, Priority: -999999})
	app.OnModelCreate().Bind(&hook.Handler[*ModelEvent]{Id: systemHookIdCollectionGuard, Func: guardCollection, Priority: -999999})
	app.OnModelUpdate().Bind(&hook.Handler[*ModelEvent]{Func: guardCollection, Priority: -999999})
	// In allow mode a newly created collection joins this instance's scope,
	// so its table is created and it stays visible here.
	app.OnModelCreate().Bind(&hook.Handler[*ModelEvent]{Id: systemHookIdCollectionScopeJoin, Func: func(e *ModelEvent) error {
		if c, ok := e.Model.(*Collection); ok && !c.System && c.IsNew() {
			ba := asBaseApp(e.App)
			if ba != nil && ba.IsBootstrapped() && ba.HasTable("_instances") {
				scope, err := ba.InstanceScope()
				if err != nil {
					return err
				}
				if scope.Mode == "allow" && !slices.Contains(scope.Collections, c.Name) {
					scope.Collections = append(slices.Clone(scope.Collections), c.Name)
					if err := ba.writeInstanceScope(scope); err != nil {
						return err
					}
				}
			}
		}
		return e.Next()
	}, Priority: -999998})
	app.OnModelDelete().Bind(&hook.Handler[*ModelEvent]{Func: guardCollection, Priority: -999999})

	app.OnModelUpdate().BindFunc(func(e *ModelEvent) error {
		if settings, ok := e.Model.(*Settings); ok && app.IsBootstrapped() && app.HasTable("_fileConfig") {
			mode, err := app.FileMode()
			if err != nil {
				return err
			}
			if mode != "" && ((mode == "s3") != settings.S3.Enabled) {
				return errors.New("file mode cannot be switched without a file migration")
			}
			if mode == "s3" && settings.S3.NormalizedScope() != "all" {
				return errors.New("S3 mode requires all collections")
			}
		}
		return e.Next()
	})

	app.OnServe().BindFunc(func(e *ServeEvent) error {
		app.Cron().Add("__pbRemoteFileDeletes__", "* * * * *", func() {
			if err := app.RetryFileDeletes(); err != nil {
				app.Logger().Error("File deletion retry failed", "error", err)
			}
		})
		return e.Next()
	})

	deletePrefix := func(collection *Collection, prefix string) error {
		fs, err := app.NewFilesystemForCollection(collection)
		if err != nil {
			return err
		}
		defer fs.Close()

		failed := fs.DeletePrefix(prefix)
		if len(failed) > 0 {
			return errors.New("failed to delete the files at " + prefix)
		}

		return nil
	}

	resolveFilesManagerCollection := func(m Model) *Collection {
		switch v := m.(type) {
		case *Collection:
			return v
		case *Record:
			return v.Collection()
		case RecordProxy:
			if v.ProxyRecord() != nil {
				return v.ProxyRecord().Collection()
			}
		}
		return nil
	}

	maxFilesDeleteWorkers := cast.ToInt64(os.Getenv("PB_FILES_DELETE_MAX_WORKERS"))
	if maxFilesDeleteWorkers <= 0 {
		maxFilesDeleteWorkers = 2000 // the value is arbitrary chosen and may change in the future
	}

	deleteSem := semaphore.NewWeighted(maxFilesDeleteWorkers)

	// try to delete the storage files from deleted Collection, Records, etc. model
	app.OnModelAfterDeleteSuccess().Bind(&hook.Handler[*ModelEvent]{
		Id: "__pbFilesManagerDelete__",
		Func: func(e *ModelEvent) error {
			if m, ok := e.Model.(FilesManager); ok && m.BaseFilesPath() != "" && supportFiles(e.Model) {
				// ensure that there is a trailing slash so that the list iterator could start walking from the prefix dir
				// (https://github.com/pocketbase/pocketbase/discussions/5246#discussioncomment-10128955)
				prefix := strings.TrimRight(m.BaseFilesPath(), "/") + "/"

				// note: for now assume no context cancellation
				err := deleteSem.Acquire(context.Background(), 1)
				if err != nil {
					app.Logger().Error(
						"Failed to delete storage prefix (couldn't acquire a worker)",
						slog.String("prefix", prefix),
						slog.String("error", err.Error()),
					)
				} else {
					// note: resolved outside of the goroutine because e could be modified by the next hooks
					collection := resolveFilesManagerCollection(e.Model)

					// run in the background for "optimistic" delete to avoid blocking the delete transaction
					routine.FireAndForget(func() {
						defer deleteSem.Release(1)

						if err := deletePrefix(collection, prefix); err != nil {
							app.Logger().Error(
								"Failed to delete storage prefix (non critical error; usually could happen because of S3 api limits)",
								slog.String("prefix", prefix),
								slog.String("error", err.Error()),
							)
						}
					})
				}
			}

			return e.Next()
		},
		Priority: -99,
	})

	app.OnServe().Bind(&hook.Handler[*ServeEvent]{
		Id: "__pbCronStart__",
		Func: func(e *ServeEvent) error {
			app.Cron().Start()
			return e.Next()
		},
		Priority: 999,
	})

	app.OnBootstrapClear().Bind(&hook.Handler[*BootstrapEvent]{
		Id: "__pbCronStop__",
		Func: func(e *BootstrapEvent) error {
			app.Cron().Stop()
			return e.Next()
		},
		Priority: 999,
	})

	app.registerSettingsHooks()
	app.registerCollectionHooks()
	app.registerRecordHooks()
	app.registerSuperuserHooks()
	app.registerExternalAuthHooks()
	app.registerMFAHooks()
	app.registerOTPHooks()
	app.registerAuthOriginHooks()
	app.registerOAuth2CodeHooks()
	app.registerPasskeyHooks()
	app.registerNotifyWatcherHooks()
	app.registerCacheSyncHooks()
}

// getLoggerMinLevel returns the logger min level based on the
// app configurations (dev mode, settings, etc.).
//
// If not in dev mode - returns the level from the app settings.
//
// If the app is in dev mode it returns -9999 level allowing to print
// practically all logs to the terminal.
// In this case DB logs are still filtered but the checks for the min level are done
// in the BatchOptions.BeforeAddFunc instead of the slog.Handler.Enabled() method.
func getLoggerMinLevel(app App) slog.Level {
	var minLevel slog.Level

	if app.IsDev() {
		minLevel = -99999
	} else if app.Settings() != nil {
		minLevel = slog.Level(app.Settings().Logs.MinLevel)
	}

	return minLevel
}

// errLogWriteRetry rolls back a logs batch write that failed on one of its
// logs, so that it is written again with each log under a savepoint.
var errLogWriteRetry = errors.New("retry the logs write with savepoints")

func (app *BaseApp) initLogger() error {
	instanceID, err := app.InstanceID()
	if err != nil {
		return fmt.Errorf("initialize log instance: %w", err)
	}

	var stopped atomic.Bool

	duration := 3 * time.Second
	ticker := time.NewTicker(duration)

	done := make(chan struct{}, 1)

	writeLogs := func(logs []*logger.Log, withSavepoints bool) error {
		const savepoint = "pb_log_write"

		return app.AuxRunInTransaction(func(txApp App) error {
			tx := txApp.AuxNonconcurrentDB()

			// the logs can be inserted at once only if no one listens for the individual models
			bulk := !withSavepoints && !app.hasLogCreateHooks()
			var models []*Log
			if bulk {
				models = make([]*Log, 0, len(logs))
			}

			for _, l := range logs {
				// a new model per log, since the model hooks queued until the
				// transaction ends keep a reference to it
				model := &Log{InstanceID: instanceID}
				model.MarkAsNew()
				model.Id = GenerateDefaultRandomId()
				model.Level = int(l.Level)
				model.Message = l.Message
				model.Data = l.Data
				model.Created, _ = types.ParseDateTime(l.Time)

				if bulk {
					models = append(models, model)
					continue
				}

				if !withSavepoints {
					if err := txApp.AuxSave(model); err != nil {
						return errLogWriteRetry // roll back and retry with savepoints
					}
					continue
				}

				if _, err := tx.NewQuery("SAVEPOINT " + savepoint).Execute(); err != nil {
					return err // the transaction is unusable
				}

				if err := txApp.AuxSave(model); err != nil {
					log.Println("Failed to write log", model, err)

					if _, err := tx.NewQuery("ROLLBACK TO SAVEPOINT " + savepoint).Execute(); err != nil {
						return err
					}
				}

				if _, err := tx.NewQuery("RELEASE SAVEPOINT " + savepoint).Execute(); err != nil {
					return err
				}
			}

			if bulk {
				if err := insertLogs(txApp, models); err != nil {
					return errLogWriteRetry // roll back and retry with savepoints
				}
			}

			return nil
		})
	}

	runLogsWrite := func(logs []*logger.Log) {
		if !app.IsBootstrapped() || app.Settings().Logs.MaxDays == 0 {
			return
		}

		// write the accumulated logs
		//
		// A failed statement aborts a postgres transaction, so one bad log
		// would fail (and roll back) every other log of the batch. The batch
		// is written as is first (with a single INSERT if there are no custom
		// _logs model create hooks); only if an insert fails, it is written
		// again with each insert under a savepoint, skipping the bad logs.
		//
		// note: on such a retry the _logs model hooks of the first attempt
		// have already run (the after create error hooks with the
		// errLogWriteRetry error), and they run again for the second one.
		err := writeLogs(logs, false)
		if errors.Is(err, errLogWriteRetry) {
			err = writeLogs(logs, true)
		}
		if err != nil {
			log.Println("Failed to write logs", err)
		}
	}

	handler := logger.NewBatchHandler(logger.BatchOptions{
		Level:     getLoggerMinLevel(app),
		BatchSize: 200,
		BeforeAddFunc: func(ctx context.Context, log *logger.Log) bool {
			if app.IsDev() {
				printLog(log)

				// manually check the log level and skip if necessary
				if log.Level < slog.Level(app.Settings().Logs.MinLevel) {
					return false
				}
			}

			if !stopped.Load() {
				ticker.Reset(duration)
			}

			return app.Settings().Logs.MaxDays > 0
		},
		WriteFunc: func(ctx context.Context, logs []*logger.Log) error {
			// don't block and wait for the write transaction to complete
			// when we can't be sure if the logs write wasn't triggered while
			// inside another AUX db transaction (ticker or batch threshold reached)
			// which can block indefinitely and cause deadlock
			// (https://github.com/pocketbase/pocketbase/issues/7836)
			shouldBlock, _ := ctx.Value(logger.BlockKey).(bool)
			if shouldBlock {
				runLogsWrite(logs)
			} else {
				routine.FireAndForget(func() { runLogsWrite(logs) })
			}

			return nil
		},
	})

	routine.FireAndForget(func() {
		ctx := context.Background()

		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				handler.WriteAll(ctx)
			}
		}
	})

	app.logger = slog.New(handler)

	// attempt to write all queued logs before clearing the application bootstrap state
	app.OnBootstrapClear().Bind(&hook.Handler[*BootstrapEvent]{
		Id: "__pbAppLoggerFlushBeforeStop__",
		Func: func(e *BootstrapEvent) error {
			// extra precaution in case the hook was manually triggered while inside aux db transaction
			_, isTx := unwrapBuilder(e.App.AuxNonconcurrentDB()).(*dbx.Tx)
			ctx := context.WithValue(e.App.Context(), logger.BlockKey, !isTx)
			handler.WriteAll(ctx)

			stopped.Store(true)
			ticker.Stop()

			// don't block in case the hook is triggered more than once
			select {
			case done <- struct{}{}:
			default:
			}

			return e.Next()
		},
		Priority: -999,
	})

	// reload log handler level (if initialized)
	app.OnSettingsReload().Bind(&hook.Handler[*SettingsReloadEvent]{
		Id: "__pbAppLoggerOnSettingsReload__",
		Func: func(e *SettingsReloadEvent) error {
			err := e.Next()
			if err != nil {
				return err
			}

			if e.App.Logger() != nil {
				if h, ok := e.App.Logger().Handler().(*logger.BatchHandler); ok {
					h.SetLevel(getLoggerMinLevel(e.App))
				}
			}

			// try to clear old logs not matching the new settings
			createdBefore := types.NowDateTime().AddDate(0, 0, -1*e.App.Settings().Logs.MaxDays)
			expr := dbx.NewExp("[[created]] <= {:date} OR [[level]] < {:level}", dbx.Params{
				"date":  createdBefore.String(),
				"level": e.App.Settings().Logs.MinLevel,
			})
			_, err = e.App.AuxNonconcurrentDB().Delete((&Log{}).TableName(), dbx.And(LogInstanceScope(e.App), expr)).Execute()
			if err != nil {
				e.App.Logger().Debug("Failed to cleanup old logs", "error", err)
			}

			// no logs are allowed -> try to reclaim preserved disk space after the previous delete operation
			if e.App.Settings().Logs.MaxDays == 0 {
				err = e.App.AuxVacuum()
				if err != nil {
					e.App.Logger().Debug("Failed to VACUUM aux database", "error", err)
				}
			}

			return nil
		},
		Priority: -999,
	})

	// cleanup old logs
	app.Cron().Add("__pbLogsCleanup__", "0 */6 * * *", func() {
		deleteErr := app.DeleteOldLogs(time.Now().AddDate(0, 0, -1*app.Settings().Logs.MaxDays))
		if deleteErr != nil {
			app.Logger().Warn("Failed to delete old logs", "error", deleteErr)
		}
	})

	return nil
}
