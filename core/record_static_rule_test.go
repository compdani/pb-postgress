package core_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
	"github.com/compdani/pb-postgress/tools/search"
)

// staticRuleCheck is a rule that was evaluated without a query.
type staticRuleCheck struct {
	collection *core.Collection
	info       *core.RequestInfo
	name       string
	rule       string
	result     bool
}

// verifyStaticRules evaluates the rules in the database and compares the results.
//
// The rules are evaluated many at once, otherwise the test will be very slow.
func verifyStaticRules(t *testing.T, app core.App, checks []staticRuleCheck) {
	t.Helper()

	db := app.ConcurrentDB().(*dbx.DB)

	eval := func(checks []staticRuleCheck) ([]int, error) {
		params := dbx.Params{}
		selects := make([]string, len(checks))
		for i, c := range checks {
			resolver := core.NewRecordFieldResolver(app, c.collection, c.info, true)
			expr, err := search.FilterData(c.rule).BuildExpr(resolver)
			if err != nil {
				return nil, err
			}
			selects[i] = "(CASE WHEN " + expr.Build(db, params) + " THEN 1 ELSE 0 END)"
		}
		results := make([]int, len(checks))
		dest := make([]any, len(checks))
		for i := range results {
			dest[i] = &results[i]
		}
		return results, db.NewQuery("SELECT " + strings.Join(selects, ",")).Bind(params).Row(dest...)
	}

	for chunk := range slices.Chunk(checks, 300) {
		results, err := eval(chunk)
		if err != nil {
			for _, c := range chunk {
				if _, err := eval([]staticRuleCheck{c}); err != nil {
					t.Fatalf("[%s] %s: expected the rule to not be static, got query error %v", c.name, c.rule, err)
				}
			}
			t.Fatal(err)
		}
		for i, c := range chunk {
			if (results[i] == 1) != c.result {
				t.Fatalf("[%s] %s: expected %v, got %v", c.name, c.rule, results[i] == 1, c.result)
			}
		}
	}
}

func staticRuleRequests(t *testing.T, app core.App) map[string]*core.RequestInfo {
	t.Helper()

	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}

	newAuth := func(update func(r *core.Record)) *core.Record {
		r, err := app.FindAuthRecordByEmail("users", "test@example.com")
		if err != nil {
			t.Fatal(err)
		}
		if update != nil {
			update(r)
		}
		return r
	}

	superuser, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, "test@example.com")
	if err != nil {
		t.Fatal(err)
	}

	result := map[string]*core.RequestInfo{
		"zero":      {},
		"guest":     {Auth: nil},
		"nilRecord": {Auth: &core.Record{}},
		"superuser": {Auth: superuser},
		"blank":     {Auth: core.NewRecord(users)},
		"verified": {Auth: newAuth(func(r *core.Record) {
			r.SetVerified(true)
			r.SetEmailVisibility(false)
		})},
		"unverified": {Auth: newAuth(func(r *core.Record) {
			r.SetVerified(false)
			r.SetEmailVisibility(true)
		})},
		"noEmail": {Auth: newAuth(func(r *core.Record) { r.SetEmail("") })},
		"hidden": {Auth: newAuth(func(r *core.Record) {
			r.Hide("id", "email", "verified", "collectionId", "collectionName")
		})},
		"numericId": {Auth: newAuth(func(r *core.Record) { r.Id = "123456789012345" })},
		"invalid":   {Auth: newAuth(func(r *core.Record) { r.SetEmail("a\x00b") })},
	}
	for name, info := range result {
		if name != "zero" {
			info.Context = core.RequestInfoContextDefault
			info.Method = "GET"
		}
	}

	return result
}

