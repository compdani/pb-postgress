package core_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tools/plainjson"
	"github.com/compdani/pb-postgress/tools/search"
	"github.com/compdani/pb-postgress/tools/types"
	validation "github.com/pocketbase/ozzo-validation/v4"
)

func validationErrors(err error) validation.Errors {
	errs, _ := err.(validation.Errors)
	return errs
}

func queryRecorder(queries *[]string) func(context.Context, time.Duration, string, *sql.Rows, error) {
	return func(_ context.Context, _ time.Duration, query string, _ *sql.Rows, _ error) {
		*queries = append(*queries, query)
	}
}

// expectedPublicExport is a straightforward implementation of
// Record.PublicExport based only on the other public methods.
func expectedPublicExport(r *core.Record, visibility map[string]bool, ignoreEmail, withCustom, withExpand bool) map[string]any {
	result := map[string]any{}

	for _, f := range r.Collection().Fields {
		visible, ok := visibility[f.GetName()]
		if !ok {
			visible = !f.GetHidden()
		}
		if visible {
			result[f.GetName()] = r.Get(f.GetName())
		}
	}

	isVisible := func(name string) bool {
		visible, ok := visibility[name]
		return visible || !ok
	}

	if withCustom {
		for k, v := range r.CustomData() {
			if isVisible(k) {
				result[k] = v
			}
		}
	}

	if r.Collection().IsAuth() {
		delete(result, "password")
		delete(result, "tokenKey")
		if !ignoreEmail && !r.GetBool("emailVisibility") {
			delete(result, "email")
		}
	}

	if isVisible("collectionId") {
		result["collectionId"] = r.Collection().Id
	}
	if isVisible("collectionName") {
		result["collectionName"] = r.Collection().Name
	}
	if withExpand && isVisible("expand") {
		result["expand"] = r.Expand()
	}

	return result
}

