package dbutils

import (
	"fmt"
	"regexp"
	"strings"
)

func postgresJSONArray(column string) string {
	c := "[[" + column + "]]"
	value := "CASE WHEN " + c + "::text ~ '^\\s*[\\[{]' THEN " + c + "::text::jsonb ELSE to_jsonb(" + c + ") END"
	return "CASE WHEN " + c + " IS NULL OR " + c + "::text = '' THEN '[]'::jsonb WHEN jsonb_typeof(" + value + ") = 'array' THEN " + value + " ELSE jsonb_build_array(" + c + ") END"
}

// jsonbArray is the equivalent of postgresJSONArray for native JSONB columns.
//
// The NULL check is necessary for missing LEFT JOIN rows.
func jsonbArray(column string) string {
	c := "[[" + column + "]]"
	return "CASE WHEN jsonb_typeof(" + c + ") = 'array' THEN " + c + " WHEN " + c + " IS NULL THEN '[]'::jsonb ELSE jsonb_build_array(" + c + ") END"
}

// JSONBEachPostgres is the same as [JSONEachPostgres] but only for
// columns that are known to be of type JSONB.
func JSONBEachPostgres(column string) string {
	return "LATERAL (SELECT jsonb_array_elements_text(" + jsonbArray(column) + ") AS value)"
}

// JSONBArrayLengthPostgres is the same as [JSONArrayLengthPostgres] but only for
// columns that are known to be of type JSONB.
func JSONBArrayLengthPostgres(column string) string {
	return "jsonb_array_length(" + jsonbArray(column) + ")"
}

// JSONBExtractPostgres is the same as [JSONExtractPostgres] but only for
// columns that are known to be of type JSONB.
func JSONBExtractPostgres(column, path string) string {
	if path == "" {
		return JSONExtractPostgres(column, path)
	}
	return "([[" + column + "]] #>> " + jsonPathArray(path) + ")"
}

// JSONEachPostgres returns a set returning expression (with a single text
// "value" column) for the items of a column that could be of any type,
// for example a view one (see also [JSONBEachPostgres]).
func JSONEachPostgres(column string) string {
	return "LATERAL (SELECT jsonb_array_elements_text(" + postgresJSONArray(column) + ") AS value)"
}
func JSONArrayLengthPostgres(column string) string {
	return "jsonb_array_length(" + postgresJSONArray(column) + ")"
}

var jsonPathPart = regexp.MustCompile(`[^.\[\]]+`)

func JSONExtractPostgres(column, path string) string {
	c := "[[" + column + "]]"
	if path == "" {
		return "to_jsonb(" + c + ")"
	}
	return fmt.Sprintf("(CASE WHEN %s::text ~ '^\\s*[\\[{]' THEN %s::text::jsonb ELSE to_jsonb(%s) END #>> %s)", c, c, c, jsonPathArray(path))
}

func jsonPathArray(path string) string {
	parts := jsonPathPart.FindAllString(path, -1)
	for i, p := range parts {
		parts[i] = "'" + strings.ReplaceAll(p, "'", "''") + "'"
	}
	return "ARRAY[" + strings.Join(parts, ",") + "]"
}