// whenever a rule is evaluated without a query, the result must be the same as the database one.
func TestEvalStaticRuleEquivalence(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	requests := staticRuleRequests(t, app)

	base := core.NewBaseCollection("test_static")
	numeric := core.NewBaseCollection("test_static")
	numeric.Fields.Add(
		&core.NumberField{Name: "email"},
		&core.NumberField{Name: "method"},
	)
	numeric.Fields = append(numeric.Fields, &core.NumberField{Name: "collectionId"})

	var checks []staticRuleCheck
	check := func(collection *core.Collection, name, rule string) (ok bool) {
		t.Helper()

		result, ok := core.EvalStaticRule(collection, rule, requests[name])
		if !ok {
			return false
		}

		checks = append(checks, staticRuleCheck{collection, requests[name], name, rule, result})

		return true
	}

	operands := []string{
		`""`, `''`, `"a"`, `"A"`, `"GET"`, `"default"`, `"true"`, `"test@example.com"`, `"_pb_users_auth_"`, `"users"`,
		`"123456789012345"`, `" "`, `"ü"`, `"a AND b"`, `"x IS NOT y"`,
		`null`, `true`, `false`, `NULL`, `True`, `0`, `1`, `-1.5`,
		`@request.context`, `@request.method`, `@request.auth.id`, `@request.auth.collectionId`, `@request.auth.collectionName`,
		`@request.auth.email`, `@request.auth.emailVisibility`, `@request.auth.verified`,
		`@request.auth.name`, `@request.auth.id:lower`, `@request.auth.id:isset`, `@request.query.a`, `@now`, `id`, `missing`,
		`strftime('%Y', '2024-01-01')`,
	}

	// all pairs of operands
	var static []string
	for name := range requests {
		for _, collection := range []*core.Collection{base, numeric} {
			for _, left := range operands {
				for _, right := range operands {
					for _, op := range []string{"=", "!=", "?=", ">", "~"} {
						rule := left + " " + op + " " + right
						if check(collection, name, rule) && name == "verified" && collection == base {
							static = append(static, rule)
						}
					}
				}
			}
		}
	}
	if len(static) < 200 {
		t.Fatalf("Expected more static rules, got %d", len(static))
	}

	// random groups
	rnd := rand.New(rand.NewPCG(1, 2))
	var random func(depth int) string
	random = func(depth int) string {
		var sb strings.Builder
		for i := range 1 + rnd.IntN(4) {
			if i > 0 {
				sb.WriteString([]string{" && ", " || "}[rnd.IntN(2)])
			}
			if depth > 0 && rnd.IntN(3) == 0 {
				sb.WriteString("(" + random(depth-1) + ")")
			} else {
				sb.WriteString(static[rnd.IntN(len(static))])
			}
		}
		return sb.String()
	}
	for range 1500 {
		rule := random(3)
		if !check(base, "verified", rule) {
			t.Fatalf("Expected static rule %s", rule)
		}
		check(base, "guest", rule)
	}

	verifyStaticRules(t, app, checks)
}

func TestEvalStaticRule(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	requests := staticRuleRequests(t, app)
	base := core.NewBaseCollection("test_static")

	const (
		yes = "true"
		no  = "false"
		sql = "sql"
	)

	scenarios := []struct {
		rule     string
		request  string
		expected string
	}{
		{`@request.auth.id != ""`, "verified", yes},
		{`@request.auth.id != ""`, "guest", no},
		{`@request.auth.id != ""`, "nilRecord", no},
		{`@request.auth.id = null`, "guest", yes},
		{`@request.auth.id != "" && @request.auth.verified = true`, "verified", yes},
		{`@request.auth.id != "" && @request.auth.verified = true`, "unverified", no},
		{`@request.auth.collectionName = "users"`, "verified", yes},
		{`@request.auth.collectionName = "users"`, "superuser", no},
		{`@request.method = "GET" || @request.auth.id != ""`, "guest", yes},
		{`@request.method = "POST" // comment`, "guest", no},
		{`@request.context = "default"`, "guest", yes},
		// AND has higher precedence
		{`"a" = "a" || "a" = "a" && "a" = "b"`, "guest", yes},
		{`("a" = "a" || "a" = "a") && "a" = "b"`, "guest", no},
		// not static, even if the result is determined by the other expressions
		{`@request.auth.id != "" && @request.auth.verified = true`, "guest", sql},
		{`"a" = "a" || id = "test"`, "guest", sql},
		{`"a" = "b" && id = "test"`, "guest", sql},
		{`"a" = "a" || @collection.demo1.id = ""`, "guest", sql},
		{`@request.auth.name = ""`, "verified", sql},
		{`@request.auth.rel.id = ""`, "verified", sql},
		{`@request.auth.id:lower = ""`, "verified", sql},
		{`@request.body.title = ""`, "verified", sql},
		{`@request.query.a = ""`, "verified", sql},
		{`@request.headers.a = ""`, "verified", sql},
		{`@request.auth.collectionName = "users"`, "hidden", sql},
		{`@request.auth.id > ""`, "verified", sql},
		{`1 = 1`, "verified", sql},
		{`@request.auth.id !=`, "verified", sql},
		{``, "verified", sql},
		{strings.Repeat(`"a"="a" && `, search.DefaultFilterExprLimit) + `"a"="a"`, "verified", sql},
	}
	for _, s := range scenarios {
		result, ok := core.EvalStaticRule(base, s.rule, requests[s.request])
		actual := sql
		if ok {
			actual = fmt.Sprint(result)
		}
		if actual != s.expected {
			t.Errorf("[%s] %.80s: expected %s, got %s", s.request, s.rule, s.expected, actual)
		}
	}

	if _, ok := core.EvalStaticRule(base, `"a"="a"`, nil); ok {
		t.Error("Expected nil request to not be static")
	}
	if _, ok := core.EvalStaticRule(nil, `"a"="a"`, requests["guest"]); ok {
		t.Error("Expected nil collection to not be static")
	}
}

