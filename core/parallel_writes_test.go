package core_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
)

// runParallel executes fn n times in parallel and returns the errors by index.
func runParallel(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = fn(i)
		}()
	}
	close(start)
	wg.Wait()

	return errs
}

func failOnErrors(t *testing.T, errs []error) {
	t.Helper()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("[%d] %v", i, err)
		}
	}
}

func saveTestCollection(t *testing.T, app core.App, name string, fields ...core.Field) *core.Collection {
	t.Helper()
	c := core.NewBaseCollection(name)
	c.Fields.Add(fields...)
	if err := app.Save(c); err != nil {
		t.Fatal(err)
	}
	return c
}

func saveTestRecord(t *testing.T, app core.App, c *core.Collection, data map[string]any) *core.Record {
	t.Helper()
	r := core.NewRecord(c)
	r.Load(data)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTransactionsRunInParallel(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	c := saveTestCollection(t, app, "parallel_tx", &core.TextField{Name: "title"})

	// each transaction ends only after the other one has also written its record
	const total = 2
	var ready sync.WaitGroup
	ready.Add(total)
	failOnErrors(t, runParallel(total, func(i int) error {
		return app.RunInTransaction(func(txApp core.App) error {
			err := txApp.Save(core.NewRecord(c))
			ready.Done()
			if err != nil {
				return err
			}

			all := make(chan struct{})
			go func() { ready.Wait(); close(all) }()
			select {
			case <-all:
				return nil
			case <-time.After(10 * time.Second):
				return fmt.Errorf("the transactions are not running in parallel")
			}
		})
	}))
}

func TestLockForUpdate(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	c := saveTestCollection(t, app, "counters", &core.NumberField{Name: "total"})
	record := saveTestRecord(t, app, c, nil)

	const total = 40
	failOnErrors(t, runParallel(total, func(i int) error {
		return app.RunInTransaction(func(txApp core.App) error {
			r, err := txApp.FindRecordById(c, record.Id, core.LockForUpdate)
			if err != nil {
				return err
			}
			r.Set("total", r.GetInt("total")+1)
			return txApp.Save(r)
		})
	}))

	fresh, err := app.FindRecordById(c, record.Id)
	if err != nil {
		t.Fatal(err)
	}
	if v := fresh.GetInt("total"); v != total {
		t.Fatalf("Expected total %d, got %d", total, v)
	}
}

func TestParallelCollectionWrites(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	deleted := make([]*core.Collection, 8)
	for i := range deleted {
		deleted[i] = saveTestCollection(t, app, fmt.Sprintf("parallel_del_%d", i))
	}

	const total = 24
	failOnErrors(t, runParallel(total, func(i int) error {
		if i < len(deleted) {
			return app.Delete(deleted[i])
		}
		return app.Save(core.NewBaseCollection(fmt.Sprintf("parallel_new_%d", i)))
	}))

	// the cache must contain the changes of all of the writes
	for i := range total {
		if i < len(deleted) {
			if _, err := app.FindCachedCollectionByNameOrId(deleted[i].Name); err == nil {
				t.Errorf("Expected %q to be removed from the cache", deleted[i].Name)
			}
			continue
		}
		name := fmt.Sprintf("parallel_new_%d", i)
		if _, err := app.FindCachedCollectionByNameOrId(name); err != nil {
			t.Errorf("Expected %q to be cached: %v", name, err)
		}
	}
}

func TestParallelCascadeDeleteSharedRelation(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	target := saveTestCollection(t, app, "cascade_targets")
	refs := saveTestCollection(t, app, "cascade_refs", &core.RelationField{Name: "rels", CollectionId: target.Id, MaxSelect: 100})

	const total = 20
	records := make([]*core.Record, total+1)
	ids := make([]string, total+1)
	for i := range records {
		records[i] = saveTestRecord(t, app, target, nil)
		ids[i] = records[i].Id
	}
	ref := saveTestRecord(t, app, refs, map[string]any{"rels": ids})

	failOnErrors(t, runParallel(total, func(i int) error { return app.Delete(records[i]) }))

	fresh, err := app.FindRecordById(refs, ref.Id)
	if err != nil {
		t.Fatal(err)
	}
	if v := fresh.GetStringSlice("rels"); !slices.Equal(v, ids[total:]) {
		t.Fatalf("Expected only %v to remain, got %v", ids[total:], v)
	}
}

func TestParallelSuperusersDelete(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	superusers, err := app.FindAllRecords(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	if len(superusers) < 2 {
		t.Fatalf("Expected at least 2 superusers, got %d", len(superusers))
	}

	var failed int
	for _, err := range runParallel(len(superusers), func(i int) error { return app.Delete(superusers[i]) }) {
		if err != nil {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("Expected exactly 1 failed delete, got %d", failed)
	}

	total, err := app.CountRecords(core.CollectionNameSuperusers)
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 {
		t.Fatalf("Expected 1 remaining superuser, got %d", total)
	}
}

// The other processes read the events with a cursor over their sequence, aka.
// an event that is committed after one with a greater number will be lost.
//
// note: not parallel because it changes the global sync intervals
func TestRealtimeBusParallelWriters(t *testing.T) {
	oldSync, oldBus := core.CacheSyncInterval, core.RealtimeBusInterval
	core.CacheSyncInterval, core.RealtimeBusInterval = 40*time.Millisecond, 2*time.Millisecond
	t.Cleanup(func() { core.CacheSyncInterval, core.RealtimeBusInterval = oldSync, oldBus })

	cfg := tests.NewDatabaseConfig(t)
	cfg.RealtimeBus = true
	newApp := func(cfg core.BaseAppConfig) *core.BaseApp {
		app := core.NewBaseApp(cfg)
		if err := app.Bootstrap(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = app.ClearBootstrap() })
		return app
	}
	a := newApp(cfg)
	cfg.DataDir = t.TempDir()
	b := newApp(cfg)

	c := saveTestCollection(t, a, "bus_posts", &core.TextField{Name: "title"})
	eventually(t, "B sees the collection", func() bool {
		_, err := b.FindCachedCollectionByNameOrId(c.Id)
		return err == nil
	})

	var mu sync.Mutex
	received := map[string]int{}
	b.Store().Set(core.StoreKeyRealtimeDispatcher, core.RealtimeDispatcherFunc(
		func(_ core.App, _, recordId, _ string) {
			mu.Lock()
			defer mu.Unlock()
			received[recordId]++
		},
	))

	const writers, perWriter = 16, 25
	created := make([][]string, writers)
	failOnErrors(t, runParallel(writers, func(i int) error {
		for j := range perWriter {
			err := a.RunInTransaction(func(txApp core.App) error {
				for range 1 + (i+j)%3 {
					r := core.NewRecord(c)
					if err := txApp.Save(r); err != nil {
						return err
					}
					created[i] = append(created[i], r.Id)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	}))

	ids := slices.Concat(created...)
	eventually(t, "B receives all events", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(received) == len(ids)
	})

	mu.Lock()
	defer mu.Unlock()
	for _, id := range ids {
		if received[id] != 1 {
			t.Fatalf("Expected record %q to be received once, got %d", id, received[id])
		}
	}
}

func TestFindRecordsByIdsSpecialValues(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	queries := captureQueries(app)

	records, err := app.FindRecordsByIds("demo2", nil)
	if err != nil || records == nil || len(records) != 0 {
		t.Fatalf("Expected empty non-nil slice, got %v (%v)", records, err)
	}
	if total := len(queries()); total != 0 {
		t.Fatalf("Expected no queries for empty ids, got %d", total)
	}

	records, err = app.FindRecordsByIds("demo2", []string{
		"", `"`, `\`, `a","b`, `{}`, "NULL", "'", ",", " ", "llvuca81nly1qls",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Id != "llvuca81nly1qls" {
		t.Fatalf("Expected only llvuca81nly1qls, got %v", records)
	}
	if all := queries(); len(all) != 1 || strings.Contains(all[0], " IN (") {
		t.Fatalf("Expected a single ANY query, got %v", all)
	}
}
