package core_test

import (
	"regexp"
	"testing"

	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
	"github.com/compdani/pb-postgress/tools/search"
)

// PostgreSQL truncates identifiers longer than 63 bytes, so join aliases of
// deeply nested relation paths that differ only after the 63rd byte used to
// collide ("table name ... specified more than once").
func TestRecordFieldResolverLongJoinAliases(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	filters := []string{
		"self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_one.id != '' && self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.id != ''",
		"self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_one.title ?= 'x' || self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.title ?= 'y'",
		"@collection.demo4.self_rel_many.self_rel_one.self_rel_many.self_rel_one.title != '' && @collection.demo4.self_rel_many.self_rel_one.self_rel_many.self_rel_many.title != ''",
	}

	identRegex := regexp.MustCompile(`[\w-]+`)

	for _, filter := range filters {
		t.Run(filter, func(t *testing.T) {
			if _, err := app.FindRecordsByFilter("demo4", filter, "", 0, 0); err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}

			collection, err := app.FindCollectionByNameOrId("demo4")
			if err != nil {
				t.Fatal(err)
			}

			query := app.RecordQuery(collection)
			resolver := core.NewRecordFieldResolver(app, collection, nil, true)
			expr, err := search.FilterData(filter).BuildExpr(resolver)
			if err != nil {
				t.Fatal(err)
			}
			if err := resolver.UpdateQuery(query); err != nil {
				t.Fatal(err)
			}

			for _, ident := range identRegex.FindAllString(query.AndWhere(expr).Build().SQL(), -1) {
				if len(ident) > 63 {
					t.Fatalf("Expected identifiers of at most 63 bytes, got %q", ident)
				}
			}
		})
	}
}
