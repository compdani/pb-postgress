package core_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
	"github.com/compdani/pb-postgress/tools/logger"
)

func TestInstanceIDFollowsConfigFile(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	first, err := app.InstanceID()
	if err != nil || first == "" {
		t.Fatalf("Expected instance id, got %q (%v)", first, err)
	}

	raw, err := json.Marshal(core.DatabaseConfig{InstanceID: "changed", DSN: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.DataDir(), "db.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}

	if id, err := app.InstanceID(); err != nil || id != "changed" {
		t.Fatalf("Expected the changed id, got %q (%v)", id, err)
	}
}

func TestFileStorageCache(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	var remoteCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteCalls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	usesRemote := func(app core.App) bool {
		t.Helper()
		fsys, err := app.NewFilesystem()
		if err != nil {
			t.Fatal(err)
		}
		defer fsys.Close()
		before := remoteCalls.Load()
		_, _ = fsys.Exists("a/b/c.txt")
		return remoteCalls.Load() != before
	}

	host := core.FileHost{InstanceID: "other", URL: server.URL, Mode: "full"}

	// warm up the cache
	if usesRemote(app) {
		t.Fatal("Expected local filesystem")
	}

	queries := 0
	db := app.ConcurrentDB().(*dbx.DB)
	db.QueryLogFunc = func(_ context.Context, _ time.Duration, query string, _ *sql.Rows, _ error) {
		if strings.Contains(query, "_file") {
			queries++
		}
	}
	if usesRemote(app) || queries != 0 {
		t.Fatalf("Expected cached local filesystem, got %d queries", queries)
	}
	db.QueryLogFunc = nil

	// rolled back change
	rollback := errors.New("rollback")
	err := app.RunInTransaction(func(txApp core.App) error {
		if err := core.AsBaseApp(txApp).SetFileHost(host); err != nil {
			t.Fatal(err)
		}
		if !usesRemote(txApp) {
			t.Fatal("Expected the transaction to see its own change")
		}
		if usesRemote(app) {
			t.Fatal("Expected the uncommitted change to not be visible outside of the transaction")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if usesRemote(app) {
		t.Fatal("Expected local filesystem after rollback")
	}

	// committed change
	if err := app.SetFileHost(host); err != nil {
		t.Fatal(err)
	}
	if !usesRemote(app) {
		t.Fatal("Expected remote filesystem immediately after the change")
	}

	// change made by another instance
	if _, err := app.DB().NewQuery("DELETE FROM {{_fileHosts}}").Execute(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if usesRemote(app) {
		t.Fatal("Expected the cached host to expire")
	}
}

func TestLoggerBulkInsert(t *testing.T) {
	t.Parallel()

	// note: not a TestApp because it registers its own model hooks
	app := core.NewBaseApp(tests.NewDatabaseConfig(t))
	defer app.ClearBootstrap()
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	app.Settings().Logs.MaxDays = 1

	if app.AuxNonconcurrentDB().(*dbx.DB).DB() == app.NonconcurrentDB().(*dbx.DB).DB() {
		t.Fatal("Expected the aux writes to not share the nonconcurrent pool")
	}

	var inserts, inserted int64
	app.AuxNonconcurrentDB().(*dbx.DB).ExecLogFunc = func(_ context.Context, _ time.Duration, query string, res sql.Result, err error) {
		if err == nil && strings.HasPrefix(query, `INSERT INTO "_logs"`) {
			n, _ := res.RowsAffected()
			inserts++
			inserted += n
		}
	}

	write := func() {
		t.Helper()
		inserts, inserted = 0, 0
		app.Logger().Error("first", "nested", map[string]any{"nul": "a\x00b"})
		app.Logger().Warn("bad \xad utf8")
		app.Logger().Error("no data")
		ctx := context.WithValue(context.Background(), logger.BlockKey, true)
		if err := app.Logger().Handler().(*logger.BatchHandler).WriteAll(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// a main transaction is active
	err := app.RunInTransaction(func(txApp core.App) error {
		write()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if inserts != 1 || inserted != 3 {
		t.Fatalf("Expected 1 insert with 3 logs, got %d with %d", inserts, inserted)
	}

	var logs []*core.Log
	if err := app.LogQuery().OrderBy("message").All(&logs); err != nil {
		t.Fatal(err)
	}
	if len(logs) != 3 || logs[0].Message != "bad \uFFFD utf8" || logs[0].Level != 4 || logs[0].Created.IsZero() {
		t.Fatalf("Unexpected logs %v", logs)
	}
	if nested, _ := logs[1].Data["nested"].(map[string]any); nested["nul"] != "a\uFFFDb" {
		t.Fatalf("Unexpected log data %v", logs[1].Data)
	}

	// hooks for other models are ignored
	app.OnModelCreate("other").BindFunc(func(e *core.ModelEvent) error { return e.Next() })
	if write(); inserts != 1 {
		t.Fatalf("Expected 1 insert, got %d", inserts)
	}

	// each log hook must be triggered
	calls := 0
	app.OnModelAfterCreateSuccess(core.LogsTableName).BindFunc(func(e *core.ModelEvent) error {
		calls++
		return e.Next()
	})
	if write(); inserts != 3 || calls != 3 {
		t.Fatalf("Expected 3 inserts and hook calls, got %d and %d", inserts, calls)
	}
}

func TestRecordUpdateMissing(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	collection := core.NewBaseCollection("test_missing")
	collection.Fields.Add(&core.TextField{Name: "title"})
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(collection)
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}

	if _, err := app.DB().Delete("test_missing", nil).Execute(); err != nil {
		t.Fatal(err)
	}

	record.Set("title", "changed")
	if err := app.Save(record); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Expected sql.ErrNoRows, got %v", err)
	}
}

func TestRelationFieldValidateUnchanged(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	demo1, err := app.FindCollectionByNameOrId("demo1")
	if err != nil {
		t.Fatal(err)
	}
	collection := core.NewBaseCollection("test_rel")
	collection.Fields.Add(&core.RelationField{Name: "rel", CollectionId: demo1.Id, MaxSelect: 5})
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(collection)
	record.Set("rel", []string{"missing"})
	if err := app.SaveNoValidate(record); err != nil {
		t.Fatal(err)
	}
	record, err = app.FindRecordById(collection, record.Id)
	if err != nil {
		t.Fatal(err)
	}

	if err := app.Validate(record); err != nil {
		t.Fatalf("Expected the unchanged relation to be skipped, got %v", err)
	}
	record.Set("rel+", "84nmscqy84lsi1t")
	if err := app.Validate(record); err != nil {
		t.Fatalf("Expected the existing new relation to be valid, got %v", err)
	}
	record.Set("rel+", "missing2")
	if err := app.Validate(record); err == nil {
		t.Fatal("Expected the missing new relation to be invalid")
	}
}

func TestAuthRecordIdCheckWithUncommittedCollection(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	newRecord := func(c *core.Collection) *core.Record {
		record := core.NewRecord(c)
		record.Id = "duplicatedid123"
		record.SetEmail(c.Name + "@example.com")
		record.SetPassword("1234567890")
		return record
	}

	err := app.RunInTransaction(func(txApp core.App) error {
		a, b := core.NewAuthCollection("test_auth_a"), core.NewAuthCollection("test_auth_b")
		if err := errors.Join(txApp.Save(a), txApp.Save(b)); err != nil {
			t.Fatal(err)
		}
		if err := txApp.Save(newRecord(a)); err != nil {
			t.Fatal(err)
		}
		if err := txApp.Save(newRecord(b)); err == nil {
			t.Fatal("Expected duplicated auth id error")
		}

		// a deleted collection must not abort the transaction
		if err := txApp.Delete(a); err != nil {
			t.Fatal(err)
		}
		return txApp.Save(newRecord(b))
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecordReplaceModifiersPassword(t *testing.T) {
	t.Parallel()

	collection := core.NewAuthCollection("test")
	// the hashing will take ages if performed
	collection.Fields.GetByName(core.FieldNamePassword).(*core.PasswordField).Cost = 31

	result := core.NewRecord(collection).ReplaceModifiers(map[string]any{"password": 12345678, "other": 1})
	if result["password"] != "12345678" || result["other"] != 1 {
		t.Fatalf("Unexpected result %v", result)
	}
}
