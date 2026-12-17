package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
)

// PgBase specific App.WithContext checks (see also TestBaseAppWithContext).

func TestWithContextCancelledOperations(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	ctxApp := app.WithContext(cancelledCtx)

	if _, err := ctxApp.FindRecordById("demo1", "84nmscqy84lsi1t"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Expected find to fail with context.Canceled, got %v", err)
	}

	record, err := app.FindRecordById("demo1", "84nmscqy84lsi1t")
	if err != nil {
		t.Fatalf("Expected the original app to be unaffected, got %v", err)
	}

	record.Set("text", "changed")
	if err := ctxApp.SaveNoValidate(record); err == nil {
		t.Fatal("Expected save with cancelled context to fail")
	}

	txCalled := false
	err = ctxApp.RunInTransaction(func(txApp core.App) error {
		txCalled = true
		return nil
	})
	if err == nil || txCalled {
		t.Fatalf("Expected transaction with cancelled context to fail before running fn, got err %v (called %v)", err, txCalled)
	}

	fresh, err := app.FindRecordById("demo1", "84nmscqy84lsi1t")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.GetString("text") == "changed" {
		t.Fatal("Expected the record to remain unchanged")
	}
}

func TestWithContextTransactionReuse(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	err := app.WithContext(context.Background()).RunInTransaction(func(txApp core.App) error {
		if !txApp.IsTransactional() {
			t.Fatal("Expected transactional app")
		}

		ctxTxApp := txApp.WithContext(context.Background())

		// a nested RunInTransaction must join the same transaction
		// even when the tx app is context wrapped
		innerCalled := false
		if err := ctxTxApp.RunInTransaction(func(innerApp core.App) error {
			innerCalled = true
			if innerApp != ctxTxApp {
				t.Fatal("Expected the nested transaction to reuse the wrapped tx app")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !innerCalled {
			t.Fatal("Expected the nested transaction fn to be called")
		}

		// a failing view DDL must not abort the PostgreSQL transaction
		// (SaveView detects the wrapped tx and isolates it in a savepoint)
		if err := ctxTxApp.SaveView("pb_ctx_invalid_view", "SELECT missing_column FROM missing_table"); err == nil {
			t.Fatal("Expected invalid view to fail")
		}

		if _, err := ctxTxApp.FindRecordById("demo1", "84nmscqy84lsi1t"); err != nil {
			t.Fatalf("Expected the transaction to remain usable after the failed view, got %v", err)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWithContextOptionalPostgres(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	ctxApp, ok := app.WithContext(context.Background()).(*core.BaseApp)
	if !ok {
		t.Fatal("Expected *core.BaseApp")
	}

	if ctxApp.HasPostgres() != app.HasPostgres() {
		t.Fatalf("Expected HasPostgres %v, got %v", app.HasPostgres(), ctxApp.HasPostgres())
	}

	if !app.HasPostgres() && ctxApp.PostgresConcurrentDB() != nil {
		t.Fatal("Expected nil PostgreSQL builder for a disabled connection")
	}
}

func TestWithContextPortableBackup(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	ctxApp := app.WithContext(context.Background())

	if err := ctxApp.CreateBackup("ctx.zip"); err != nil {
		t.Fatalf("Expected the backup to be created, got %v", err)
	}

	if err := ctxApp.RestoreBackup("ctx.zip"); err != nil {
		t.Fatalf("Expected the backup to be restored, got %v", err)
	}

	if _, err := app.FindRecordById("demo1", "84nmscqy84lsi1t"); err != nil {
		t.Fatalf("Expected the restored data to be readable from the original app, got %v", err)
	}
}