func TestRecordExportEquivalence(t *testing.T) {
	t.Parallel()

	newFields := func() []core.Field {
		return []core.Field{
			&core.TextField{Name: "text"},
			&core.TextField{Name: "Upper"},
			&core.TextField{Name: "aHidden", Hidden: true},
			&core.NumberField{Name: "number"},
			&core.BoolField{Name: "bool"},
			&core.DateField{Name: "date"},
			&core.JSONField{Name: "json"},
			&core.SelectField{Name: "select", MaxSelect: 2, Values: []string{"a", "b"}},
			&core.RelationField{Name: "rel", MaxSelect: 1},
			&core.FileField{Name: "file", MaxSelect: 2},
			&core.PasswordField{Name: "secret", Cost: 4},
			&core.PasswordField{Name: "hiddenSecret", Hidden: true, Cost: 4},
			&core.GeoPointField{Name: "point"},
			&core.EditorField{Name: "editor"},
		}
	}

	auth := core.NewAuthCollection("test_auth")
	auth.Fields.GetByName(core.FieldNamePassword).(*core.PasswordField).Cost = 4 // faster
	auth.Fields.Add(newFields()...)
	base := core.NewBaseCollection("test_base")
	base.Fields.Add(newFields()...)
	small := core.NewBaseCollection("test_small")
	large := core.NewBaseCollection("test_large")
	for i := range 50 {
		large.Fields.Add(&core.TextField{Name: fmt.Sprintf("f%d", i), Hidden: i%7 == 0})
	}
	// invalid or unusual field names
	unusual := core.NewBaseCollection("test_unusual")
	unusual.Fields = append(unusual.Fields,
		&core.TextField{Name: "a"}, &core.TextField{Name: "a", Hidden: true}, &core.TextField{Name: "b", Hidden: true},
		&core.TextField{Name: "expand"}, &core.TextField{Name: "collectionId"}, &core.TextField{Name: "x\xff"}, &core.TextField{Name: `<"`},
	)
	custom := core.NewBaseCollection("test_custom")
	custom.Fields.Add(newFields()...)
	custom.Fields = append(custom.Fields, &core.TextField{Name: "title"}, &testForeignGetterField{core.TextField{Name: "zother"}})

	collections := []*core.Collection{auth, base, small, large, unusual, custom}

	rnd := rand.New(rand.NewPCG(1, 2))

	var newRecord func(depth int) (*core.Record, map[string]any)
	newRecord = func(depth int) (*core.Record, map[string]any) {
		c := collections[rnd.IntN(len(collections))]
		r := core.NewRecord(c)
		if rnd.IntN(4) > 0 {
			r.Id = fmt.Sprintf("id%d", rnd.IntN(1000))
		}
		for _, f := range c.Fields {
			if rnd.IntN(2) == 0 || f.GetName() == "id" || f.GetName() == "expand" {
				continue
			}
			switch f.Type() {
			case core.FieldTypeNumber:
				r.Set(f.GetName(), rnd.NormFloat64())
			case core.FieldTypeBool:
				r.Set(f.GetName(), rnd.IntN(2) == 0)
			case core.FieldTypeDate:
				r.Set(f.GetName(), "2024-01-01 10:00:00.123Z")
			case core.FieldTypeJSON:
				r.SetRaw(f.GetName(), types.JSONRaw([]string{`{"b": "<", "a": [1, null]}`, ``, `null`, `"x"`}[rnd.IntN(4)]))
			case core.FieldTypeSelect, core.FieldTypeFile:
				r.Set(f.GetName(), []string{"b", "a"})
			case core.FieldTypeGeoPoint:
				r.Set(f.GetName(), map[string]any{"lon": 1.5, "lat": -2})
			case core.FieldTypePassword:
				r.Set(f.GetName(), "plain")
			default:
				r.SetRaw(f.GetName(), []any{"", "abc", "<&>\u2028\xff\"", nil, 12}[rnd.IntN(5)])
			}
		}
		if rnd.IntN(2) == 0 { // same as if it was loaded from the db
			r = r.Fresh()
		}

		withCustom := rnd.IntN(4) == 0
		if rnd.IntN(3) == 0 {
			r.SetRaw("customKey", map[string]any{"z": 1, "a": 2})
			r.SetRaw("@pbInternalKey", 1)
			r.WithCustomData(withCustom)
		} else {
			withCustom = false
		}

		ignoreEmail := rnd.IntN(2) == 0
		r.IgnoreEmailVisibility(ignoreEmail)

		visibility := map[string]bool{}
		if rnd.IntN(2) == 0 {
			names := append(c.Fields.FieldNames(), "customKey", "collectionId", "collectionName", "expand", "missing")
			for range rnd.IntN(8) {
				name := names[rnd.IntN(len(names))]
				visibility[name] = rnd.IntN(2) == 0
				if visibility[name] {
					r.Unhide(name)
				} else {
					r.Hide(name)
				}
			}
		}

		withExpand := rnd.IntN(3) == 0
		if withExpand {
			expand := map[string]any{}
			if depth > 0 {
				one, _ := newRecord(depth - 1)
				two, _ := newRecord(depth - 1)
				expand["rel"], expand["many"], expand["nil"] = one, []*core.Record{two, nil, one}, (*core.Record)(nil)
			}
			r.SetExpand(expand)
		}

		return r, expectedPublicExport(r, visibility, ignoreEmail, withCustom, withExpand)
	}

	mustMarshal := func(v any) string {
		t.Helper()
		encoded, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}

	check := func(name, expected string, value any) {
		t.Helper()
		result, err := plainjson.Append([]byte("prefix"), value)
		if err != nil {
			t.Fatal(err)
		}
		if string(result) != "prefix"+expected {
			t.Fatalf("[%s] expected\n%s\ngot\n%s", name, expected, result[6:])
		}
	}

	for range 5000 {
		r, export := newRecord(2)

		expected := mustMarshal(export)
		if v := mustMarshal(r.PublicExport()); v != expected {
			t.Fatalf("[%s] expected export\n%s\ngot\n%s", r.Collection().Name, expected, v)
		}
		if v := mustMarshal(r); v != expected {
			t.Fatalf("[%s] expected json\n%s\ngot\n%s", r.Collection().Name, expected, v)
		}
		check("pointer", expected, r)
		check("value", expected, *r)
		check("slice", "["+expected+",null]", []*core.Record{r, nil})
		check("slice of values", "["+expected+"]", []core.Record{*r})

		items := []*core.Record{r}
		expected = `{"items":[` + expected + `],"page":2,"perPage":-1,"totalItems":3,"totalPages":4}`
		result := search.Result{Items: &items, Page: 2, PerPage: -1, TotalItems: 3, TotalPages: 4}
		check("result", expected, result)
		check("result pointer", expected, &result)
	}

	var nilItems []*core.Record
	for _, v := range []any{
		(*core.Record)(nil), (*search.Result)(nil), nilItems, &nilItems, (*[]*core.Record)(nil), []*core.Record{},
		search.Result{}, &search.Result{Items: nilItems}, &search.Result{Items: []string{"<"}},
	} {
		check(fmt.Sprintf("%T", v), mustMarshal(v), v)
	}
}

// the export order is shared between the records of the same collection.
func TestRecordExportAfterFieldsChange(t *testing.T) {
	t.Parallel()

	app := newSingleConnApp(t)
	defer app.Cleanup()

	collection, err := app.FindCachedCollectionByNameOrId("demo2")
	if err != nil {
		t.Fatal(err)
	}

	check := func() {
		t.Helper()
		record, err := app.FindFirstRecordByFilter(collection, "")
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			expected, err := json.Marshal(record.PublicExport())
			if err != nil {
				t.Fatal(err)
			}
			result, err := plainjson.Append(nil, record)
			if err != nil || string(result) != string(expected) {
				t.Fatalf("Expected\n%s\ngot\n%s (%v)", expected, result, err)
			}
		}
	}

	check()
	first := collection.Fields[1]
	first.SetName("zzz")
	check()
	collection.Fields[1], collection.Fields[2] = collection.Fields[2], collection.Fields[1]
	check()
	collection.Fields = append(collection.Fields, &core.TextField{Name: "aaa"})
	check()
	collection.Fields = collection.Fields[:2]
	check()
	first.SetHidden(true)
	check()
}