func TestCanAccessRecordStaticRule(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	requests := staticRuleRequests(t, app)

	record, err := app.FindFirstRecordByFilter("demo2", "")
	if err != nil {
		t.Fatal(err)
	}
	missing := core.NewRecord(record.Collection())
	missing.Id = "missing"

	rule := `@request.auth.id != ""`
	for _, s := range []struct {
		record   *core.Record
		request  string
		expected bool
	}{
		{record, "verified", true},
		{record, "guest", false},
		{missing, "verified", false},
		{missing, "guest", false},
	} {
		if ok, err := app.CanAccessRecord(s.record, requests[s.request], &rule); err != nil || ok != s.expected {
			t.Errorf("[%s %s] expected %v, got %v (%v)", s.record.Id, s.request, s.expected, ok, err)
		}
	}
}

func TestRelationFieldsBatchValidate(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	a := saveTestCollection(t, app, "batch_a", &core.TextField{Name: "title"})
	b := saveTestCollection(t, app, "batch_b", &core.TextField{Name: "title"})
	a1, a2 := saveTestRecord(t, app, a, nil), saveTestRecord(t, app, a, nil)
	b1 := saveTestRecord(t, app, b, nil)

	c := saveTestCollection(t, app, "batch_c",
		&core.RelationField{Name: "one", CollectionId: a.Id, MaxSelect: 1},
		&core.RelationField{Name: "many", CollectionId: a.Id, MinSelect: 2, MaxSelect: 3},
		&core.RelationField{Name: "other", CollectionId: b.Id, MaxSelect: 1},
		&core.RelationField{Name: "required", CollectionId: b.Id, Required: true},
		&core.TextField{Name: "title", Required: true},
	)

	values := map[string][]any{
		"one":      {"", a1.Id, b1.Id, "missing", `quo"te\{},`},
		"many":     {nil, []string{a1.Id}, []string{a1.Id, a2.Id}, []string{a1.Id, "missing"}, []string{"1", "2", "3", "4"}, []string{`a"b`, `{,}`}},
		"other":    {"", b1.Id, a1.Id},
		"required": {"", b1.Id, "missing"},
		"title":    {"", "test"},
	}

	check := func(app core.App, record *core.Record) {
		t.Helper()

		expected := map[string]string{}
		for _, f := range record.Collection().Fields {
			if err := f.ValidateValue(app, record); err != nil {
				expected[f.GetName()] = fmt.Sprintf("%#v", err)
			}
		}
		delete(expected, "id") // autogenerated

		actual := map[string]string{}
		if err := app.Validate(record); err != nil {
			errs, ok := err.(interface{ Filter() error })
			if !ok {
				t.Fatalf("Unexpected error type %T", err)
			}
			for name, err := range validationErrors(errs.Filter()) {
				actual[name] = fmt.Sprintf("%#v", err)
			}
			delete(actual, "id")
		}
		if fmt.Sprint(expected) != fmt.Sprint(actual) {
			t.Fatalf("%v: expected\n%v\ngot\n%v", record.FieldsData(), expected, actual)
		}
	}

	for _, one := range values["one"] {
		for _, many := range values["many"] {
			for _, other := range values["other"] {
				for _, required := range values["required"] {
					for _, title := range values["title"] {
						record := core.NewRecord(c)
						record.Load(map[string]any{"one": one, "many": many, "other": other, "required": required, "title": title})
						check(app, record)
					}
				}
			}
		}
	}

	// existing record, incl. in a transaction and with a table that cannot be queried
	record := saveTestRecord(t, app, c, map[string]any{"one": a1.Id, "required": b1.Id, "title": "test"})
	record.Set("other", "missing")
	record.Set("many", []string{a1.Id, a2.Id})
	check(app, record)
	err := app.RunInTransaction(func(txApp core.App) error {
		a3 := saveTestRecord(t, txApp, a, nil)
		record.Set("many", []string{a1.Id, a3.Id})
		check(txApp, record)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	mustExecute(t, app, `ALTER TABLE "batch_b" RENAME TO "batch_b_old"`)
	record.Set("one", a2.Id)
	check(app, record)
}

func TestRelationFieldsBatchQuery(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	a := saveTestCollection(t, app, "batch_a", &core.TextField{Name: "title"})
	a1 := saveTestRecord(t, app, a, nil)
	c := core.NewBaseCollection("batch_c")
	c.Fields.Add(
		&core.RelationField{Name: "r1", CollectionId: a.Id},
		&core.RelationField{Name: "r2", CollectionId: a.Id},
		&core.RelationField{Name: "r3", CollectionId: a.Id, MaxSelect: 2},
	)
	record := core.NewRecord(c)
	record.Load(map[string]any{"id": "test12345678901", "r1": a1.Id, "r2": a1.Id, "r3": []string{a1.Id}})

	var queries []string
	db := app.ConcurrentDB().(*dbx.DB)
	db.QueryLogFunc = queryRecorder(&queries)
	if err := app.Validate(record); err != nil {
		t.Fatal(err)
	}
	db.QueryLogFunc = nil

	queries = slices.DeleteFunc(queries, func(q string) bool { return !strings.Contains(q, "batch_a") })
	if len(queries) != 1 {
		t.Fatalf("Expected a single query, got\n%s", strings.Join(queries, "\n"))
	}
}
