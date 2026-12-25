package core_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
	"github.com/compdani/pb-postgress/tools/dbutils"
	"github.com/compdani/pb-postgress/tools/list"
	"github.com/compdani/pb-postgress/tools/search"
	"github.com/compdani/pb-postgress/tools/types"
	"golang.org/x/sync/errgroup"
)

func TestRecordFieldResolverAllowedFields(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	collection, err := app.FindCollectionByNameOrId("demo1")
	if err != nil {
		t.Fatal(err)
	}

	r := core.NewRecordFieldResolver(app, collection, nil, false)

	fields := r.AllowedFields()
	if len(fields) != 8 {
		t.Fatalf("Expected %d original allowed fields, got %d", 8, len(fields))
	}

	// change the allowed fields
	newFields := []string{"a", "b", "c"}
	expected := slices.Clone(newFields)
	r.SetAllowedFields(newFields)

	// change the new fields to ensure that the slice was cloned
	newFields[2] = "d"

	fields = r.AllowedFields()
	if len(fields) != len(expected) {
		t.Fatalf("Expected %d changed allowed fields, got %d", len(expected), len(fields))
	}

	for i, v := range expected {
		if fields[i] != v {
			t.Errorf("[%d] Expected field %q", i, v)
		}
	}
}

func TestRecordFieldResolverAllowHiddenFields(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	collection, err := app.FindCollectionByNameOrId("demo1")
	if err != nil {
		t.Fatal(err)
	}

	r := core.NewRecordFieldResolver(app, collection, nil, false)

	allowHiddenFields := r.AllowHiddenFields()
	if allowHiddenFields {
		t.Fatalf("Expected original allowHiddenFields %v, got %v", allowHiddenFields, !allowHiddenFields)
	}

	// change the flag
	expected := !allowHiddenFields
	r.SetAllowHiddenFields(expected)

	allowHiddenFields = r.AllowHiddenFields()
	if allowHiddenFields != expected {
		t.Fatalf("Expected changed allowHiddenFields %v, got %v", expected, allowHiddenFields)
	}
}

