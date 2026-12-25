package core_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
	"github.com/compdani/pb-postgress/tools/list"
)

func TestExpandRecords(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	scenarios := []struct {
		testName                  string
		collectionIdOrName        string
		recordIds                 []string
		expands                   []string
		fetchFunc                 core.ExpandFetchFunc
		expectNonemptyExpandProps int
		expectExpandFailures      int
	}{
		{
			"empty records",
			"",
			[]string{},
			[]string{"self_rel_one", "self_rel_many.self_rel_one"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			0,
		},
		{
			"empty expand",
			"demo4",
			[]string{"i9naidtvr6qsgb4", "qzaqccwrmva4o1n"},
			[]string{},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			0,
		},
		{
			"fetchFunc with error",
			"demo4",
			[]string{"i9naidtvr6qsgb4", "qzaqccwrmva4o1n"},
			[]string{"self_rel_one", "self_rel_many.self_rel_one"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return nil, errors.New("test error")
			},
			0,
			2,
		},
		{
			"missing relation field",
			"demo4",
			[]string{"i9naidtvr6qsgb4", "qzaqccwrmva4o1n"},
			[]string{"missing"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			1,
		},
		{
			"existing, but non-relation type field",
			"demo4",
			[]string{"i9naidtvr6qsgb4", "qzaqccwrmva4o1n"},
			[]string{"title"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			1,
		},
		{
			"invalid/missing second level expand",
			"demo4",
			[]string{"i9naidtvr6qsgb4", "qzaqccwrmva4o1n"},
			[]string{"rel_one_no_cascade.title"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			1,
		},
		{
			"with nil fetchfunc",
			"users",
			[]string{
				"bgs820n361vj1qd",
				"4q1xlclmfloku33",
				"oap640cot4yru2s", // no rels
			},
			[]string{"rel"},
			nil,
			2,
			0,
		},
		{
			"expand normalizations",
			"demo4",
			[]string{"i9naidtvr6qsgb4", "qzaqccwrmva4o1n"},
			[]string{
				"self_rel_one", "self_rel_many.self_rel_many.rel_one_no_cascade",
				"self_rel_many.self_rel_one.self_rel_many.self_rel_one.rel_one_no_cascade",
				"self_rel_many", "self_rel_many.",
				"  self_rel_many  ", "",
			},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			9,
			0,
		},
		{
			"single expand",
			"users",
			[]string{
				"bgs820n361vj1qd",
				"4q1xlclmfloku33",
				"oap640cot4yru2s", // no rels
			},
			[]string{"rel"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			2,
			0,
		},
		{
			"with nil fetchfunc",
			"users",
			[]string{
				"bgs820n361vj1qd",
				"4q1xlclmfloku33",
				"oap640cot4yru2s", // no rels
			},
			[]string{"rel"},
			nil,
			2,
			0,
		},
		{
			"maxExpandDepth reached",
			"demo4",
			[]string{"qzaqccwrmva4o1n"},
			[]string{"self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			6,
			0,
		},
		{
			"simple back single relation field expand (deprecated syntax)",
			"demo3",
			[]string{"lcl9d87w22ml6jy"},
			[]string{"demo4(rel_one_no_cascade_required)"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			1,
			0,
		},
		{
			"simple back expand via single relation field",
			"demo3",
			[]string{"lcl9d87w22ml6jy"},
			[]string{"demo4_via_rel_one_no_cascade_required"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			1,
			0,
		},
		{
			"nested back expand via single relation field",
			"demo3",
			[]string{"lcl9d87w22ml6jy"},
			[]string{
				"demo4_via_rel_one_no_cascade_required.self_rel_many.self_rel_many.self_rel_one",
			},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			5,
			0,
		},
		{
			"nested back expand via multiple relation field",
			"demo3",
			[]string{"lcl9d87w22ml6jy"},
			[]string{
				"demo4_via_rel_many_no_cascade_required.self_rel_many.rel_many_no_cascade_required.demo4_via_rel_many_no_cascade_required",
			},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			7,
			0,
		},
		{
			"expand multiple relations sharing a common path",
			"demo4",
			[]string{"qzaqccwrmva4o1n"},
			[]string{
				"rel_one_no_cascade",
				"rel_many_no_cascade",
				"self_rel_many.self_rel_one.rel_many_cascade",
				"self_rel_many.self_rel_one.rel_many_no_cascade_required",
			},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			5,
			0,
		},
	}

	for _, s := range scenarios {
		t.Run(s.testName, func(t *testing.T) {
			ids := list.ToUniqueStringSlice(s.recordIds)
			records, _ := app.FindRecordsByIds(s.collectionIdOrName, ids)
			failed := app.ExpandRecords(records, s.expands, s.fetchFunc)

			if len(failed) != s.expectExpandFailures {
				t.Errorf("Expected %d failures, got %d\n%v", s.expectExpandFailures, len(failed), failed)
			}

			encoded, _ := json.Marshal(records)
			encodedStr := string(encoded)
			totalExpandProps := strings.Count(encodedStr, `"`+core.FieldNameExpand+`":`)
			totalEmptyExpands := strings.Count(encodedStr, `"`+core.FieldNameExpand+`":{}`)
			totalNonemptyExpands := totalExpandProps - totalEmptyExpands

			if s.expectNonemptyExpandProps != totalNonemptyExpands {
				t.Errorf("Expected %d expand props, got %d\n%v", s.expectNonemptyExpandProps, totalNonemptyExpands, encodedStr)
			}
		})
	}
}

func TestExpandRecord(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	scenarios := []struct {
		testName                  string
		collectionIdOrName        string
		recordId                  string
		expands                   []string
		fetchFunc                 core.ExpandFetchFunc
		expectNonemptyExpandProps int
		expectExpandFailures      int
	}{
		{
			"empty expand",
			"demo4",
			"i9naidtvr6qsgb4",
			[]string{},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			0,
		},
		{
			"fetchFunc with error",
			"demo4",
			"i9naidtvr6qsgb4",
			[]string{"self_rel_one", "self_rel_many.self_rel_one"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return nil, errors.New("test error")
			},
			0,
			2,
		},
		{
			"missing relation field",
			"demo4",
			"i9naidtvr6qsgb4",
			[]string{"missing"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			1,
		},
		{
			"existing, but non-relation type field",
			"demo4",
			"i9naidtvr6qsgb4",
			[]string{"title"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			1,
		},
		{
			"invalid/missing second level expand",
			"demo4",
			"qzaqccwrmva4o1n",
			[]string{"rel_one_no_cascade.title"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			1,
		},
		{
			"expand normalizations",
			"demo4",
			"qzaqccwrmva4o1n",
			[]string{
				"self_rel_one", "self_rel_many.self_rel_many.rel_one_no_cascade",
				"self_rel_many.self_rel_one.self_rel_many.self_rel_one.rel_one_no_cascade",
				"self_rel_many", "self_rel_many.",
				"  self_rel_many  ", "",
			},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			8,
			0,
		},
		{
			"no rels to expand",
			"users",
			"oap640cot4yru2s",
			[]string{"rel"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			0,
			0,
		},
		{
			"maxExpandDepth reached",
			"demo4",
			"qzaqccwrmva4o1n",
			[]string{"self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			6,
			0,
		},
		{
			"simple indirect expand via single relation field (deprecated syntax)",
			"demo3",
			"lcl9d87w22ml6jy",
			[]string{"demo4(rel_one_no_cascade_required)"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			1,
			0,
		},
		{
			"simple indirect expand via single relation field",
			"demo3",
			"lcl9d87w22ml6jy",
			[]string{"demo4_via_rel_one_no_cascade_required"},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			1,
			0,
		},
		{
			"nested indirect expand via single relation field",
			"demo3",
			"lcl9d87w22ml6jy",
			[]string{
				"demo4(rel_one_no_cascade_required).self_rel_many.self_rel_many.self_rel_one",
			},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			5,
			0,
		},
		{
			"nested indirect expand via single relation field",
			"demo3",
			"lcl9d87w22ml6jy",
			[]string{
				"demo4_via_rel_many_no_cascade_required.self_rel_many.rel_many_no_cascade_required.demo4_via_rel_many_no_cascade_required",
			},
			func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
				return app.FindRecordsByIds(relField.CollectionId, ids)
			},
			7,
			0,
		},
	}

	for _, s := range scenarios {
		t.Run(s.testName, func(t *testing.T) {
			record, _ := app.FindRecordById(s.collectionIdOrName, s.recordId)
			failed := app.ExpandRecord(record, s.expands, s.fetchFunc)

			if len(failed) != s.expectExpandFailures {
				t.Errorf("Expected %d failures, got %d\n%v", s.expectExpandFailures, len(failed), failed)
			}

			encoded, _ := json.Marshal(record)
			encodedStr := string(encoded)
			totalExpandProps := strings.Count(encodedStr, `"`+core.FieldNameExpand+`":`)
			totalEmptyExpands := strings.Count(encodedStr, `"`+core.FieldNameExpand+`":{}`)
			totalNonemptyExpands := totalExpandProps - totalEmptyExpands

			if s.expectNonemptyExpandProps != totalNonemptyExpands {
				t.Errorf("Expected %d expand props, got %d\n%v", s.expectNonemptyExpandProps, totalNonemptyExpands, encodedStr)
			}
		})
	}
}

func TestBackRelationExpandSingeVsArrayResult(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	record, err := app.FindRecordById("demo3", "7nwo8tuiatetxdm")
	if err != nil {
		t.Fatal(err)
	}

	// non-unique indirect expand
	{
		errs := app.ExpandRecord(record, []string{"demo4_via_rel_one_cascade"}, func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
			return app.FindRecordsByIds(relField.CollectionId, ids)
		})
		if len(errs) > 0 {
			t.Fatal(errs)
		}

		result, ok := record.Expand()["demo4_via_rel_one_cascade"].([]*core.Record)
		if !ok {
			t.Fatalf("Expected the expanded result to be a slice, got %v", result)
		}
	}

	// unique indirect expand
	{
		// mock a unique constraint for the rel_one_cascade field
		// ---
		demo4, err := app.FindCollectionByNameOrId("demo4")
		if err != nil {
			t.Fatal(err)
		}

		demo4.Indexes = append(demo4.Indexes, "create unique index idx_unique_expand on demo4 (rel_one_cascade)")

		if err := app.Save(demo4); err != nil {
			t.Fatalf("Failed to mock unique constraint: %v", err)
		}
		// ---

		errs := app.ExpandRecord(record, []string{"demo4_via_rel_one_cascade"}, func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
			return app.FindRecordsByIds(relField.CollectionId, ids)
		})
		if len(errs) > 0 {
			t.Fatal(errs)
		}

		result, ok := record.Expand()["demo4_via_rel_one_cascade"].(*core.Record)
		if !ok {
			t.Fatalf("Expected the expanded result to be a single model, got %v", result)
		}
	}
}

func TestExpandRecordsQuerySkipDuplicatedIds(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	// fetch records that are known to have at least 1 common relation between them
	records, err := app.FindRecordsByIds("demo1", []string{"84nmscqy84lsi1t", "al1h9ijdeojtsjy"})
	if err != nil {
		t.Fatal(err)
	}

	// log selects
	concurrentQueries := []string{}
	app.ConcurrentDB().(*dbx.DB).QueryLogFunc = func(ctx context.Context, t time.Duration, sql string, rows *sql.Rows, err error) {
		concurrentQueries = append(concurrentQueries, sql)
	}
	app.ConcurrentDB().(*dbx.DB).ExecLogFunc = func(ctx context.Context, t time.Duration, sql string, result sql.Result, err error) {
		concurrentQueries = append(concurrentQueries, sql)
	}

	// expand
	failed := app.ExpandRecords(records, []string{"rel_many"}, nil)
	if len(failed) > 0 {
		t.Fatalf("Expected no expand errors, got %v", failed)
	}

	if len(concurrentQueries) != 1 {
		t.Fatalf("Expected exactly 1 expand query, got %d:\n%v", len(concurrentQueries), concurrentQueries)
	}

	// "oap640cot4yru2s" is used in both relations but must exists only once
	expected := "SELECT \"users\".* FROM \"users\" WHERE [[users.id]] = ANY(CAST('{\"oap640cot4yru2s\",\"bgs820n361vj1qd\",\"4q1xlclmfloku33\"}' AS TEXT[]))"
	if concurrentQueries[0] != expected {
		t.Fatalf("Expected query\n%v\ngot\n%v", expected, concurrentQueries[0])
	}
}

// captureQueries logs the queries of the concurrent pool from now on.
func captureQueries(app core.App) func() []string {
	var mu sync.Mutex
	var queries []string
	app.ConcurrentDB().(*dbx.DB).QueryLogFunc = func(_ context.Context, _ time.Duration, sql string, _ *sql.Rows, _ error) {
		mu.Lock()
		defer mu.Unlock()
		queries = append(queries, sql)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(queries)
	}
}

func TestBackRelationExpandBatch(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	const limit = 1000 // the max back-relations per record

	parents := saveTestCollection(t, app, "br_parents")
	child := core.NewBaseCollection("br_children")
	child.Fields.Add(
		&core.RelationField{Name: "indexed", CollectionId: parents.Id, MaxSelect: 1},
		&core.RelationField{Name: "plain", CollectionId: parents.Id, MaxSelect: 1},
		&core.RelationField{Name: "multi", CollectionId: parents.Id, MaxSelect: 10},
	)
	child.AddIndex("idx_br_children_indexed", false, "indexed", "")
	if err := app.Save(child); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"parentovermax00", "parentwithtwo00", "parentwithnon00"} {
		saveTestRecord(t, app, parents, map[string]any{"id": id})
	}

	insert := func(prefix, parent string, total int) {
		_, err := app.NonconcurrentDB().NewQuery(`
			INSERT INTO {{br_children}} ([[id]], [[indexed]], [[plain]], [[multi]])
			SELECT {:prefix} || lpad(i::text, 14, '0'), {:parent}, {:parent}, jsonb_build_array({:parent}::text, {:parent}::text, 'missing')
			FROM generate_series(1, ` + strconv.Itoa(total) + `) i
		`).Bind(dbx.Params{"prefix": prefix, "parent": parent}).Execute()
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("a", "parentovermax00", limit+5)
	insert("b", "parentwithtwo00", 2)

	view := core.NewViewCollection("br_view")
	view.ViewQuery = "SELECT id, plain FROM br_children"
	if err := app.Save(view); err != nil {
		t.Fatal(err)
	}

	for _, rel := range []string{
		"br_children_via_indexed",
		"br_children_via_plain",
		"br_children_via_multi",
		"br_view_via_plain",
	} {
		t.Run(rel, func(t *testing.T) {
			records, err := app.FindAllRecords(parents)
			if err != nil {
				t.Fatal(err)
			}

			queries := captureQueries(app)

			if errs := app.ExpandRecords(records, []string{rel}, nil); len(errs) > 0 {
				t.Fatalf("Unexpected expand errors: %v", errs)
			}

			if all := queries(); len(all) != 2 {
				t.Fatalf("Expected 2 queries (ids and records), got %d:\n%s", len(all), strings.Join(all, "\n"))
			}

			for _, r := range records {
				ids := []string{}
				for _, item := range r.ExpandedAll(rel) {
					ids = append(ids, item.Id)
				}

				var prefix string
				var total int
				switch r.Id {
				case "parentovermax00":
					prefix, total = "a", limit
				case "parentwithtwo00":
					prefix, total = "b", 2
				}

				if len(ids) != total {
					t.Fatalf("[%s] Expected %d back-relations, got %d", r.Id, total, len(ids))
				}
				for i, id := range ids {
					if expected := fmt.Sprintf("%s%014d", prefix, i+1); id != expected {
						t.Fatalf("[%s] Expected id %q at %d, got %q", r.Id, expected, i, id)
					}
				}
			}
		})
	}
}

func TestExpandRecordsConcurrently(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	// overlapping and failing paths
	expands := []string{
		"rel_one_no_cascade",
		"rel_many_no_cascade",
		"rel_many_cascade",
		"self_rel_many.self_rel_one",
		"self_rel_many.rel_many_cascade",
		"self_rel_one.self_rel_many",
		"missing",
		"demo4_via_self_rel_many.self_rel_one",
	}

	fetchFunc := func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
		return app.FindRecordsByIds(relField.CollectionId, ids)
	}

	expand := func(fn func(records []*core.Record) map[string]error) (string, map[string]error) {
		records, err := app.FindAllRecords("demo4")
		if err != nil {
			t.Fatal(err)
		}
		errs := fn(records)
		raw, err := json.Marshal(records)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw), errs
	}

	// a custom func is always called sequentially
	expected, expectedErrs := expand(func(records []*core.Record) map[string]error {
		return app.ExpandRecords(records, expands, fetchFunc)
	})
	if len(expectedErrs) != 1 || expectedErrs["missing"] == nil {
		t.Fatalf("Expected only the missing path to fail, got %v", expectedErrs)
	}

	for range 10 {
		result, errs := expand(func(records []*core.Record) map[string]error {
			return core.ExpandRecordsConcurrently(app, records, expands, fetchFunc)
		})
		if len(errs) != 1 || errs["missing"] == nil {
			t.Fatalf("Expected only the missing path to fail, got %v", errs)
		}
		if result != expected {
			t.Fatalf("Expected the same result as the sequential expand\n%s\ngot\n%s", expected, result)
		}
	}

	// a panic is returned as an error
	records, err := app.FindAllRecords("demo4")
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ExpandRecordsConcurrently(app, records, []string{"self_rel_one", "self_rel_many"},
		func(relField *core.RelationField, ids []string) ([]*core.Record, error) {
			if relField.Name == "self_rel_one" {
				panic("test")
			}
			return fetchFunc(relField, ids)
		},
	)
	if len(errs) != 1 || errs["self_rel_one"] == nil {
		t.Fatalf("Expected only self_rel_one to fail, got %v", errs)
	}
}
