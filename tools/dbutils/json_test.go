package dbutils_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/compdani/pb-postgress/tests/testdb"
	"github.com/compdani/pb-postgress/tools/dbutils"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestJSONPostgresDialect(t *testing.T) {
	for _, column := range []string{"field", "a.b"} {
		if got := dbutils.JSONEach(column); got != dbutils.JSONEachPostgres(column) {
			t.Fatal("default JSON dialect must be postgres")
		}
		if got := dbutils.JSONArrayLength(column); !strings.Contains(got, "jsonb_array_length") {
			t.Fatal(got)
		}
	}
	got := dbutils.JSONExtractPostgres("field", "[1].a[2]")
	if !strings.Contains(got, "ARRAY['1','a','2']") {
		t.Fatal(got)
	}
}

func TestJSONBPostgresEquivalence(t *testing.T) {
	driver, dsn := testdb.New(t)
	if driver == "postgres" {
		driver = "pgx"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	exprs := map[string][2]string{
		"each": {
			"(SELECT string_agg(value, '|') FROM " + dbutils.JSONEachPostgres("c") + " je)",
			"(SELECT string_agg(value, '|') FROM " + dbutils.JSONBEachPostgres("c") + " je)",
		},
		"length":         {dbutils.JSONArrayLengthPostgres("c"), dbutils.JSONBArrayLengthPostgres("c")},
		"extract":        {dbutils.JSONExtractPostgres("c", ""), dbutils.JSONBExtractPostgres("c", "")},
		"extract key":    {dbutils.JSONExtractPostgres("c", ".a"), dbutils.JSONBExtractPostgres("c", ".a")},
		"extract nested": {dbutils.JSONExtractPostgres("c", ".a[1].b"), dbutils.JSONBExtractPostgres("c", ".a[1].b")},
		"extract index":  {dbutils.JSONExtractPostgres("c", "[0]"), dbutils.JSONBExtractPostgres("c", "[0]")},
	}

	values := []string{
		`NULL`, `'null'`, `'[]'`, `'{}'`, `'""'`, `'"abc"'`, `'"[1,2]"'`, `'"{\"a\":1}"'`, `'123'`, `'true'`,
		`'["a","b",null,1,["c"],{"d":1}]'`, `'{"a":1}'`, `'{"a":[1,{"b":"x"}]}'`, `'[[1]]'`, `'{"a":null}'`,
	}

	replacer := strings.NewReplacer("[[", `"`, "]]", `"`)
	for name, pair := range exprs {
		for _, value := range values {
			results := [2]sql.NullString{}
			for i, expr := range pair {
				query := "SELECT CAST(" + replacer.Replace(expr) + " AS TEXT) FROM (SELECT CAST(" + value + " AS JSONB) AS c) t"
				if err := db.QueryRow(query).Scan(&results[i]); err != nil {
					t.Fatalf("[%s] %s: %v\n%s", name, value, err, query)
				}
			}
			if results[0] != results[1] {
				t.Errorf("[%s] %s: expected %v, got %v", name, value, results[0], results[1])
			}
		}
	}
}