func TestRecordFieldResolverUpdateQuery(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	authRecord, err := app.FindRecordById("users", "4q1xlclmfloku33")
	if err != nil {
		t.Fatal(err)
	}

	requestInfo := &core.RequestInfo{
		Context: "ctx",
		Headers: map[string]string{
			"a": "123",
			"b": "456",
		},
		Query: map[string]string{
			"a": "", // to ensure that :isset returns true because the key exists
			"b": "123",
		},
		Body: map[string]any{
			"a":                  nil, // to ensure that :isset returns true because the key exists
			"b":                  123,
			"number":             10,
			"select_many":        []string{"optionA", "optionC"},
			"rel_one":            "test",
			"rel_many":           []string{"test1", "test2"},
			"file_one":           "test",
			"file_many":          []string{"test1", "test2", "test3"},
			"self_rel_one":       "test",
			"self_rel_many":      []string{"test1"},
			"rel_many_cascade":   []string{"test1", "test2"},
			"rel_one_cascade":    "test1",
			"rel_one_no_cascade": "test1",
		},
		Auth: authRecord,
	}

	scenarios := []struct {
		name               string
		collectionIdOrName string
		rule               string
		allowHiddenFields  bool
		expectQuery        string
	}{
		{
			"none relation field (with all default operators)",
			"demo4",
			"title = true || title != 'test' || title ~ 'test1' || title !~ '%test2' || title > 1 || title >= 2 || title < 3 || title <= 4",
			false,
			"SELECT \"demo4\".* FROM \"demo4\" WHERE ([[demo4.title]] = TRUE OR [[demo4.title]] IS DISTINCT FROM {:TEST} OR [[demo4.title]] ILIKE {:TEST} ESCAPE '\\' OR [[demo4.title]] NOT ILIKE {:TEST} ESCAPE '\\' OR [[demo4.title]] > {:TEST} OR [[demo4.title]] >= {:TEST} OR [[demo4.title]] < {:TEST} OR [[demo4.title]] <= {:TEST})",
		},
		{
			"none relation field (with all opt/any operators)",
			"demo4",
			"title ?= true || title ?!= 'test' || title ?~ 'test1' || title ?!~ '%test2' || title ?> 1 || title ?>= 2 || title ?< 3 || title ?<= 4",
			false,
			"SELECT \"demo4\".* FROM \"demo4\" WHERE ([[demo4.title]] = TRUE OR [[demo4.title]] IS DISTINCT FROM {:TEST} OR [[demo4.title]] ILIKE {:TEST} ESCAPE '\\' OR [[demo4.title]] NOT ILIKE {:TEST} ESCAPE '\\' OR [[demo4.title]] > {:TEST} OR [[demo4.title]] >= {:TEST} OR [[demo4.title]] < {:TEST} OR [[demo4.title]] <= {:TEST})",
		},
		{
			"single direct rel",
			"demo4",
			"self_rel_one > true",
			false,
			"SELECT \"demo4\".* FROM \"demo4\" WHERE [[demo4.self_rel_one]] > TRUE",
		},
		{
			"single direct rel (with id)",
			"demo4",
			"self_rel_one.id > true", // should NOT have join
			false,
			"SELECT \"demo4\".* FROM \"demo4\" WHERE [[demo4.self_rel_one]] > TRUE",
		},
		{
			"multiple direct rel (with id)",
			"demo4",
			"self_rel_many.id ?> true", // should have join
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] WHERE [[demo4-self_rel_many.id]] > TRUE",
		},
		{
			"rel to collection with empty list rule",
			"demo4",
			"self_rel_one.created > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo4\" \"demo4-self_rel_one\" ON [[demo4-self_rel_one.id]] = [[demo4.self_rel_one]] WHERE [[demo4-self_rel_one.created]] > TRUE",
		},
		{
			"rel to collection with non-empty list rule",
			"demo4",
			"rel_one_cascade.created > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo3\" \"demo4-rel_one_cascade\" ON [[demo4-rel_one_cascade.id]] = [[demo4.rel_one_cascade]] WHERE ((([[demo4-rel_one_cascade.id]] = '' OR [[demo4-rel_one_cascade.id]] IS NULL) OR ({:TEST} IS DISTINCT FROM '' AND {:TEST} IS DISTINCT FROM {:TEST}))) AND ([[demo4-rel_one_cascade.created]] > TRUE)",
		},
		{
			"rel to collection with non-empty list rule (with allowHiddenFields)",
			"demo4",
			"rel_one_cascade.created > true",
			true,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo3\" \"demo4-rel_one_cascade\" ON [[demo4-rel_one_cascade.id]] = [[demo4.rel_one_cascade]] WHERE [[demo4-rel_one_cascade.created]] > TRUE",
		},
		{
			"rel to collection with superusers only list rule",
			"demo1",
			"rel_many.created ?> true",
			false,
			"",
		},
		{
			"rel to collection with superusers only list rule (with allowHiddenFields)",
			"demo1",
			"rel_many.created ?> true",
			true,
			"SELECT DISTINCT \"demo1\".* FROM \"demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo1.rel_many]]) = 'array' THEN [[demo1.rel_many]] WHEN [[demo1.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo1.rel_many]]) END) AS value) \"__je-demo1-rel_many\" ON TRUE LEFT JOIN \"users\" \"demo1-rel_many\" ON [[demo1-rel_many.id]] = [[__je-demo1-rel_many.value]] WHERE [[demo1-rel_many.created]] > TRUE",
		},
		{
			"nested rels with all empty list rules",
			"demo4",
			"self_rel_one.self_rel_one.title > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo4\" \"demo4-self_rel_one\" ON [[demo4-self_rel_one.id]] = [[demo4.self_rel_one]] LEFT JOIN \"demo4\" \"demo4-self_rel_one-self_rel_one\" ON [[demo4-self_rel_one-self_rel_one.id]] = [[demo4-self_rel_one.self_rel_one]] WHERE [[demo4-self_rel_one-self_rel_one.title]] > TRUE",
		},
		{
			"nested rels with non-empty list rule",
			"demo4",
			"self_rel_one.rel_one_cascade.created > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo4\" \"demo4-self_rel_one\" ON [[demo4-self_rel_one.id]] = [[demo4.self_rel_one]] LEFT JOIN \"demo3\" \"demo4-self_rel_one-rel_one_cascade\" ON [[demo4-self_rel_one-rel_one_cascade.id]] = [[demo4-self_rel_one.rel_one_cascade]] WHERE ((([[demo4-self_rel_one-rel_one_cascade.id]] = '' OR [[demo4-self_rel_one-rel_one_cascade.id]] IS NULL) OR ({:TEST} IS DISTINCT FROM '' AND {:TEST} IS DISTINCT FROM {:TEST}))) AND ([[demo4-self_rel_one-rel_one_cascade.created]] > TRUE)",
		},
		{
			"nested rels with non-empty list rule (joins reuse test)",
			"demo4",
			"self_rel_one.rel_one_cascade.created > true && self_rel_one.rel_one_cascade.updated > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo4\" \"demo4-self_rel_one\" ON [[demo4-self_rel_one.id]] = [[demo4.self_rel_one]] LEFT JOIN \"demo3\" \"demo4-self_rel_one-rel_one_cascade\" ON [[demo4-self_rel_one-rel_one_cascade.id]] = [[demo4-self_rel_one.rel_one_cascade]] WHERE ((([[demo4-self_rel_one-rel_one_cascade.id]] = '' OR [[demo4-self_rel_one-rel_one_cascade.id]] IS NULL) OR ({:TEST} IS DISTINCT FROM '' AND {:TEST} IS DISTINCT FROM {:TEST}))) AND (([[demo4-self_rel_one-rel_one_cascade.created]] > TRUE AND [[demo4-self_rel_one-rel_one_cascade.updated]] > TRUE))",
		},
		{
			"nested rels with non-empty list rule (with allowHiddenFields)",
			"demo4",
			"self_rel_one.rel_one_cascade.created > true",
			true,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo4\" \"demo4-self_rel_one\" ON [[demo4-self_rel_one.id]] = [[demo4.self_rel_one]] LEFT JOIN \"demo3\" \"demo4-self_rel_one-rel_one_cascade\" ON [[demo4-self_rel_one-rel_one_cascade.id]] = [[demo4-self_rel_one.rel_one_cascade]] WHERE [[demo4-self_rel_one-rel_one_cascade.created]] > TRUE",
		},
		{
			"non-relation field + single rel",
			"demo4",
			"title > true || self_rel_one.title > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo4\" \"demo4-self_rel_one\" ON [[demo4-self_rel_one.id]] = [[demo4.self_rel_one]] WHERE ([[demo4.title]] > TRUE OR [[demo4-self_rel_one.title]] > TRUE)",
		},
		{
			"nested incomplete relations (opt/any operator)",
			"demo4",
			"self_rel_many.self_rel_one ?> true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] WHERE [[demo4-self_rel_many.self_rel_one]] > TRUE",
		},
		{
			"nested incomplete relations (multi-match operator)",
			"demo4",
			"self_rel_many.self_rel_one > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] WHERE ((([[demo4-self_rel_many.self_rel_one]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo4-self_rel_many.self_rel_one]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4.self_rel_many]]) = 'array' THEN [[__mm-demo4.self_rel_many]] WHEN [[__mm-demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4.self_rel_many]]) END) AS value) \"__mm-demo4-self_rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many\" ON [[__mm-demo4-self_rel_many.id]] = [[__mm-demo4-self_rel_many-je.value]] WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))))",
		},
		{
			"nested complete relations (opt/any operator)",
			"demo4",
			"self_rel_many.self_rel_one.title ?> true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] LEFT JOIN \"demo4\" \"demo4-self_rel_many-self_rel_one\" ON [[demo4-self_rel_many-self_rel_one.id]] = [[demo4-self_rel_many.self_rel_one]] WHERE [[demo4-self_rel_many-self_rel_one.title]] > TRUE",
		},
		{
			"nested complete relations (multi-match operator)",
			"demo4",
			"self_rel_many.self_rel_one.title > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] LEFT JOIN \"demo4\" \"demo4-self_rel_many-self_rel_one\" ON [[demo4-self_rel_many-self_rel_one.id]] = [[demo4-self_rel_many.self_rel_one]] WHERE ((([[demo4-self_rel_many-self_rel_one.title]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo4-self_rel_many-self_rel_one.title]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4.self_rel_many]]) = 'array' THEN [[__mm-demo4.self_rel_many]] WHEN [[__mm-demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4.self_rel_many]]) END) AS value) \"__mm-demo4-self_rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many\" ON [[__mm-demo4-self_rel_many.id]] = [[__mm-demo4-self_rel_many-je.value]] LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many-self_rel_one\" ON [[__mm-demo4-self_rel_many-self_rel_one.id]] = [[__mm-demo4-self_rel_many.self_rel_one]] WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))))",
		},
		{
			"repeated nested relations (opt/any operator)",
			"demo4",
			"self_rel_many.self_rel_one.self_rel_many.self_rel_one.title ?> true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] LEFT JOIN \"demo4\" \"demo4-self_rel_many-self_rel_one\" ON [[demo4-self_rel_many-self_rel_one.id]] = [[demo4-self_rel_many.self_rel_one]] LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4-self_rel_many-self_rel_one.self_rel_many]]) = 'array' THEN [[demo4-self_rel_many-self_rel_one.self_rel_many]] WHEN [[demo4-self_rel_many-self_rel_one.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4-self_rel_many-self_rel_one.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many-self_rel_one-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many-self_rel_one-self_rel_many\" ON [[demo4-self_rel_many-self_rel_one-self_rel_many.id]] = [[__je-demo4-self_rel_many-self_rel_one-self_rel_many.value]] LEFT JOIN \"demo4\" \"demo4-self_rel_many-self_rel_one-self_rel_many-self_rel_one\" ON [[demo4-self_rel_many-self_rel_one-self_rel_many-self_rel_one.id]] = [[demo4-self_rel_many-self_rel_one-self_rel_many.self_rel_one]] WHERE [[demo4-self_rel_many-self_rel_one-self_rel_many-self_rel_one.title]] > TRUE",
		},
		{
			"repeated nested relations (multi-match operator)",
			"demo4",
			"self_rel_many.self_rel_one.self_rel_many.self_rel_one.title > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] LEFT JOIN \"demo4\" \"demo4-self_rel_many-self_rel_one\" ON [[demo4-self_rel_many-self_rel_one.id]] = [[demo4-self_rel_many.self_rel_one]] LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4-self_rel_many-self_rel_one.self_rel_many]]) = 'array' THEN [[demo4-self_rel_many-self_rel_one.self_rel_many]] WHEN [[demo4-self_rel_many-self_rel_one.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4-self_rel_many-self_rel_one.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many-self_rel_one-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many-self_rel_one-self_rel_many\" ON [[demo4-self_rel_many-self_rel_one-self_rel_many.id]] = [[__je-demo4-self_rel_many-self_rel_one-self_rel_many.value]] LEFT JOIN \"demo4\" \"demo4-self_rel_many-self_rel_one-self_rel_many-self_rel_one\" ON [[demo4-self_rel_many-self_rel_one-self_rel_many-self_rel_one.id]] = [[demo4-self_rel_many-self_rel_one-self_rel_many.self_rel_one]] WHERE ((([[demo4-self_rel_many-self_rel_one-self_rel_many-self_rel_one.title]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo4-self_rel_many-self_rel_one-self_rel-f6423335d50bbf76.title]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4.self_rel_many]]) = 'array' THEN [[__mm-demo4.self_rel_many]] WHEN [[__mm-demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4.self_rel_many]]) END) AS value) \"__mm-demo4-self_rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many\" ON [[__mm-demo4-self_rel_many.id]] = [[__mm-demo4-self_rel_many-je.value]] LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many-self_rel_one\" ON [[__mm-demo4-self_rel_many-self_rel_one.id]] = [[__mm-demo4-self_rel_many.self_rel_one]] LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4-self_rel_many-self_rel_one.self_rel_many]]) = 'array' THEN [[__mm-demo4-self_rel_many-self_rel_one.self_rel_many]] WHEN [[__mm-demo4-self_rel_many-self_rel_one.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4-self_rel_many-self_rel_one.self_rel_many]]) END) AS value) \"__mm-demo4-self_rel_many-self_rel_one-self_rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many-self_rel_one-self_rel_many\" ON [[__mm-demo4-self_rel_many-self_rel_one-self_rel_many.id]] = [[__mm-demo4-self_rel_many-self_rel_one-self_rel_many-je.value]] LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many-self_rel_one-self_rel-f6423335d50bbf76\" ON [[__mm-demo4-self_rel_many-self_rel_one-self_rel-f6423335d50bbf76.id]] = [[__mm-demo4-self_rel_many-self_rel_one-self_rel_many.self_rel_one]] WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))))",
		},
		{
			"multiple relations (opt/any operators)",
			"demo4",
			"self_rel_many.title ?= 'test' || self_rel_one.json_object.a ?> true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] LEFT JOIN \"demo4\" \"demo4-self_rel_one\" ON [[demo4-self_rel_one.id]] = [[demo4.self_rel_one]] WHERE ([[demo4-self_rel_many.title]] = {:TEST} OR ([[demo4-self_rel_one.json_object]] #>> ARRAY['a']) > TRUE)",
		},
		{
			"multiple relations (multi-match operators)",
			"demo4",
			"self_rel_many.title = 'test' || self_rel_one.json_object.a > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] LEFT JOIN \"demo4\" \"demo4-self_rel_one\" ON [[demo4-self_rel_one.id]] = [[demo4.self_rel_one]] WHERE ((([[demo4-self_rel_many.title]] = {:TEST}) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo4-self_rel_many.title]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4.self_rel_many]]) = 'array' THEN [[__mm-demo4.self_rel_many]] WHEN [[__mm-demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4.self_rel_many]]) END) AS value) \"__mm-demo4-self_rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many\" ON [[__mm-demo4-self_rel_many.id]] = [[__mm-demo4-self_rel_many-je.value]] WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] = {:TEST})))) OR ([[demo4-self_rel_one.json_object]] #>> ARRAY['a']) > TRUE)",
		},
		{
			"back relations via single relation field (without unique index)",
			"demo3",
			"demo4_via_rel_one_cascade.id = true",
			false,
			"SELECT DISTINCT \"demo3\".* FROM \"demo3\" LEFT JOIN \"demo4\" \"demo3-demo4_via_rel_one_cascade\" ON [[demo3-demo4_via_rel_one_cascade.rel_one_cascade]] = [[demo3.id]] WHERE ((([[demo3-demo4_via_rel_one_cascade.id]] = TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo3-demo4_via_rel_one_cascade.id]] as [[multiMatchValue]] FROM \"demo3\" \"__mm-demo3\" LEFT JOIN \"demo4\" \"__mm-demo3-demo4_via_rel_one_cascade\" ON [[__mm-demo3-demo4_via_rel_one_cascade.rel_one_cascade]] = [[__mm-demo3.id]] WHERE \"__mm-demo3\".\"id\" = \"demo3\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] = TRUE)))))",
		},
		{
			"back relations via single relation field (with unique index)",
			"demo3",
			"demo4_via_rel_one_unique.id = true",
			false,
			"SELECT DISTINCT \"demo3\".* FROM \"demo3\" LEFT JOIN \"demo4\" \"demo3-demo4_via_rel_one_unique\" ON [[demo3-demo4_via_rel_one_unique.rel_one_unique]] = [[demo3.id]] WHERE [[demo3-demo4_via_rel_one_unique.id]] = TRUE",
		},
		{
			"back relations via multiple relation field (opt/any operators)",
			"demo3",
			"demo4_via_rel_many_cascade.id ?= true",
			false,
			"SELECT DISTINCT \"demo3\".* FROM \"demo3\" LEFT JOIN \"demo4\" \"demo3-demo4_via_rel_many_cascade\" ON [[demo3.id]] IN (SELECT [[__je-demo3-demo4_via_rel_many_cascade.value]] FROM LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) = 'array' THEN [[demo3-demo4_via_rel_many_cascade.rel_many_cascade]] WHEN [[demo3-demo4_via_rel_many_cascade.rel_many_cascade]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) END) AS value) {{__je-demo3-demo4_via_rel_many_cascade}}) WHERE [[demo3-demo4_via_rel_many_cascade.id]] = TRUE",
		},
		{
			"back relations via multiple relation field (multi-match operators)",
			"demo3",
			"demo4_via_rel_many_cascade.id = true",
			false,
			"SELECT DISTINCT \"demo3\".* FROM \"demo3\" LEFT JOIN \"demo4\" \"demo3-demo4_via_rel_many_cascade\" ON [[demo3.id]] IN (SELECT [[__je-demo3-demo4_via_rel_many_cascade.value]] FROM LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) = 'array' THEN [[demo3-demo4_via_rel_many_cascade.rel_many_cascade]] WHEN [[demo3-demo4_via_rel_many_cascade.rel_many_cascade]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) END) AS value) {{__je-demo3-demo4_via_rel_many_cascade}}) WHERE ((([[demo3-demo4_via_rel_many_cascade.id]] = TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo3-demo4_via_rel_many_cascade.id]] as [[multiMatchValue]] FROM \"demo3\" \"__mm-demo3\" LEFT JOIN \"demo4\" \"__mm-demo3-demo4_via_rel_many_cascade\" ON [[__mm-demo3.id]] IN (SELECT [[__je-__mm-demo3-demo4_via_rel_many_cascade.value]] FROM LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) = 'array' THEN [[__mm-demo3-demo4_via_rel_many_cascade.rel_many_cascade]] WHEN [[__mm-demo3-demo4_via_rel_many_cascade.rel_many_cascade]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) END) AS value) {{__je-__mm-demo3-demo4_via_rel_many_cascade}}) WHERE \"__mm-demo3\".\"id\" = \"demo3\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] = TRUE)))))",
		},
		{
			"back relations via unique multiple relation field (should be the same as multi-match)",
			"demo3",
			"demo4_via_rel_many_unique.id = true",
			false,
			"SELECT DISTINCT \"demo3\".* FROM \"demo3\" LEFT JOIN \"demo4\" \"demo3-demo4_via_rel_many_unique\" ON [[demo3.id]] IN (SELECT [[__je-demo3-demo4_via_rel_many_unique.value]] FROM LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo3-demo4_via_rel_many_unique.rel_many_unique]]) = 'array' THEN [[demo3-demo4_via_rel_many_unique.rel_many_unique]] WHEN [[demo3-demo4_via_rel_many_unique.rel_many_unique]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo3-demo4_via_rel_many_unique.rel_many_unique]]) END) AS value) {{__je-demo3-demo4_via_rel_many_unique}}) WHERE ((([[demo3-demo4_via_rel_many_unique.id]] = TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo3-demo4_via_rel_many_unique.id]] as [[multiMatchValue]] FROM \"demo3\" \"__mm-demo3\" LEFT JOIN \"demo4\" \"__mm-demo3-demo4_via_rel_many_unique\" ON [[__mm-demo3.id]] IN (SELECT [[__je-__mm-demo3-demo4_via_rel_many_unique.value]] FROM LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo3-demo4_via_rel_many_unique.rel_many_unique]]) = 'array' THEN [[__mm-demo3-demo4_via_rel_many_unique.rel_many_unique]] WHEN [[__mm-demo3-demo4_via_rel_many_unique.rel_many_unique]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo3-demo4_via_rel_many_unique.rel_many_unique]]) END) AS value) {{__je-__mm-demo3-demo4_via_rel_many_unique}}) WHERE \"__mm-demo3\".\"id\" = \"demo3\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] = TRUE)))))",
		},
		{
			"view back relation with non-empty and superusers list rules",
			"demo1",
			"view1_via_rel_one.rel_many.created ?> true",
			false,
			"",
		},
		{
			"view back relation with non-empty and superusers list rules (with allowHiddenFields)",
			"demo1",
			"view1_via_rel_one.rel_many.created ?> true",
			true,
			"SELECT DISTINCT \"demo1\".* FROM \"demo1\" LEFT JOIN \"view1\" \"demo1-view1_via_rel_one\" ON [[demo1-view1_via_rel_one.rel_one]] = [[demo1.id]] LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[demo1-view1_via_rel_one.rel_many]] IS NULL OR [[demo1-view1_via_rel_one.rel_many]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[demo1-view1_via_rel_one.rel_many]]::text ~ '^\\s*[\\[{]' THEN [[demo1-view1_via_rel_one.rel_many]]::text::jsonb ELSE to_jsonb([[demo1-view1_via_rel_one.rel_many]]) END) = 'array' THEN CASE WHEN [[demo1-view1_via_rel_one.rel_many]]::text ~ '^\\s*[\\[{]' THEN [[demo1-view1_via_rel_one.rel_many]]::text::jsonb ELSE to_jsonb([[demo1-view1_via_rel_one.rel_many]]) END ELSE jsonb_build_array([[demo1-view1_via_rel_one.rel_many]]) END) AS value) \"__je-demo1-view1_via_rel_one-rel_many\" ON TRUE LEFT JOIN \"users\" \"demo1-view1_via_rel_one-rel_many\" ON [[demo1-view1_via_rel_one-rel_many.id]] = [[__je-demo1-view1_via_rel_one-rel_many.value]] WHERE [[demo1-view1_via_rel_one-rel_many.created]] > TRUE",
		},
		{
			"recursive back relations with non-empty list rule",
			"demo3",
			"demo4_via_rel_many_cascade.rel_one_cascade.demo4_via_rel_many_cascade.id ?= true",
			false,
			"SELECT DISTINCT \"demo3\".* FROM \"demo3\" LEFT JOIN \"demo4\" \"demo3-demo4_via_rel_many_cascade\" ON [[demo3.id]] IN (SELECT [[__je-demo3-demo4_via_rel_many_cascade.value]] FROM LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) = 'array' THEN [[demo3-demo4_via_rel_many_cascade.rel_many_cascade]] WHEN [[demo3-demo4_via_rel_many_cascade.rel_many_cascade]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) END) AS value) {{__je-demo3-demo4_via_rel_many_cascade}}) LEFT JOIN \"demo3\" \"demo3-demo4_via_rel_many_cascade-rel_one_cascade\" ON [[demo3-demo4_via_rel_many_cascade-rel_one_cascade.id]] = [[demo3-demo4_via_rel_many_cascade.rel_one_cascade]] LEFT JOIN \"demo4\" \"demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40\" ON [[demo3-demo4_via_rel_many_cascade-rel_one_cascade.id]] IN (SELECT [[__je-demo3-demo4_via_rel_many_cascade-rel_one_-26f272be316de31b.value]] FROM LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.rel_many_cascade]]) = 'array' THEN [[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.rel_many_cascade]] WHEN [[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.rel_many_cascade]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.rel_many_cascade]]) END) AS value) {{__je-demo3-demo4_via_rel_many_cascade-rel_one_-26f272be316de31b}}) WHERE ((([[demo3-demo4_via_rel_many_cascade-rel_one_cascade.id]] = '' OR [[demo3-demo4_via_rel_many_cascade-rel_one_cascade.id]] IS NULL) OR ({:TEST} IS DISTINCT FROM '' AND {:TEST} IS DISTINCT FROM {:TEST}))) AND ([[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.id]] = TRUE)",
		},
		{
			"recursive back relations with non-empty list rule (with allowHiddenFields)",
			"demo3",
			"demo4_via_rel_many_cascade.rel_one_cascade.demo4_via_rel_many_cascade.id ?= true",
			true,
			"SELECT DISTINCT \"demo3\".* FROM \"demo3\" LEFT JOIN \"demo4\" \"demo3-demo4_via_rel_many_cascade\" ON [[demo3.id]] IN (SELECT [[__je-demo3-demo4_via_rel_many_cascade.value]] FROM LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) = 'array' THEN [[demo3-demo4_via_rel_many_cascade.rel_many_cascade]] WHEN [[demo3-demo4_via_rel_many_cascade.rel_many_cascade]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo3-demo4_via_rel_many_cascade.rel_many_cascade]]) END) AS value) {{__je-demo3-demo4_via_rel_many_cascade}}) LEFT JOIN \"demo3\" \"demo3-demo4_via_rel_many_cascade-rel_one_cascade\" ON [[demo3-demo4_via_rel_many_cascade-rel_one_cascade.id]] = [[demo3-demo4_via_rel_many_cascade.rel_one_cascade]] LEFT JOIN \"demo4\" \"demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40\" ON [[demo3-demo4_via_rel_many_cascade-rel_one_cascade.id]] IN (SELECT [[__je-demo3-demo4_via_rel_many_cascade-rel_one_-26f272be316de31b.value]] FROM LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.rel_many_cascade]]) = 'array' THEN [[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.rel_many_cascade]] WHEN [[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.rel_many_cascade]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.rel_many_cascade]]) END) AS value) {{__je-demo3-demo4_via_rel_many_cascade-rel_one_-26f272be316de31b}}) WHERE [[demo3-demo4_via_rel_many_cascade-rel_one_casca-57eb1c81cc5c6c40.id]] = TRUE",
		},
		{
			"@collection join (opt/any operators)",
			"demo4",
			"@collection.demo1.text ?> true || @collection.demo2.active ?> true || @collection.demo1:demo1_alias.file_one ?> true",
			true,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo1\" \"__collection-demo1\" ON TRUE LEFT JOIN \"demo2\" \"__collection-demo2\" ON TRUE LEFT JOIN \"demo1\" \"__collection_alias-demo1_alias\" ON TRUE WHERE ([[__collection-demo1.text]] > TRUE OR [[__collection-demo2.active]] > TRUE OR [[__collection_alias-demo1_alias.file_one]] > TRUE)",
		},
		{
			"@collection join (multi-match operators)",
			"demo4",
			"@collection.demo1.text > true || @collection.demo2.active > true || @collection.demo1.file_one > true",
			true,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo1\" \"__collection-demo1\" ON TRUE LEFT JOIN \"demo2\" \"__collection-demo2\" ON TRUE WHERE ((([[__collection-demo1.text]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__collection-demo1.text]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"demo1\" \"__mm-__collection-demo1\" ON TRUE WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) OR (([[__collection-demo2.active]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__collection-demo2.active]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"demo2\" \"__mm-__collection-demo2\" ON TRUE WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) OR (([[__collection-demo1.file_one]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__collection-demo1.file_one]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"demo1\" \"__mm-__collection-demo1\" ON TRUE WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))))",
		},
		{
			"@request.auth fields",
			"demo4",
			"@request.auth.id > true || @request.auth.username > true || @request.auth.rel.title > true || @request.body.demo < true || @request.auth.missingA.missingB > false",
			true,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"users\" \"__auth-users\" ON \"__auth-users\".\"id\"={:p0} LEFT JOIN \"demo2\" \"__auth-users-rel\" ON [[__auth-users-rel.id]] = [[__auth-users.rel]] WHERE ({:TEST} > TRUE OR CAST({:TEST} AS TEXT) > TRUE OR [[__auth-users-rel.title]] > TRUE OR NULL < TRUE OR NULL > FALSE)",
		},
		{
			"@request.* static fields",
			"demo4",
			"@request.context = true || @request.query.a = true || @request.query.b = true || @request.query.missing = true || @request.headers.a = true || @request.headers.missing = true",
			true,
			"SELECT \"demo4\".* FROM \"demo4\" WHERE ({:TEST} = TRUE OR '' = TRUE OR {:TEST} = TRUE OR '' = TRUE OR {:TEST} = TRUE OR '' = TRUE)",
		},
		{
			"direct hidden field (add emailVisibility)",
			"users",
			"email > true",
			false,
			"SELECT \"users\".* FROM \"users\" WHERE ((([[users.email]] > TRUE) AND ([[users.emailVisibility]] = TRUE)))",
		},
		{
			"direct hidden field (force ignore emailVisibility)",
			"users",
			"email > true",
			true,
			"SELECT \"users\".* FROM \"users\" WHERE [[users.email]] > TRUE",
		},
		{
			"mixed regular with hidden field and modifier (add emailVisibility)",
			"nologin",
			"id > true || email > true || email:lower > false",
			false,
			"SELECT \"nologin\".* FROM \"nologin\" WHERE ([[nologin.id]] > TRUE OR (([[nologin.email]] > TRUE) AND ([[nologin.emailVisibility]] = TRUE)) OR ((LOWER([[nologin.email]]) > FALSE) AND ([[nologin.emailVisibility]] = TRUE)))",
		},
		{
			"system filters in a public auth collection with hidden field and no allowHiddenFields (multi-match and add emailVisibility)",
			"demo4",
			"@collection.nologin.email > true || @request.auth.email > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"nologin\" \"__collection-nologin\" ON TRUE WHERE ((((([[__collection-nologin.email]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__collection-nologin.email]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"nologin\" \"__mm-__collection-nologin\" ON TRUE WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE))))) AND ([[__collection-nologin.emailVisibility]] = TRUE)) OR {:TEST} > TRUE)",
		},
		{
			"system filters in a superuser auth collection with hidden field and NO allowHiddenFields (multi-match and add emailVisibility)",
			"demo4",
			"@collection.users.email > true || @request.auth.email > true",
			false,
			"",
		},
		{
			"system filters in a superuser auth collection with hidden field and allowHiddenFields (multi-match and add emailVisibility)",
			"demo4",
			"@collection.users.email > true || @request.auth.email > true",
			true,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"users\" \"__collection-users\" ON TRUE WHERE ((([[__collection-users.email]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__collection-users.email]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"users\" \"__mm-__collection-users\" ON TRUE WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) OR {:TEST} > TRUE)",
		},
		{
			"collection filter in a non-empty list rule collection",
			"demo4",
			"@collection.demo3.title > true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo3\" \"__collection-demo3\" ON TRUE WHERE ((([[__collection-demo3.id]] = '' OR [[__collection-demo3.id]] IS NULL) OR ({:TEST} IS DISTINCT FROM '' AND {:TEST} IS DISTINCT FROM {:TEST}))) AND (((([[__collection-demo3.title]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__collection-demo3.title]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"demo3\" \"__mm-__collection-demo3\" ON TRUE WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE))))))",
		},
		{
			"collection filter in a non-empty list rule collection (with allowHiddenFields)",
			"demo4",
			"@collection.demo3.title > true",
			true,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo3\" \"__collection-demo3\" ON TRUE WHERE ((([[__collection-demo3.title]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__collection-demo3.title]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"demo3\" \"__mm-__collection-demo3\" ON TRUE WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))))",
		},
		{
			"collection fields with :lower modifier",
			"demo1",
			"@request.body.rel_one:lower > true ||" +
				"@request.body.rel_many:lower > true ||" +
				"@request.body.rel_many.email:lower > true ||" +
				"text:lower > true ||" +
				"bool:lower > true ||" +
				"url:lower > true ||" +
				"select_one:lower > true ||" +
				"select_many:lower > true ||" +
				"file_one:lower > true ||" +
				"file_many:lower > true ||" +
				"number:lower > true ||" +
				"email:lower > true ||" +
				"datetime:lower > true ||" +
				"json:lower > true ||" +
				"rel_one:lower > true ||" +
				"rel_many:lower > true ||" +
				"rel_many.name:lower > true ||" +
				"created:lower > true",
			true,
			"SELECT DISTINCT \"demo1\".* FROM \"demo1\" LEFT JOIN \"users\" \"__data-users-rel_many\" ON [[__data-users-rel_many.id]] IN ({:p0}, {:p1}) LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo1.rel_many]]) = 'array' THEN [[demo1.rel_many]] WHEN [[demo1.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo1.rel_many]]) END) AS value) \"__je-demo1-rel_many\" ON TRUE LEFT JOIN \"users\" \"demo1-rel_many\" ON [[demo1-rel_many.id]] = [[__je-demo1-rel_many.value]] WHERE (LOWER({:TEST}) > TRUE OR LOWER({:TEST}) > TRUE OR ((LOWER([[__data-users-rel_many.email]]) > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT LOWER([[__mm-__data-users-rel_many.email]]) as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN \"users\" \"__mm-__data-users-rel_many\" ON [[__mm-__data-users-rel_many.id]] IN ({:p4}, {:p5}) WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) OR LOWER([[demo1.text]]) > TRUE OR LOWER([[demo1.bool]]) > TRUE OR LOWER([[demo1.url]]) > TRUE OR LOWER([[demo1.select_one]]) > TRUE OR LOWER([[demo1.select_many]]) > TRUE OR LOWER([[demo1.file_one]]) > TRUE OR LOWER([[demo1.file_many]]) > TRUE OR LOWER([[demo1.number]]) > TRUE OR LOWER([[demo1.email]]) > TRUE OR LOWER([[demo1.datetime]]) > TRUE OR LOWER(to_jsonb([[demo1.json]])) > TRUE OR LOWER([[demo1.rel_one]]) > TRUE OR LOWER([[demo1.rel_many]]) > TRUE OR ((LOWER([[demo1-rel_many.name]]) > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT LOWER([[__mm-demo1-rel_many.name]]) as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo1.rel_many]]) = 'array' THEN [[__mm-demo1.rel_many]] WHEN [[__mm-demo1.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo1.rel_many]]) END) AS value) \"__mm-demo1-rel_many-je\" ON TRUE LEFT JOIN \"users\" \"__mm-demo1-rel_many\" ON [[__mm-demo1-rel_many.id]] = [[__mm-demo1-rel_many-je.value]] WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) OR LOWER([[demo1.created]]) > TRUE)",
		},
		{
			"static @request fields with :lower modifier",
			"demo1",
			"@request.body.a:lower > true ||" +
				"@request.body.b:lower > true ||" +
				"@request.body.c:lower > true ||" +
				"@request.query.a:lower > true ||" +
				"@request.query.b:lower > true ||" +
				"@request.query.c:lower > true ||" +
				"@request.headers.a:lower > true ||" +
				"@request.headers.c:lower > true",
			false,
			"SELECT \"demo1\".* FROM \"demo1\" WHERE (NULL > TRUE OR LOWER({:TEST}) > TRUE OR NULL > TRUE OR LOWER({:TEST}) > TRUE OR LOWER({:TEST}) > TRUE OR NULL > TRUE OR LOWER({:TEST}) > TRUE OR NULL > TRUE)",
		},
		{
			"isset modifier",
			"demo1",
			"@request.body.a:isset > true ||" +
				"@request.body.b:isset > true ||" +
				"@request.body.c:isset > true ||" +
				"@request.query.a:isset > true ||" +
				"@request.query.b:isset > true ||" +
				"@request.query.c:isset > true ||" +
				"@request.headers.a:isset > true ||" +
				"@request.headers.c:isset > true",
			false,
			"SELECT \"demo1\".* FROM \"demo1\" WHERE (TRUE > TRUE OR TRUE > TRUE OR FALSE > TRUE OR TRUE > TRUE OR TRUE > TRUE OR FALSE > TRUE OR TRUE > TRUE OR FALSE > TRUE)",
		},
		{
			"@request.body.rel.* fields",
			"demo4",
			"@request.body.rel_one_cascade.title > true &&" +
				// reference the same as rel_one_cascade collection but should use a different join alias
				"@request.body.rel_one_no_cascade.title < true &&" +
				// different collection
				"@request.body.self_rel_many.title = true",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo3\" \"__data-demo3-rel_one_cascade\" ON [[__data-demo3-rel_one_cascade.id]]={:p0} LEFT JOIN \"demo3\" \"__data-demo3-rel_one_no_cascade\" ON [[__data-demo3-rel_one_no_cascade.id]]={:p1} LEFT JOIN \"demo4\" \"__data-demo4-self_rel_many\" ON [[__data-demo4-self_rel_many.id]]={:p2} WHERE (((([[__data-demo3-rel_one_cascade.id]] = '' OR [[__data-demo3-rel_one_cascade.id]] IS NULL) OR ({:TEST} IS DISTINCT FROM '' AND {:TEST} IS DISTINCT FROM {:TEST}))) AND ((([[__data-demo3-rel_one_no_cascade.id]] = '' OR [[__data-demo3-rel_one_no_cascade.id]] IS NULL) OR ({:TEST} IS DISTINCT FROM '' AND {:TEST} IS DISTINCT FROM {:TEST})))) AND (([[__data-demo3-rel_one_cascade.title]] > TRUE AND [[__data-demo3-rel_one_no_cascade.title]] < TRUE AND (([[__data-demo4-self_rel_many.title]] = TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__data-demo4-self_rel_many.title]] as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"demo4\" \"__mm-__data-demo4-self_rel_many\" ON [[__mm-__data-demo4-self_rel_many.id]]={:p13} WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] = TRUE))))))",
		},
		{
			"@request.body.arrayble:each fields",
			"demo1",
			"@request.body.select_one:each > true &&" +
				"@request.body.select_one:each ?< true &&" +
				"@request.body.select_many:each > true &&" +
				"@request.body.select_many:each ?< true &&" +
				"@request.body.file_one:each > true &&" +
				"@request.body.file_one:each ?< true &&" +
				"@request.body.file_many:each > true &&" +
				"@request.body.file_many:each ?< true &&" +
				"@request.body.rel_one:each > true &&" +
				"@request.body.rel_one:each ?< true &&" +
				"@request.body.rel_many:each > true &&" +
				"@request.body.rel_many:each ?< true",
			false,
			"SELECT DISTINCT \"demo1\".* FROM \"demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__dataEach_je-select_one\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__dataEach_je-select_many\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__dataEach_je-file_one\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__dataEach_je-file_many\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__dataEach_je-rel_one\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__dataEach_je-rel_many\" ON TRUE WHERE ([[__dataEach_je-select_one.value]] > TRUE AND [[__dataEach_je-select_one.value]] < TRUE AND (([[__dataEach_je-select_many.value]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__dataEach_je-select_many.value]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__mm-__dataEach_je-select_many\" ON TRUE WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) AND [[__dataEach_je-select_many.value]] < TRUE AND [[__dataEach_je-file_one.value]] > TRUE AND [[__dataEach_je-file_one.value]] < TRUE AND (([[__dataEach_je-file_many.value]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__dataEach_je-file_many.value]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__mm-__dataEach_je-file_many\" ON TRUE WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) AND [[__dataEach_je-file_many.value]] < TRUE AND [[__dataEach_je-rel_one.value]] > TRUE AND [[__dataEach_je-rel_one.value]] < TRUE AND (([[__dataEach_je-rel_many.value]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__dataEach_je-rel_many.value]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__mm-__dataEach_je-rel_many\" ON TRUE WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) AND [[__dataEach_je-rel_many.value]] < TRUE)",
		},
		{
			"regular arrayble:each fields",
			"view1",
			"select_one:each > true &&" +
				"select_one:each ?< true &&" +
				"select_many:each > true &&" +
				"select_many:each ?< true &&" +
				"file_one:each > true &&" +
				"file_one:each ?< true &&" +
				"file_many:each > true &&" +
				"file_many:each ?< true &&" +
				"rel_one:each > true &&" +
				"rel_one:each ?< true &&" +
				"rel_many:each > true &&" +
				"rel_many:each ?< true",
			false,
			"SELECT DISTINCT \"view1\".* FROM \"view1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[view1.select_one]] IS NULL OR [[view1.select_one]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[view1.select_one]]::text ~ '^\\s*[\\[{]' THEN [[view1.select_one]]::text::jsonb ELSE to_jsonb([[view1.select_one]]) END) = 'array' THEN CASE WHEN [[view1.select_one]]::text ~ '^\\s*[\\[{]' THEN [[view1.select_one]]::text::jsonb ELSE to_jsonb([[view1.select_one]]) END ELSE jsonb_build_array([[view1.select_one]]) END) AS value) \"__je-view1-select_one\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[view1.select_many]] IS NULL OR [[view1.select_many]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[view1.select_many]]::text ~ '^\\s*[\\[{]' THEN [[view1.select_many]]::text::jsonb ELSE to_jsonb([[view1.select_many]]) END) = 'array' THEN CASE WHEN [[view1.select_many]]::text ~ '^\\s*[\\[{]' THEN [[view1.select_many]]::text::jsonb ELSE to_jsonb([[view1.select_many]]) END ELSE jsonb_build_array([[view1.select_many]]) END) AS value) \"__je-view1-select_many\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[view1.file_one]] IS NULL OR [[view1.file_one]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[view1.file_one]]::text ~ '^\\s*[\\[{]' THEN [[view1.file_one]]::text::jsonb ELSE to_jsonb([[view1.file_one]]) END) = 'array' THEN CASE WHEN [[view1.file_one]]::text ~ '^\\s*[\\[{]' THEN [[view1.file_one]]::text::jsonb ELSE to_jsonb([[view1.file_one]]) END ELSE jsonb_build_array([[view1.file_one]]) END) AS value) \"__je-view1-file_one\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[view1.file_many]] IS NULL OR [[view1.file_many]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[view1.file_many]]::text ~ '^\\s*[\\[{]' THEN [[view1.file_many]]::text::jsonb ELSE to_jsonb([[view1.file_many]]) END) = 'array' THEN CASE WHEN [[view1.file_many]]::text ~ '^\\s*[\\[{]' THEN [[view1.file_many]]::text::jsonb ELSE to_jsonb([[view1.file_many]]) END ELSE jsonb_build_array([[view1.file_many]]) END) AS value) \"__je-view1-file_many\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[view1.rel_one]] IS NULL OR [[view1.rel_one]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[view1.rel_one]]::text ~ '^\\s*[\\[{]' THEN [[view1.rel_one]]::text::jsonb ELSE to_jsonb([[view1.rel_one]]) END) = 'array' THEN CASE WHEN [[view1.rel_one]]::text ~ '^\\s*[\\[{]' THEN [[view1.rel_one]]::text::jsonb ELSE to_jsonb([[view1.rel_one]]) END ELSE jsonb_build_array([[view1.rel_one]]) END) AS value) \"__je-view1-rel_one\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[view1.rel_many]] IS NULL OR [[view1.rel_many]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[view1.rel_many]]::text ~ '^\\s*[\\[{]' THEN [[view1.rel_many]]::text::jsonb ELSE to_jsonb([[view1.rel_many]]) END) = 'array' THEN CASE WHEN [[view1.rel_many]]::text ~ '^\\s*[\\[{]' THEN [[view1.rel_many]]::text::jsonb ELSE to_jsonb([[view1.rel_many]]) END ELSE jsonb_build_array([[view1.rel_many]]) END) AS value) \"__je-view1-rel_many\" ON TRUE WHERE ([[__je-view1-select_one.value]] > TRUE AND [[__je-view1-select_one.value]] < TRUE AND (([[__je-view1-select_many.value]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__je-__mm-view1-select_many.value]] as [[multiMatchValue]] FROM \"view1\" \"__mm-view1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[__mm-view1.select_many]] IS NULL OR [[__mm-view1.select_many]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[__mm-view1.select_many]]::text ~ '^\\s*[\\[{]' THEN [[__mm-view1.select_many]]::text::jsonb ELSE to_jsonb([[__mm-view1.select_many]]) END) = 'array' THEN CASE WHEN [[__mm-view1.select_many]]::text ~ '^\\s*[\\[{]' THEN [[__mm-view1.select_many]]::text::jsonb ELSE to_jsonb([[__mm-view1.select_many]]) END ELSE jsonb_build_array([[__mm-view1.select_many]]) END) AS value) \"__je-__mm-view1-select_many\" ON TRUE WHERE \"__mm-view1\".\"id\" = \"view1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) AND [[__je-view1-select_many.value]] < TRUE AND [[__je-view1-file_one.value]] > TRUE AND [[__je-view1-file_one.value]] < TRUE AND (([[__je-view1-file_many.value]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__je-__mm-view1-file_many.value]] as [[multiMatchValue]] FROM \"view1\" \"__mm-view1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[__mm-view1.file_many]] IS NULL OR [[__mm-view1.file_many]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[__mm-view1.file_many]]::text ~ '^\\s*[\\[{]' THEN [[__mm-view1.file_many]]::text::jsonb ELSE to_jsonb([[__mm-view1.file_many]]) END) = 'array' THEN CASE WHEN [[__mm-view1.file_many]]::text ~ '^\\s*[\\[{]' THEN [[__mm-view1.file_many]]::text::jsonb ELSE to_jsonb([[__mm-view1.file_many]]) END ELSE jsonb_build_array([[__mm-view1.file_many]]) END) AS value) \"__je-__mm-view1-file_many\" ON TRUE WHERE \"__mm-view1\".\"id\" = \"view1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) AND [[__je-view1-file_many.value]] < TRUE AND [[__je-view1-rel_one.value]] > TRUE AND [[__je-view1-rel_one.value]] < TRUE AND (([[__je-view1-rel_many.value]] > TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__je-__mm-view1-rel_many.value]] as [[multiMatchValue]] FROM \"view1\" \"__mm-view1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[__mm-view1.rel_many]] IS NULL OR [[__mm-view1.rel_many]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[__mm-view1.rel_many]]::text ~ '^\\s*[\\[{]' THEN [[__mm-view1.rel_many]]::text::jsonb ELSE to_jsonb([[__mm-view1.rel_many]]) END) = 'array' THEN CASE WHEN [[__mm-view1.rel_many]]::text ~ '^\\s*[\\[{]' THEN [[__mm-view1.rel_many]]::text::jsonb ELSE to_jsonb([[__mm-view1.rel_many]]) END ELSE jsonb_build_array([[__mm-view1.rel_many]]) END) AS value) \"__je-__mm-view1-rel_many\" ON TRUE WHERE \"__mm-view1\".\"id\" = \"view1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > TRUE)))) AND [[__je-view1-rel_many.value]] < TRUE)",
		},
		{
			"arrayble:each vs arrayble:each",
			"demo1",
			"select_one:each != select_many:each &&" +
				"select_many:each > select_one:each &&" +
				"select_many:each ?< select_one:each &&" +
				"select_many:each = @request.body.select_many:each",
			false,
			"SELECT DISTINCT \"demo1\".* FROM \"demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN [[demo1.select_one]] IS NULL OR [[demo1.select_one]]::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(CASE WHEN [[demo1.select_one]]::text ~ '^\\s*[\\[{]' THEN [[demo1.select_one]]::text::jsonb ELSE to_jsonb([[demo1.select_one]]) END) = 'array' THEN CASE WHEN [[demo1.select_one]]::text ~ '^\\s*[\\[{]' THEN [[demo1.select_one]]::text::jsonb ELSE to_jsonb([[demo1.select_one]]) END ELSE jsonb_build_array([[demo1.select_one]]) END) AS value) \"__je-demo1-select_one\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo1.select_many]]) = 'array' THEN [[demo1.select_many]] WHEN [[demo1.select_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo1.select_many]]) END) AS value) \"__je-demo1-select_many\" ON TRUE LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__dataEach_je-select_many\" ON TRUE WHERE (((COALESCE([[__je-demo1-select_one.value]], '') IS DISTINCT FROM COALESCE([[__je-demo1-select_many.value]], '')) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__je-__mm-demo1-select_many.value]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo1.select_many]]) = 'array' THEN [[__mm-demo1.select_many]] WHEN [[__mm-demo1.select_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo1.select_many]]) END) AS value) \"__je-__mm-demo1-select_many\" ON TRUE WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__smTEST}} WHERE NOT (COALESCE([[__je-demo1-select_one.value]], '') IS DISTINCT FROM COALESCE([[__smTEST.multiMatchValue]], ''))))) AND (([[__je-demo1-select_many.value]] > [[__je-demo1-select_one.value]]) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__je-__mm-demo1-select_many.value]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo1.select_many]]) = 'array' THEN [[__mm-demo1.select_many]] WHEN [[__mm-demo1.select_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo1.select_many]]) END) AS value) \"__je-__mm-demo1-select_many\" ON TRUE WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] > [[__je-demo1-select_one.value]])))) AND [[__je-demo1-select_many.value]] < [[__je-demo1-select_one.value]] AND (([[__je-demo1-select_many.value]] = [[__dataEach_je-select_many.value]]) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__je-__mm-demo1-select_many.value]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo1.select_many]]) = 'array' THEN [[__mm-demo1.select_many]] WHEN [[__mm-demo1.select_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo1.select_many]]) END) AS value) \"__je-__mm-demo1-select_many\" ON TRUE WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__mlTEST}} LEFT JOIN (SELECT [[__mm-__dataEach_je-select_many.value]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CAST({:TEST} AS jsonb)) AS value) \"__mm-__dataEach_je-select_many\" ON TRUE WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__mrTEST}} ON TRUE WHERE NOT (COALESCE([[__mlTEST.multiMatchValue]], '') = COALESCE([[__mrTEST.multiMatchValue]], ''))))))",
		},
		{
			"mixed multi-match vs multi-match in superuser only collections",
			"demo1",
			"rel_many.rel.active != rel_many.name &&" +
				"rel_many.rel.active ?= rel_many.name &&" +
				"rel_many.rel.title ~ rel_one.email &&" +
				"@collection.demo2.active = rel_many.rel.active &&" +
				"@collection.demo2.active ?= rel_many.rel.active &&" +
				"rel_many.verified > @request.body.rel_many.verified",
			false,
			"",
		},
		{
			"mixed multi-match vs multi-match in superuser only collections (with allowHiddenFields)",
			"demo1",
			"rel_many.rel.active != rel_many.name &&" +
				"rel_many.rel.active ?= rel_many.name &&" +
				"rel_many.rel.title ~ rel_one.email &&" +
				"@collection.demo2.active = rel_many.rel.active &&" +
				"@collection.demo2.active ?= rel_many.rel.active &&" +
				"rel_many.verified > @request.body.rel_many.verified",
			true,
			"SELECT DISTINCT \"demo1\".* FROM \"demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo1.rel_many]]) = 'array' THEN [[demo1.rel_many]] WHEN [[demo1.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo1.rel_many]]) END) AS value) \"__je-demo1-rel_many\" ON TRUE LEFT JOIN \"users\" \"demo1-rel_many\" ON [[demo1-rel_many.id]] = [[__je-demo1-rel_many.value]] LEFT JOIN \"demo2\" \"demo1-rel_many-rel\" ON [[demo1-rel_many-rel.id]] = [[demo1-rel_many.rel]] LEFT JOIN \"demo1\" \"demo1-rel_one\" ON [[demo1-rel_one.id]] = [[demo1.rel_one]] LEFT JOIN \"demo2\" \"__collection-demo2\" ON TRUE LEFT JOIN \"users\" \"__data-users-rel_many\" ON [[__data-users-rel_many.id]] IN ({:p0}, {:p1}) WHERE (((COALESCE([[demo1-rel_many-rel.active]], '') IS DISTINCT FROM COALESCE([[demo1-rel_many.name]], '')) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo1-rel_many-rel.active]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo1.rel_many]]) = 'array' THEN [[__mm-demo1.rel_many]] WHEN [[__mm-demo1.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo1.rel_many]]) END) AS value) \"__mm-demo1-rel_many-je\" ON TRUE LEFT JOIN \"users\" \"__mm-demo1-rel_many\" ON [[__mm-demo1-rel_many.id]] = [[__mm-demo1-rel_many-je.value]] LEFT JOIN \"demo2\" \"__mm-demo1-rel_many-rel\" ON [[__mm-demo1-rel_many-rel.id]] = [[__mm-demo1-rel_many.rel]] WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__mlTEST}} LEFT JOIN (SELECT [[__mm-demo1-rel_many.name]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo1.rel_many]]) = 'array' THEN [[__mm-demo1.rel_many]] WHEN [[__mm-demo1.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo1.rel_many]]) END) AS value) \"__mm-demo1-rel_many-je\" ON TRUE LEFT JOIN \"users\" \"__mm-demo1-rel_many\" ON [[__mm-demo1-rel_many.id]] = [[__mm-demo1-rel_many-je.value]] WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__mrTEST}} ON TRUE WHERE NOT (COALESCE([[__mlTEST.multiMatchValue]], '') IS DISTINCT FROM COALESCE([[__mrTEST.multiMatchValue]], ''))))) AND COALESCE([[demo1-rel_many-rel.active]], '') = COALESCE([[demo1-rel_many.name]], '') AND (([[demo1-rel_many-rel.title]] ILIKE ('%' || [[demo1-rel_one.email]] || '%') ESCAPE '\\') AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo1-rel_many-rel.title]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo1.rel_many]]) = 'array' THEN [[__mm-demo1.rel_many]] WHEN [[__mm-demo1.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo1.rel_many]]) END) AS value) \"__mm-demo1-rel_many-je\" ON TRUE LEFT JOIN \"users\" \"__mm-demo1-rel_many\" ON [[__mm-demo1-rel_many.id]] = [[__mm-demo1-rel_many-je.value]] LEFT JOIN \"demo2\" \"__mm-demo1-rel_many-rel\" ON [[__mm-demo1-rel_many-rel.id]] = [[__mm-demo1-rel_many.rel]] WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] ILIKE ('%' || [[demo1-rel_one.email]] || '%') ESCAPE '\\')))) AND ((COALESCE([[__collection-demo2.active]], '') = COALESCE([[demo1-rel_many-rel.active]], '')) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-__collection-demo2.active]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN \"demo2\" \"__mm-__collection-demo2\" ON TRUE WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__mlTEST}} LEFT JOIN (SELECT [[__mm-demo1-rel_many-rel.active]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo1.rel_many]]) = 'array' THEN [[__mm-demo1.rel_many]] WHEN [[__mm-demo1.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo1.rel_many]]) END) AS value) \"__mm-demo1-rel_many-je\" ON TRUE LEFT JOIN \"users\" \"__mm-demo1-rel_many\" ON [[__mm-demo1-rel_many.id]] = [[__mm-demo1-rel_many-je.value]] LEFT JOIN \"demo2\" \"__mm-demo1-rel_many-rel\" ON [[__mm-demo1-rel_many-rel.id]] = [[__mm-demo1-rel_many.rel]] WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__mrTEST}} ON TRUE WHERE NOT (COALESCE([[__mlTEST.multiMatchValue]], '') = COALESCE([[__mrTEST.multiMatchValue]], ''))))) AND COALESCE([[__collection-demo2.active]], '') = COALESCE([[demo1-rel_many-rel.active]], '') AND (([[demo1-rel_many.verified]] > [[__data-users-rel_many.verified]]) AND (NOT EXISTS (SELECT 1 FROM (SELECT [[__mm-demo1-rel_many.verified]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo1.rel_many]]) = 'array' THEN [[__mm-demo1.rel_many]] WHEN [[__mm-demo1.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo1.rel_many]]) END) AS value) \"__mm-demo1-rel_many-je\" ON TRUE LEFT JOIN \"users\" \"__mm-demo1-rel_many\" ON [[__mm-demo1-rel_many.id]] = [[__mm-demo1-rel_many-je.value]] WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__mlTEST}} LEFT JOIN (SELECT [[__mm-__data-users-rel_many.verified]] as [[multiMatchValue]] FROM \"demo1\" \"__mm-demo1\" LEFT JOIN \"users\" \"__mm-__data-users-rel_many\" ON [[__mm-__data-users-rel_many.id]] IN ({:p2}, {:p3}) WHERE \"__mm-demo1\".\"id\" = \"demo1\".\"id\") {{__mrTEST}} ON TRUE WHERE NOT ([[__mlTEST.multiMatchValue]] > [[__mrTEST.multiMatchValue]])))))",
		},
		{
			"@request.body.arrayable:length fields",
			"demo1",
			"@request.body.select_one:length > 1 &&" +
				"@request.body.select_one:length ?> 2 &&" +
				"@request.body.select_many:length < 3 &&" +
				"@request.body.select_many:length ?> 4 &&" +
				"@request.body.rel_one:length = 5 &&" +
				"@request.body.rel_one:length ?= 6 &&" +
				"@request.body.rel_many:length != 7 &&" +
				"@request.body.rel_many:length ?!= 8 &&" +
				"@request.body.file_one:length = 9 &&" +
				"@request.body.file_one:length ?= 0 &&" +
				"@request.body.file_many:length != 1 &&" +
				"@request.body.file_many:length ?!= 2",
			false,
			"SELECT \"demo1\".* FROM \"demo1\" WHERE (0 > {:TEST} AND 0 > {:TEST} AND 2 < {:TEST} AND 2 > {:TEST} AND 1 = {:TEST} AND 1 = {:TEST} AND 2 IS DISTINCT FROM {:TEST} AND 2 IS DISTINCT FROM {:TEST} AND 1 = {:TEST} AND 1 = {:TEST} AND 3 IS DISTINCT FROM {:TEST} AND 3 IS DISTINCT FROM {:TEST})",
		},
		{
			"regular arrayable:length fields",
			"demo4",
			"@request.body.self_rel_one.self_rel_many:length > 1 &&" +
				"@request.body.self_rel_one.self_rel_many:length ?> 2 &&" +
				"@request.body.rel_many_cascade.files:length ?< 3 &&" +
				"@request.body.rel_many_cascade.files:length < 4 &&" +
				"@request.body.rel_one_cascade.files:length < 4.1 &&" + // to ensure that the join to the same as above table will be aliased
				"self_rel_one.self_rel_many:length = 5 &&" +
				"self_rel_one.self_rel_many:length ?= 6 &&" +
				"self_rel_one.rel_many_cascade.files:length != 7 &&" +
				"self_rel_one.rel_many_cascade.files:length ?!= 8",
			true,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN \"demo4\" \"__data-demo4-self_rel_one\" ON [[__data-demo4-self_rel_one.id]]={:p0} LEFT JOIN \"demo3\" \"__data-demo3-rel_many_cascade\" ON [[__data-demo3-rel_many_cascade.id]] IN ({:p1}, {:p2}) LEFT JOIN \"demo3\" \"__data-demo3-rel_one_cascade\" ON [[__data-demo3-rel_one_cascade.id]]={:p3} LEFT JOIN \"demo4\" \"demo4-self_rel_one\" ON [[demo4-self_rel_one.id]] = [[demo4.self_rel_one]] LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4-self_rel_one.rel_many_cascade]]) = 'array' THEN [[demo4-self_rel_one.rel_many_cascade]] WHEN [[demo4-self_rel_one.rel_many_cascade]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4-self_rel_one.rel_many_cascade]]) END) AS value) \"__je-demo4-self_rel_one-rel_many_cascade\" ON TRUE LEFT JOIN \"demo3\" \"demo4-self_rel_one-rel_many_cascade\" ON [[demo4-self_rel_one-rel_many_cascade.id]] = [[__je-demo4-self_rel_one-rel_many_cascade.value]] WHERE (jsonb_array_length(CASE WHEN jsonb_typeof([[__data-demo4-self_rel_one.self_rel_many]]) = 'array' THEN [[__data-demo4-self_rel_one.self_rel_many]] WHEN [[__data-demo4-self_rel_one.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__data-demo4-self_rel_one.self_rel_many]]) END) > {:TEST} AND jsonb_array_length(CASE WHEN jsonb_typeof([[__data-demo4-self_rel_one.self_rel_many]]) = 'array' THEN [[__data-demo4-self_rel_one.self_rel_many]] WHEN [[__data-demo4-self_rel_one.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__data-demo4-self_rel_one.self_rel_many]]) END) > {:TEST} AND jsonb_array_length(CASE WHEN jsonb_typeof([[__data-demo3-rel_many_cascade.files]]) = 'array' THEN [[__data-demo3-rel_many_cascade.files]] WHEN [[__data-demo3-rel_many_cascade.files]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__data-demo3-rel_many_cascade.files]]) END) < {:TEST} AND ((jsonb_array_length(CASE WHEN jsonb_typeof([[__data-demo3-rel_many_cascade.files]]) = 'array' THEN [[__data-demo3-rel_many_cascade.files]] WHEN [[__data-demo3-rel_many_cascade.files]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__data-demo3-rel_many_cascade.files]]) END) < {:TEST}) AND (NOT EXISTS (SELECT 1 FROM (SELECT jsonb_array_length(CASE WHEN jsonb_typeof([[__mm-__data-demo3-rel_many_cascade.files]]) = 'array' THEN [[__mm-__data-demo3-rel_many_cascade.files]] WHEN [[__mm-__data-demo3-rel_many_cascade.files]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-__data-demo3-rel_many_cascade.files]]) END) as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"demo3\" \"__mm-__data-demo3-rel_many_cascade\" ON [[__mm-__data-demo3-rel_many_cascade.id]] IN ({:p8}, {:p9}) WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] < {:TEST})))) AND jsonb_array_length(CASE WHEN jsonb_typeof([[__data-demo3-rel_one_cascade.files]]) = 'array' THEN [[__data-demo3-rel_one_cascade.files]] WHEN [[__data-demo3-rel_one_cascade.files]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__data-demo3-rel_one_cascade.files]]) END) < {:TEST} AND jsonb_array_length(CASE WHEN jsonb_typeof([[demo4-self_rel_one.self_rel_many]]) = 'array' THEN [[demo4-self_rel_one.self_rel_many]] WHEN [[demo4-self_rel_one.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4-self_rel_one.self_rel_many]]) END) = {:TEST} AND jsonb_array_length(CASE WHEN jsonb_typeof([[demo4-self_rel_one.self_rel_many]]) = 'array' THEN [[demo4-self_rel_one.self_rel_many]] WHEN [[demo4-self_rel_one.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4-self_rel_one.self_rel_many]]) END) = {:TEST} AND ((jsonb_array_length(CASE WHEN jsonb_typeof([[demo4-self_rel_one-rel_many_cascade.files]]) = 'array' THEN [[demo4-self_rel_one-rel_many_cascade.files]] WHEN [[demo4-self_rel_one-rel_many_cascade.files]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4-self_rel_one-rel_many_cascade.files]]) END) IS DISTINCT FROM {:TEST}) AND (NOT EXISTS (SELECT 1 FROM (SELECT jsonb_array_length(CASE WHEN jsonb_typeof([[__mm-demo4-self_rel_one-rel_many_cascade.files]]) = 'array' THEN [[__mm-demo4-self_rel_one-rel_many_cascade.files]] WHEN [[__mm-demo4-self_rel_one-rel_many_cascade.files]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4-self_rel_one-rel_many_cascade.files]]) END) as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_one\" ON [[__mm-demo4-self_rel_one.id]] = [[__mm-demo4.self_rel_one]] LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4-self_rel_one.rel_many_cascade]]) = 'array' THEN [[__mm-demo4-self_rel_one.rel_many_cascade]] WHEN [[__mm-demo4-self_rel_one.rel_many_cascade]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4-self_rel_one.rel_many_cascade]]) END) AS value) \"__mm-demo4-self_rel_one-rel_many_cascade-je\" ON TRUE LEFT JOIN \"demo3\" \"__mm-demo4-self_rel_one-rel_many_cascade\" ON [[__mm-demo4-self_rel_one-rel_many_cascade.id]] = [[__mm-demo4-self_rel_one-rel_many_cascade-je.value]] WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] IS DISTINCT FROM {:TEST})))) AND jsonb_array_length(CASE WHEN jsonb_typeof([[demo4-self_rel_one-rel_many_cascade.files]]) = 'array' THEN [[demo4-self_rel_one-rel_many_cascade.files]] WHEN [[demo4-self_rel_one-rel_many_cascade.files]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4-self_rel_one-rel_many_cascade.files]]) END) IS DISTINCT FROM {:TEST})",
		},
		{
			"request body :changed modifier with non-existing collection field",
			"demo1",
			"@request.body.a:changed > 1",
			true,
			"",
		},
		{
			"regular body :changed modifier",
			"demo1",
			"@request.body.number:changed = false &&" +
				"@request.body.email:changed = true &&" +
				"@request.body.number:changed = @request.body.select_many:changed",
			true,
			"SELECT \"demo1\".* FROM \"demo1\" WHERE ((TRUE = TRUE AND {:TEST} IS DISTINCT FROM [[demo1.number]]) IS NOT DISTINCT FROM FALSE AND (FALSE = TRUE AND ('' IS DISTINCT FROM [[demo1.email]] AND [[demo1.email]] IS NOT NULL)) IS NOT DISTINCT FROM TRUE AND (TRUE = TRUE AND {:TEST} IS DISTINCT FROM [[demo1.number]]) IS NOT DISTINCT FROM (TRUE = TRUE AND {:TEST} IS DISTINCT FROM [[demo1.select_many]]))",
		},
		{
			"json_extract and json_array_length COALESCE equal normalizations",
			"demo4",
			"json_object.a.b = '' && self_rel_many:length != 2 && json_object.a.b > 3 && self_rel_many:length <= 4",
			false,
			"SELECT \"demo4\".* FROM \"demo4\" WHERE (([[demo4.json_object]] #>> ARRAY['a','b']) IS NOT DISTINCT FROM {:TEST} AND jsonb_array_length(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) IS DISTINCT FROM {:TEST} AND CAST(([[demo4.json_object]] #>> ARRAY['a','b']) AS NUMERIC) > CAST({:TEST} AS DOUBLE PRECISION) AND jsonb_array_length(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) <= {:TEST})",
		},
		{
			"json field equal normalization checks",
			"demo4",
			"json_object = '' || json_object != '' || '' = json_object || '' != json_object ||" +
				"json_object = null || json_object != null || null = json_object || null != json_object ||" +
				"json_object = true || json_object != true || true = json_object || true != json_object ||" +
				"json_object = json_object || json_object != json_object ||" +
				"json_object = title || title != json_object ||" +
				// multimatch expressions
				"self_rel_many.json_object = '' || null = self_rel_many.json_object ||" +
				"self_rel_many.json_object = self_rel_many.json_object",
			false,
			"SELECT DISTINCT \"demo4\".* FROM \"demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo4.self_rel_many]]) = 'array' THEN [[demo4.self_rel_many]] WHEN [[demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo4.self_rel_many]]) END) AS value) \"__je-demo4-self_rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo4-self_rel_many\" ON [[demo4-self_rel_many.id]] = [[__je-demo4-self_rel_many.value]] WHERE (to_jsonb([[demo4.json_object]]) IS NOT DISTINCT FROM {:TEST} OR to_jsonb([[demo4.json_object]]) IS DISTINCT FROM {:TEST} OR {:TEST} IS NOT DISTINCT FROM to_jsonb([[demo4.json_object]]) OR {:TEST} IS DISTINCT FROM to_jsonb([[demo4.json_object]]) OR to_jsonb([[demo4.json_object]]) IS NULL OR to_jsonb([[demo4.json_object]]) IS NOT NULL OR NULL IS NOT DISTINCT FROM to_jsonb([[demo4.json_object]]) OR NULL IS DISTINCT FROM to_jsonb([[demo4.json_object]]) OR to_jsonb([[demo4.json_object]]) IS NOT DISTINCT FROM TRUE OR to_jsonb([[demo4.json_object]]) IS DISTINCT FROM TRUE OR TRUE IS NOT DISTINCT FROM to_jsonb([[demo4.json_object]]) OR TRUE IS DISTINCT FROM to_jsonb([[demo4.json_object]]) OR to_jsonb([[demo4.json_object]]) IS NOT DISTINCT FROM to_jsonb([[demo4.json_object]]) OR to_jsonb([[demo4.json_object]]) IS DISTINCT FROM to_jsonb([[demo4.json_object]]) OR to_jsonb([[demo4.json_object]]) IS NOT DISTINCT FROM [[demo4.title]] OR [[demo4.title]] IS DISTINCT FROM to_jsonb([[demo4.json_object]]) OR ((to_jsonb([[demo4-self_rel_many.json_object]]) IS NOT DISTINCT FROM {:TEST}) AND (NOT EXISTS (SELECT 1 FROM (SELECT to_jsonb([[__mm-demo4-self_rel_many.json_object]]) as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4.self_rel_many]]) = 'array' THEN [[__mm-demo4.self_rel_many]] WHEN [[__mm-demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4.self_rel_many]]) END) AS value) \"__mm-demo4-self_rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many\" ON [[__mm-demo4-self_rel_many.id]] = [[__mm-demo4-self_rel_many-je.value]] WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] IS NOT DISTINCT FROM {:TEST})))) OR ((NULL IS NOT DISTINCT FROM to_jsonb([[demo4-self_rel_many.json_object]])) AND (NOT EXISTS (SELECT 1 FROM (SELECT to_jsonb([[__mm-demo4-self_rel_many.json_object]]) as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4.self_rel_many]]) = 'array' THEN [[__mm-demo4.self_rel_many]] WHEN [[__mm-demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4.self_rel_many]]) END) AS value) \"__mm-demo4-self_rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many\" ON [[__mm-demo4-self_rel_many.id]] = [[__mm-demo4-self_rel_many-je.value]] WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__smTEST}} WHERE NOT (NULL IS NOT DISTINCT FROM [[__smTEST.multiMatchValue]])))) OR ((to_jsonb([[demo4-self_rel_many.json_object]]) IS NOT DISTINCT FROM to_jsonb([[demo4-self_rel_many.json_object]])) AND (NOT EXISTS (SELECT 1 FROM (SELECT to_jsonb([[__mm-demo4-self_rel_many.json_object]]) as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4.self_rel_many]]) = 'array' THEN [[__mm-demo4.self_rel_many]] WHEN [[__mm-demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4.self_rel_many]]) END) AS value) \"__mm-demo4-self_rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many\" ON [[__mm-demo4-self_rel_many.id]] = [[__mm-demo4-self_rel_many-je.value]] WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__mlTEST}} LEFT JOIN (SELECT to_jsonb([[__mm-demo4-self_rel_many.json_object]]) as [[multiMatchValue]] FROM \"demo4\" \"__mm-demo4\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo4.self_rel_many]]) = 'array' THEN [[__mm-demo4.self_rel_many]] WHEN [[__mm-demo4.self_rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo4.self_rel_many]]) END) AS value) \"__mm-demo4-self_rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo4-self_rel_many\" ON [[__mm-demo4-self_rel_many.id]] = [[__mm-demo4-self_rel_many-je.value]] WHERE \"__mm-demo4\".\"id\" = \"demo4\".\"id\") {{__mrTEST}} ON TRUE WHERE NOT ([[__mlTEST.multiMatchValue]] IS NOT DISTINCT FROM [[__mrTEST.multiMatchValue]])))))",
		},
		{
			"geoPoint props access",
			"view1",
			"point = '' || point.lat > 1 || point.lon < 2 || point.something > 3",
			false,
			"SELECT \"view1\".* FROM \"view1\" WHERE (([[view1.point]] = '' OR [[view1.point]] IS NULL) OR CAST((CASE WHEN [[view1.point]]::text ~ '^\\s*[\\[{]' THEN [[view1.point]]::text::jsonb ELSE to_jsonb([[view1.point]]) END #>> ARRAY['lat']) AS NUMERIC) > CAST({:TEST} AS DOUBLE PRECISION) OR CAST((CASE WHEN [[view1.point]]::text ~ '^\\s*[\\[{]' THEN [[view1.point]]::text::jsonb ELSE to_jsonb([[view1.point]]) END #>> ARRAY['lon']) AS NUMERIC) < CAST({:TEST} AS DOUBLE PRECISION) OR CAST((CASE WHEN [[view1.point]]::text ~ '^\\s*[\\[{]' THEN [[view1.point]]::text::jsonb ELSE to_jsonb([[view1.point]]) END #>> ARRAY['something']) AS NUMERIC) > CAST({:TEST} AS DOUBLE PRECISION))",
		},
		{
			"strftime with fixed string as time-value against known empty value (null normalizations)",
			"demo5",
			"strftime('%Y-%m', '2026-01-01') = ''",
			false,
			"SELECT \"demo5\".* FROM \"demo5\" WHERE ((to_char((CAST({:TEST} AS timestamptz))::timestamptz, {:TEST}) = '' OR to_char((CAST({:TEST} AS timestamptz))::timestamptz, {:TEST}) IS NULL))",
		},
		{
			"strftime without multi-match",
			"demo5",
			"strftime('%Y-%m', rel_one.created) = true",
			false,
			"SELECT DISTINCT \"demo5\".* FROM \"demo5\" LEFT JOIN \"demo4\" \"demo5-rel_one\" ON [[demo5-rel_one.id]] = [[demo5.rel_one]] WHERE to_char((CAST([[demo5-rel_one.created]] AS timestamptz))::timestamptz, {:TEST}) = TRUE",
		},
		{
			"strftime with multi-match",
			"demo5",
			"strftime('%Y-%m', rel_many.created) = true",
			false,
			"SELECT DISTINCT \"demo5\".* FROM \"demo5\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[demo5.rel_many]]) = 'array' THEN [[demo5.rel_many]] WHEN [[demo5.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[demo5.rel_many]]) END) AS value) \"__je-demo5-rel_many\" ON TRUE LEFT JOIN \"demo4\" \"demo5-rel_many\" ON [[demo5-rel_many.id]] = [[__je-demo5-rel_many.value]] WHERE (((to_char((CAST([[demo5-rel_many.created]] AS timestamptz))::timestamptz, {:TEST}) = TRUE) AND (NOT EXISTS (SELECT 1 FROM (SELECT to_char((to_timestamp([[__mm-demo5-rel_many.created]], 'YYYY-MM-DD HH24:MI:SS'))::timestamptz, {:TEST}) as [[multiMatchValue]] FROM \"demo5\" \"__mm-demo5\" LEFT JOIN LATERAL (SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof([[__mm-demo5.rel_many]]) = 'array' THEN [[__mm-demo5.rel_many]] WHEN [[__mm-demo5.rel_many]] IS NULL THEN '[]'::jsonb ELSE jsonb_build_array([[__mm-demo5.rel_many]]) END) AS value) \"__mm-demo5-rel_many-je\" ON TRUE LEFT JOIN \"demo4\" \"__mm-demo5-rel_many\" ON [[__mm-demo5-rel_many.id]] = [[__mm-demo5-rel_many-je.value]] WHERE \"__mm-demo5\".\"id\" = \"demo5\".\"id\") {{__smTEST}} WHERE NOT ([[__smTEST.multiMatchValue]] = TRUE)))))",
		},
	}

	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			collection, err := app.FindCollectionByNameOrId(s.collectionIdOrName)
			if err != nil {
				t.Fatalf("Failed to load collection %s: %v", s.collectionIdOrName, err)
			}

			expectError := s.expectQuery == ""

			query := app.RecordQuery(collection)

			r := core.NewRecordFieldResolver(app, collection, requestInfo, s.allowHiddenFields)

			expr, err := search.FilterData(s.rule).BuildExpr(r)
			hasErr := err != nil
			if hasErr != expectError {
				t.Fatalf("BuildExpr failed: expected hasErr %v, got %v (%v)", expectError, hasErr, err)
			}

			err = r.UpdateQuery(query)
			hasErr = err != nil
			if hasErr && expectError {
				t.Fatalf("UpdateQuery failed: expected hasErr %v, got %v (%v)", expectError, hasErr, err)
			}

			if expectError {
				return
			}

			rawQuery := query.AndWhere(expr).Build().SQL()

			// replace TEST placeholder with .+ regex pattern
			expectQuery := strings.ReplaceAll(
				"^"+regexp.QuoteMeta(s.expectQuery)+"$",
				"TEST",
				`\w+`,
			)

			if !list.ExistInSliceWithRegex(rawQuery, []string{expectQuery}) {
				t.Fatalf("Expected query\n %v \ngot:\n %v", expectQuery, rawQuery)
			}
		})
	}
}

