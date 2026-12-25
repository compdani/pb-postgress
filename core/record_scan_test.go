package core_test

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
)

// newSingleConnApp returns an app whose reads share a single connection
// so that its prepared statements could be inspected.
func newSingleConnApp(t *testing.T) *tests.TestApp {
	t.Helper()

	app, err := tests.NewTestApp(t)
	if err != nil {
		t.Fatal(err)
	}

	db := app.ConcurrentDB().(*dbx.DB).DB()
	db.SetMaxIdleConns(1)
	db.SetMaxOpenConns(1)

	return app
}

func preparedStatements(t *testing.T, app core.App) string {
	t.Helper()

	var result []string
	err := app.ConcurrentDB().NewQuery("SELECT statement FROM pg_prepared_statements").Column(&result)
	if err != nil {
		t.Fatal(err)
	}

	return strings.Join(result, "\n")
}

func mustExecute(t *testing.T, app core.App, query string) {
	t.Helper()

	if _, err := app.NonconcurrentDB().NewQuery(query).Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestRecordStatementsCache(t *testing.T) {
	t.Parallel()

	app := newSingleConnApp(t)
	defer app.Cleanup()

	record, err := app.FindFirstRecordByFilter("demo2", "")
	if err != nil {
		t.Fatal(err)
	}

	for i := range 20 {
		if i == 1 {
			if v := preparedStatements(t, app); v != "" {
				t.Fatalf("Expected rarely used queries to not be prepared, got\n%s", v)
			}
		}
		if _, err := app.FindRecordById("demo2", record.Id); err != nil {
			t.Fatal(err)
		}
		if _, err := app.FindRecordById("demo2", "missing"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("Expected sql.ErrNoRows, got %v", err)
		}
		if _, err := app.FindAllRecords("demo2"); err != nil {
			t.Fatal(err)
		}
		if _, err := app.FindRecordsByFilter("demo2", "title != 'a'", "", 10, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := app.FindRecordsByIds("demo2", []string{record.Id}); err != nil {
			t.Fatal(err)
		}
		if _, err := app.FindAllRecords("view1"); err != nil {
			t.Fatal(err)
		}
		// the filter could depend on more than the record id
		_, err := app.FindRecordById("demo2", record.Id, func(q *dbx.SelectQuery) error {
			q.AndWhere(dbx.NewExp("EXISTS (SELECT 1 FROM demo1 WHERE id != {:v})", dbx.Params{"v": "x"}))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	expected := []string{
		`SELECT "demo2".* FROM "demo2"`,
		`SELECT "demo2".* FROM "demo2" WHERE "demo2"."id"=$1 LIMIT 1`,
	}
	statements := strings.Split(preparedStatements(t, app), "\n")
	if len(statements) != len(expected) {
		t.Fatalf("Expected only\n%v\ngot\n%v", expected, statements)
	}
	for _, v := range expected {
		if !strings.Contains(strings.Join(statements, "\n")+"\n", v+"\n") {
			t.Fatalf("Missing %q in\n%v", v, statements)
		}
	}
}

func TestRecordStatementsCacheAfterSchemaChange(t *testing.T) {
	t.Parallel()

	app := newSingleConnApp(t)
	defer app.Cleanup()

	record, err := app.FindFirstRecordByFilter("demo2", "")
	if err != nil {
		t.Fatal(err)
	}

	find := func() {
		t.Helper()
		for range 20 {
			r, err := app.FindRecordById("demo2", record.Id)
			if err != nil {
				t.Fatal(err)
			}
			if r.GetString("title") != record.GetString("title") {
				t.Fatalf("Expected title %q, got %q", record.GetString("title"), r.GetString("title"))
			}
			if _, err := app.FindAllRecords("demo2"); err != nil {
				t.Fatal(err)
			}
		}
		if v := preparedStatements(t, app); !strings.Contains(v, `"demo2"."id"=$1`) {
			t.Fatalf("Expected the query to be cached, got\n%s", v)
		}
	}

	find()

	// each of these fails with "cached plan must not change result type" for the old statements
	for _, query := range []string{
		"ALTER TABLE demo2 ADD COLUMN test_extra TEXT",
		"ALTER TABLE demo2 ALTER COLUMN test_extra TYPE JSONB USING NULL",
		"ALTER TABLE demo2 DROP COLUMN test_extra",
		// the type of the id parameter is no longer the same
		"ALTER TABLE demo2 ALTER COLUMN id TYPE TEXT",
	} {
		mustExecute(t, app, query)
		find()
	}

	// a regular collection change
	collection, err := app.FindCollectionByNameOrId("demo2")
	if err != nil {
		t.Fatal(err)
	}
	collection.Fields.Add(&core.TextField{Name: "test_new"})
	if err := app.Save(collection); err != nil {
		t.Fatal(err)
	}
	find()

	// a stale statement must not be used in a transaction because it will abort it
	mustExecute(t, app, "ALTER TABLE demo2 ADD COLUMN test_extra TEXT")
	err = app.RunInTransaction(func(txApp core.App) error {
		for range 20 {
			if _, err := txApp.FindRecordById("demo2", record.Id); err != nil {
				return err
			}
			if _, err := txApp.DB().NewQuery("ALTER TABLE demo2 DROP COLUMN IF EXISTS test_extra").Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecordStatementsCacheWithPooler(t *testing.T) {
	t.Parallel()

	app := newSingleConnApp(t)
	defer app.Cleanup()

	record, err := app.FindFirstRecordByFilter("demo2", "")
	if err != nil {
		t.Fatal(err)
	}

	for i := range 40 {
		if i == 20 {
			// simulate the replacement of the server connection
			if preparedStatements(t, app) == "" {
				t.Fatal("Expected the query to be cached")
			}
			if _, err := app.ConcurrentDB().NewQuery("DEALLOCATE ALL").Execute(); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := app.FindRecordById("demo2", record.Id); err != nil {
			t.Fatalf("(%d) %v", i, err)
		}
	}

	if v := preparedStatements(t, app); v != "" {
		t.Fatalf("Expected the cache to be disabled, got\n%s", v)
	}
}

func TestRecordQueryScan(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	collections, err := app.FindAllCollections()
	if err != nil {
		t.Fatal(err)
	}

	check := func(app core.App) {
		var total int
		for _, c := range collections {
			rows := []dbx.NullStringMap{}
			if err := app.ConcurrentDB().Select("*").From(c.Name).OrderBy("id").All(&rows); err != nil {
				t.Fatal(err)
			}

			records := []*core.Record{}
			if err := app.RecordQuery(c).OrderBy("id").All(&records); err != nil {
				t.Fatal(err)
			}
			if records == nil || len(records) != len(rows) {
				t.Fatalf("[%s] expected %d records, got %d", c.Name, len(rows), len(records))
			}

			for i, r := range records {
				total++
				if r.IsNew() || r.Id == "" || r.Id != rows[i]["id"].String || r.LastSavedPK() != r.Id {
					t.Fatalf("[%s] invalid record state %v", c.Name, r)
				}
				for _, f := range c.Fields {
					var raw any
					if v := rows[i][f.GetName()]; v.Valid {
						raw = v.String
					}
					expected, _ := f.PrepareValue(core.NewRecord(c), raw)
					if v := r.GetRaw(f.GetName()); !reflect.DeepEqual(v, expected) {
						t.Fatalf("[%s.%s] expected %#v, got %#v", c.Name, f.GetName(), expected, v)
					}
				}
			}
		}
		if total == 0 {
			t.Fatal("Expected at least one record")
		}

		// missing, reordered, extra and duplicated columns
		record := &core.Record{}
		err := app.RecordQuery("demo2").
			Select("('extra') as extra", "('first') as title", "id", "('last') as title").
			Limit(1).
			One(record)
		if err != nil {
			t.Fatal(err)
		}
		if record.Id == "" || record.GetString("title") != "last" || record.GetRaw("active") != false || record.Get("extra") != nil {
			t.Fatalf("Unexpected record %v", record.FieldsData())
		}

		// query and rows errors
		// (from a separate pool because they will abort the transaction)
		if !app.IsTransactional() {
			var records []*core.Record
			err = app.RecordQuery("demo2").
				Select("id", "(1/(row_number() OVER (ORDER BY id) - 3))::text as title").
				All(&records)
			if err == nil || !strings.Contains(err.Error(), "division by zero") {
				t.Fatalf("Expected division by zero error, got %v", err)
			}
		}
	}

	check(app)

	err = app.RunInTransaction(func(txApp core.App) error {
		check(txApp)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecordConcurrentUse(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	record, err := app.FindFirstRecordByFilter("demo2", "")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				record.SetRaw("custom", 1)
				record.Hide("title")
				record.PublicExport()
				record.Clone()
				record.Unhide("title")
				record.GetRaw("custom")
			}
		})
	}
	wg.Wait()

	if v := record.GetRaw("custom"); v != 1 {
		t.Fatalf("Expected 1, got %v", v)
	}
}

// overrides the value of another field
type testForeignGetterField struct {
	core.TextField
}

func (f *testForeignGetterField) FindGetter(key string) core.GetterFunc {
	if key == "title" {
		return func(*core.Record) any { return "overridden" }
	}
	return nil
}

func TestRecordForeignFieldGetter(t *testing.T) {
	t.Parallel()

	c := core.NewBaseCollection("test")
	c.Fields.Add(&core.TextField{Name: "title"})

	record := core.NewRecord(c)
	record.Set("title", "abc")
	if v := record.PublicExport()["title"]; v != "abc" {
		t.Fatalf("Expected the raw value, got %v", v)
	}

	c.Fields = append(c.Fields, &testForeignGetterField{core.TextField{Name: "other"}})
	for name, v := range map[string]any{
		"Get":          record.Get("title"),
		"PublicExport": record.PublicExport()["title"],
		"FieldsData":   record.FieldsData()["title"],
	} {
		if v != "overridden" {
			t.Fatalf("[%s] expected the getter value, got %v", name, v)
		}
	}
}

func TestFindCachedCollectionIndex(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	find := func(nameOrId string, expected *core.Collection) {
		t.Helper()
		c, err := app.FindCachedCollectionByNameOrId(nameOrId)
		if expected == nil {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("[%s] expected sql.ErrNoRows, got %v (%v)", nameOrId, c, err)
			}
			return
		}
		if err != nil || c != expected {
			t.Fatalf("[%s] expected %v, got %v (%v)", nameOrId, expected.Name, c, err)
		}
	}

	a, b := core.NewBaseCollection("Test_a"), core.NewBaseCollection("test_b")
	app.Store().Set(core.StoreKeyCachedCollections, []*core.Collection{a, b})
	find("test_A", a)
	find(a.Id, a)
	find(b.Id, b)
	find("demo1", nil)
	find("", nil)

	// changed in place
	a.Name = "test_c"
	find("test_a", nil)
	find("test_c", a)

	// replaced slice
	app.Store().Set(core.StoreKeyCachedCollections, []*core.Collection{b})
	find(a.Id, nil)
	find("TEST_B", b)
}