func TestRecordFieldResolverResolveCollectionFields(t *testing.T) {
	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	collection, err := app.FindCollectionByNameOrId("demo4")
	if err != nil {
		t.Fatal(err)
	}

	authRecord, err := app.FindRecordById("users", "4q1xlclmfloku33")
	if err != nil {
		t.Fatal(err)
	}

	requestInfo := &core.RequestInfo{
		Auth: authRecord,
	}

	r := core.NewRecordFieldResolver(app, collection, requestInfo, true)

	scenarios := []struct {
		fieldName   string
		expectError bool
		expectName  string
	}{
		{"", true, ""},
		{" ", true, ""},
		{"unknown", true, ""},
		{"invalid format", true, ""},
		{"id", false, "[[demo4.id]]"},
		{"created", false, "[[demo4.created]]"},
		{"updated", false, "[[demo4.updated]]"},
		{"title", false, "[[demo4.title]]"},
		{"title.test", true, ""},
		{"self_rel_many", false, "[[demo4.self_rel_many]]"},
		{"self_rel_many.", true, ""},
		{"self_rel_many.unknown", true, ""},
		{"self_rel_many.title", false, "[[demo4-self_rel_many.title]]"},
		{"self_rel_many.self_rel_one.self_rel_many.title", false, "[[demo4-self_rel_many-self_rel_one-self_rel_many.title]]"},

		// max relations limit
		{"self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.id", false, "[[demo4-self_rel_many-self_rel_many-self_rel_man-e98861977e3ed0c0.id]]"},
		{"self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.self_rel_many.id", true, ""},

		// back relations
		{"rel_one_cascade.demo4_via_title.id", true, ""},        // not a relation field
		{"rel_one_cascade.demo4_via_self_rel_one.id", true, ""}, // relation field but to a different collection
		{"rel_one_cascade.demo4_via_rel_one_cascade.id", false, "[[demo4-rel_one_cascade-demo4_via_rel_one_cascade.id]]"},
		{"rel_one_cascade.demo4_via_rel_one_cascade.rel_one_cascade.demo4_via_rel_one_cascade.id", false, "[[demo4-rel_one_cascade-demo4_via_rel_one_cascad-c46faabc985d5e8b.id]]"},

		// json_extract
		{"json_array.0", false, "(CASE WHEN json_valid([[demo4.json_array]]) THEN JSON_EXTRACT([[demo4.json_array]], '$[0]') ELSE JSON_EXTRACT(json_object('pb', [[demo4.json_array]]), '$.pb[0]') END)"},
		{"json_object.a.b.c", false, "(CASE WHEN json_valid([[demo4.json_object]]) THEN JSON_EXTRACT([[demo4.json_object]], '$.a.b.c') ELSE JSON_EXTRACT(json_object('pb', [[demo4.json_object]]), '$.pb.a.b.c') END)"},

		// max relations limit shouldn't apply for json paths
		{"json_object.a.b.c.e.f.g.h.i.j.k.l.m.n.o.p", false, "(CASE WHEN json_valid([[demo4.json_object]]) THEN JSON_EXTRACT([[demo4.json_object]], '$.a.b.c.e.f.g.h.i.j.k.l.m.n.o.p') ELSE JSON_EXTRACT(json_object('pb', [[demo4.json_object]]), '$.pb.a.b.c.e.f.g.h.i.j.k.l.m.n.o.p') END)"},

		// @request.auth relation join
		{"@request.auth.rel.title", false, "[[__auth-users-rel.title]]"},
		{"@request.auth.demo1_via_rel_many.id", false, "[[__auth-users-demo1_via_rel_many.id]]"},
		{"@request.auth.rel.missing", false, "NULL"},
		{"@request.auth.missing_via_rel", false, "NULL"},
		{"@request.auth.demo1_via_file_one.id", false, "NULL"}, // not a relation field
		{"@request.auth.demo1_via_rel_one.id", false, "NULL"},  // relation field but to a different collection

		// @collection fields
		{"@collect", true, ""},
		{"collection.demo4.title", true, ""},
		{"@collection", true, ""},
		{"@collection.unknown", true, ""},
		{"@collection.demo2", true, ""},
		{"@collection.demo2.", true, ""},
		{"@collection.demo2:someAlias", true, ""},
		{"@collection.demo2:someAlias.", true, ""},
		{"@collection.demo2.title", false, "[[__collection-demo2.title]]"},
		{"@collection.demo2:someAlias.title", false, "[[__collection_alias-someAlias.title]]"},
		{"@collection.demo4.id", false, "[[__collection-demo4.id]]"},
		{"@collection.demo4.created", false, "[[__collection-demo4.created]]"},
		{"@collection.demo4.updated", false, "[[__collection-demo4.updated]]"},
		{"@collection.demo4.self_rel_many.missing", true, ""},
		{"@collection.demo4.self_rel_many.self_rel_one.self_rel_many.self_rel_one.title", false, "[[__collection-demo4-self_rel_many-self_rel_one--b0e97b1defb9bab5.title]]"},
	}

	for _, s := range scenarios {
		t.Run(s.fieldName, func(t *testing.T) {
			r, err := r.Resolve(s.fieldName)

			hasErr := err != nil
			if hasErr != s.expectError {
				t.Fatalf("Expected hasErr %v, got %v (%v)", s.expectError, hasErr, err)
			}

			if hasErr {
				return
			}

			if strings.HasPrefix(s.fieldName, "json_") && strings.Contains(s.fieldName, ".") {
				parts := strings.SplitN(s.fieldName, ".", 2)
				s.expectName = dbutils.JSONBExtractPostgres("demo4."+parts[0], parts[1])
			}
			if r.Identifier != s.expectName {
				t.Fatalf("Expected r.Identifier\n%q\ngot\n%q", s.expectName, r.Identifier)
			}

			// params should be empty for non @request fields
			if len(r.Params) != 0 {
				t.Fatalf("Expected 0 r.Params, got\n%v", r.Params)
			}
		})
	}
}

func TestRecordFieldResolverResolveStaticRequestInfoFields(t *testing.T) {
	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	collection, err := app.FindCollectionByNameOrId("demo1")
	if err != nil {
		t.Fatal(err)
	}

	authRecord, err := app.FindRecordById("users", "4q1xlclmfloku33")
	if err != nil {
		t.Fatal(err)
	}

	requestInfo := &core.RequestInfo{
		Context: "ctx",
		Method:  "get",
		Query: map[string]string{
			"a": "123",
		},
		Body: map[string]any{
			"number":          "10",
			"number_unknown":  "20",
			"raw_json_obj":    types.JSONRaw(`{"a":123}`),
			"raw_json_arr1":   types.JSONRaw(`[123, 456]`),
			"raw_json_arr2":   types.JSONRaw(`[{"a":123},{"b":456}]`),
			"raw_json_simple": types.JSONRaw(`123`),
			"b":               456,
			"c":               map[string]int{"sub": 1},
		},
		Headers: map[string]string{
			"d": "789",
		},
		Auth: authRecord,
	}

	r := core.NewRecordFieldResolver(app, collection, requestInfo, true)

	scenarios := []struct {
		fieldName        string
		expectError      bool
		expectParamValue string // encoded json
	}{
		{"@request", true, ""},
		{"@request.invalid format", true, ""},
		{"@request.invalid_format2!", true, ""},
		{"@request.missing", true, ""},
		{"@request.context", false, `"ctx"`},
		{"@request.method", false, `"get"`},
		{"@request.query", true, ``},
		{"@request.query.a", false, `"123"`},
		{"@request.query.a.missing", false, ``},
		{"@request.headers", true, ``},
		{"@request.headers.missing", false, ``},
		{"@request.headers.d", false, `"789"`},
		{"@request.headers.d.sub", false, ``},
		{"@request.body", true, ``},
		{"@request.body.b", false, `456`},
		{"@request.body.number", false, `10`},           // number field normalization
		{"@request.body.number_unknown", false, `"20"`}, // no numeric normalizations for unknown fields
		{"@request.body.b.missing", false, ``},
		{"@request.body.c", false, `"{\"sub\":1}"`},
		{"@request.auth", true, ""},
		{"@request.auth.id", false, `"4q1xlclmfloku33"`},
		{"@request.auth.collectionId", false, `"` + authRecord.Collection().Id + `"`},
		{"@request.auth.collectionName", false, `"` + authRecord.Collection().Name + `"`},
		{"@request.auth.verified", false, `false`},
		{"@request.auth.emailVisibility", false, `false`},
		{"@request.auth.email", false, `"test@example.com"`}, // should always be returned no matter of the emailVisibility state
		{"@request.auth.missing", false, `NULL`},
		{"@request.body.raw_json_simple", false, `"123"`},
		{"@request.body.raw_json_simple.a", false, `NULL`},
		{"@request.body.raw_json_obj.a", false, `123`},
		{"@request.body.raw_json_obj.b", false, `NULL`},
		{"@request.body.raw_json_arr1.1", false, `456`},
		{"@request.body.raw_json_arr1.3", false, `NULL`},
		{"@request.body.raw_json_arr2.0.a", false, `123`},
		{"@request.body.raw_json_arr2.0.b", false, `NULL`},
	}

	for _, s := range scenarios {
		t.Run(s.fieldName, func(t *testing.T) {
			r, err := r.Resolve(s.fieldName)

			hasErr := err != nil
			if hasErr != s.expectError {
				t.Fatalf("Expected hasErr %v, got %v (%v)", s.expectError, hasErr, err)
			}

			if hasErr {
				return
			}

			// missing key
			// ---
			if len(r.Params) == 0 {
				if r.Identifier != "NULL" {
					t.Fatalf("Expected 0 placeholder parameters for %v, got %v", r.Identifier, r.Params)
				}
				return
			}

			// existing key
			// ---
			if len(r.Params) != 1 {
				t.Fatalf("Expected 1 placeholder parameter for %v, got %v", r.Identifier, r.Params)
			}

			var paramName string
			var paramValue any
			for k, v := range r.Params {
				paramName = k
				paramValue = v
			}

			if r.Identifier != ("{:" + paramName + "}") {
				t.Fatalf("Expected parameter r.Identifier %q, got %q", paramName, r.Identifier)
			}

			encodedParamValue, _ := json.Marshal(paramValue)
			if string(encodedParamValue) != s.expectParamValue {
				t.Fatalf("Expected r.Params %#v for %s, got %#v", s.expectParamValue, r.Identifier, string(encodedParamValue))
			}
		})
	}

	// ensure that the original email visibility was restored
	if authRecord.EmailVisibility() {
		t.Fatal("Expected the original authRecord emailVisibility to remain unchanged")
	}
	if v, ok := authRecord.PublicExport()[core.FieldNameEmail]; ok {
		t.Fatalf("Expected the original authRecord email to not be exported, got %q", v)
	}
}

// The realtime context always joins the auth collection table, so it
// is used as a reference for the results with the inlined auth values.
func TestRecordFieldResolverInlinedAuthValues(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	fields := func() []core.Field {
		return []core.Field{
			&core.TextField{Name: "text"},
			&core.NumberField{Name: "number"},
			&core.BoolField{Name: "bool"},
			&core.DateField{Name: "date"},
			&core.SelectField{Name: "select", MaxSelect: 1, Values: []string{"a", "B", "%"}},
			&core.SelectField{Name: "selects", MaxSelect: 3, Values: []string{"a", "B", "%"}},
			&core.JSONField{Name: "json"},
		}
	}

	auths := core.NewAuthCollection("inline_auths")
	auths.Fields.Add(fields()...)
	auths.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	if err := app.Save(auths); err != nil {
		t.Fatal(err)
	}

	items := core.NewBaseCollection("inline_items")
	items.Fields.Add(fields()...)
	items.Fields.Add(
		&core.RelationField{Name: "owner", CollectionId: auths.Id, MaxSelect: 1},
		&core.RelationField{Name: "owners", CollectionId: auths.Id, MaxSelect: 5},
	)
	if err := app.Save(items); err != nil {
		t.Fatal(err)
	}

	rows := []map[string]any{
		{},
		{"text": "abc", "number": 1.5, "bool": true, "date": "2024-01-02 03:04:05.678Z", "select": "a", "selects": []string{"a", "B"}, "json": `{"a":1}`},
		{"text": "ABC", "number": -10, "select": "B", "selects": []string{"%"}, "json": `"abc"`},
		{"text": "%", "number": 10, "bool": true, "select": "%", "json": `[1,2]`},
		{"text": `a\_'"{b}`, "number": 1000000000000000, "date": "2020-01-01 00:00:00.000Z"},
		{"text": "10", "number": 0.1},
	}

	var authIds []string
	for i, row := range rows {
		r := core.NewRecord(auths)
		r.Load(row)
		r.SetEmail(fmt.Sprintf("inline%d@example.com", i))
		r.SetPassword("1234567890")
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
		authIds = append(authIds, r.Id)
	}
	for i, row := range rows {
		r := core.NewRecord(items)
		r.Load(row)
		if i > 0 {
			r.Set("owner", authIds[i])
			r.Set("owners", []string{authIds[i], authIds[i-1]})
		}
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
	}

	operands := []string{"id", "email", "verified", "created", "text", "text:lower", "number", "bool", "date", "select", "select:lower"}
	others := []string{
		"''", "'a'", "'%b%'", "10", "1.5", "true", "null",
		"id", "text", "text:lower", "number", "bool", "date", "select", "selects:each", "selects:length", "json.a",
		"owner", "owner.text", "owner.number", "owners.id", "owners.text", "owners.number",
		"@request.auth.text", "@request.auth.number",
	}
	operators := []string{"=", "!=", ">", "<=", "~", "!~", "?=", "?!=", "?~"}

	find := func(auth *core.Record, context, filter string) (ids []string, query string, err error) {
		resolver := core.NewRecordFieldResolver(app, items, &core.RequestInfo{Context: context, Auth: auth}, true)
		expr, err := search.FilterData(filter).BuildExpr(resolver)
		if err != nil {
			return nil, "", err
		}
		q := app.RecordQuery(items).Select("inline_items.id").AndWhere(expr).OrderBy("inline_items.id")
		if err := resolver.UpdateQuery(q); err != nil {
			return nil, "", err
		}
		return ids, q.Build().SQL(), q.Column(&ids)
	}

	var group errgroup.Group
	group.SetLimit(8)
	var compared, onlyInlined atomic.Int64

	for _, authId := range authIds {
		auth, err := app.FindRecordById(auths, authId)
		if err != nil {
			t.Fatal(err)
		}
		group.Go(func() error {
			for _, operand := range operands {
				for _, other := range others {
					for _, op := range operators {
						for _, filter := range []string{
							"@request.auth." + operand + " " + op + " " + other,
							other + " " + op + " @request.auth." + operand,
						} {
							inlined, inlinedQuery, inlinedErr := find(auth, core.RequestInfoContextDefault, filter)
							joined, joinedQuery, joinedErr := find(auth, core.RequestInfoContextRealtime, filter)

							if inlinedErr == nil && strings.Contains(inlinedQuery, "__auth") {
								t.Errorf("%s: expected no auth join\n%s", filter, inlinedQuery)
							}
							if joinedErr != nil {
								if inlinedErr == nil {
									onlyInlined.Add(1) // PostgreSQL rejects the types of the joined query
								}
								continue
							}
							compared.Add(1)
							if inlinedErr != nil {
								t.Errorf("%s: unexpected error %v\n%s", filter, inlinedErr, inlinedQuery)
								continue
							}
							if !slices.Equal(inlined, joined) {
								t.Errorf("%s (auth text %q): expected %v, got %v\n%s\n%s", filter, auth.GetString("text"), joined, inlined, inlinedQuery, joinedQuery)
							}
						}
					}
				}
			}
			return nil
		})
	}
	_ = group.Wait()

	t.Logf("compared %d filters (%d are valid only when inlined)", compared.Load(), onlyInlined.Load())
	if compared.Load() < 5000 {
		t.Fatalf("Expected most of the filters to be valid, got %d", compared.Load())
	}
}

func TestRecordFieldResolverAuthJoinFallback(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	collection, err := app.FindCollectionByNameOrId("demo1")
	if err != nil {
		t.Fatal(err)
	}

	scenarios := []struct {
		name        string
		field       string
		context     string
		noHidden    bool
		transaction bool
		before      func(auth *core.Record)
		expectJoin  bool
		expectError bool
	}{
		{name: "text", field: "name"},
		{name: "id", field: "id"},
		{name: "hidden email", field: "email"},
		{name: "lower", field: "username:lower"},
		{name: "single relation", field: "rel"},
		{name: "unrelated unsaved change", field: "name", before: func(auth *core.Record) { auth.Set("username", "new") }},
		{name: "unsaved change", field: "name", before: func(auth *core.Record) { auth.Set("name", "new") }, expectJoin: true},
		{name: "realtime", field: "name", context: core.RequestInfoContextRealtime, expectJoin: true},
		{name: "transaction", field: "name", transaction: true, expectJoin: true},
		{name: "nested relation", field: "rel.title", expectJoin: true},
		{name: "list rule is applied", field: "name", noHidden: true, expectError: true},
		{name: "token key", field: "tokenKey", expectJoin: true},
		{name: "isset", field: "name:isset", expectJoin: true},
		{name: "missing", field: "missing", expectJoin: true},
		{name: "missing modifier", field: "name:unknown", expectError: true},
	}

	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			auth, err := app.FindRecordById("users", "4q1xlclmfloku33")
			if err != nil {
				t.Fatal(err)
			}
			if s.before != nil {
				s.before(auth)
			}

			check := func(app core.App) error {
				resolver := core.NewRecordFieldResolver(app, collection, &core.RequestInfo{Context: s.context, Auth: auth}, !s.noHidden)
				if _, err := resolver.Resolve("@request.auth." + s.field); err != nil {
					return err
				}
				q := app.RecordQuery(collection)
				if err := resolver.UpdateQuery(q); err != nil {
					return err
				}
				if hasJoin := strings.Contains(q.Build().SQL(), "__auth"); hasJoin != s.expectJoin {
					t.Fatalf("Expected join %v, got %v\n%s", s.expectJoin, hasJoin, q.Build().SQL())
				}
				return nil
			}

			if s.transaction {
				err = app.RunInTransaction(check)
			} else {
				err = check(app)
			}
			if (err != nil) != s.expectError {
				t.Fatalf("Expected error %v, got %v", s.expectError, err)
			}
		})
	}
}
