package picker

import (
	"strings"

	"github.com/compdani/pb-postgress/tools/plainjson"
	"github.com/compdani/pb-postgress/tools/search"
	"github.com/compdani/pb-postgress/tools/tokenizer"
)

// Pick converts data into a []any, map[string]any, etc. (the same plain
// values as from json marshal->unmarshal) containing only the fields
// from the parsed rawFields expression.
//
// rawFields is a comma separated string of the fields to include.
// Nested fields should be listed with dot-notation.
// Fields value modifiers are also supported using the `:modifier(args)` format (see Modifiers).
//
// The provided data is never modified.
//
// Example:
//
//	data := map[string]any{"a": 1, "b": 2, "c": map[string]any{"c1": 11, "c2": 22}}
//	Pick(data, "a,c.c1") // map[string]any{"a": 1, "c": map[string]any{"c1": 11}}
func Pick(data any, rawFields string) (any, error) {
	parsedFields, err := parseFields(rawFields)
	if err != nil {
		return nil, err
	}

	// special cases to preserve the same fields format when used with single item or search results data.
	switch v := data.(type) {
	case search.Result:
		return pickSearchResult(&v, parsedFields)
	case *search.Result:
		if v == nil {
			return nil, nil
		}
		return pickSearchResult(v, parsedFields)
	}

	return pickValue(data, parsedFields)
}

func pickSearchResult(result *search.Result, fields map[string]Modifier) (any, error) {
	items, err := pickValue(result.Items, fields)
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"items":      items,
		"page":       float64(result.Page),
		"perPage":    float64(result.PerPage),
		"totalItems": float64(result.TotalItems),
		"totalPages": float64(result.TotalPages),
	}, nil
}

func parseFields(rawFields string) (map[string]Modifier, error) {
	t := tokenizer.NewFromString(rawFields)

	fields, err := t.ScanAll()
	if err != nil {
		return nil, err
	}

	result := make(map[string]Modifier, len(fields))

	for _, f := range fields {
		parts := strings.SplitN(strings.TrimSpace(f), ":", 2)

		if len(parts) > 1 {
			m, err := initModifer(parts[1])
			if err != nil {
				return nil, err
			}
			result[parts[0]] = m
		} else {
			result[parts[0]] = nil
		}
	}

	return result, nil
}

// pickValue returns a new plain value only with the specified fields
// (or with everything if there are no fields).
//
// Only the picked parts of the value are converted.
func pickValue(value any, fields map[string]Modifier) (any, error) {
	if len(fields) == 0 {
		return plainjson.ToPlain(value)
	}

	unwrapped, _, err := plainjson.Unwrap(value)
	if err != nil {
		return nil, err
	}

	switch v := unwrapped.(type) {
	case map[string]any:
		return pickMapFields(v, fields)
	case []any:
		if len(v) == 0 {
			return v, nil // nothing to pick
		}

		result := make([]any, len(v))
		for i, item := range v {
			unwrappedItem, _, err := plainjson.Unwrap(item)
			if err != nil {
				return nil, err
			}

			m, ok := unwrappedItem.(map[string]any)
			if !ok {
				if i == 0 {
					return plainjson.ToPlain(v) // for now ignore non-map values
				}
				if result[i], err = plainjson.ToPlain(unwrappedItem); err != nil {
					return nil, err
				}
				continue
			}

			if result[i], err = pickMapFields(m, fields); err != nil {
				return nil, err
			}
		}
		return result, nil
	default:
		return v, nil // the scalars have no fields
	}
}

func pickMapFields(data map[string]any, fields map[string]Modifier) (map[string]any, error) {
	if m, ok := fields["*"]; ok {
		// append all missing root level data keys
		for k := range data {
			var exists bool

			for f := range fields {
				if isSameOrChildPath(f, k) {
					exists = true
					break
				}
			}

			if !exists {
				fields[k] = m
			}
		}
	}

	result := make(map[string]any, min(len(data), len(fields)))

DataLoop:
	for k, v := range data {
		var childFields map[string]Modifier

		for f, m := range fields {
			if !isSameOrChildPath(f, k) {
				continue
			}

			// final key
			if len(f) <= len(k)+1 {
				plain, err := plainjson.ToPlain(v)
				if err != nil {
					return nil, err
				}
				if m != nil {
					plain, err = m.Modify(plain)
					if err != nil {
						return nil, err
					}
				}
				result[k] = plain
				continue DataLoop
			}

			// remove the current key and continue with the rest of the field path
			if childFields == nil {
				childFields = make(map[string]Modifier, len(fields))
			}
			childFields[f[len(k)+1:]] = m
		}

		if childFields == nil {
			continue // not picked
		}

		picked, err := pickValue(v, childFields)
		if err != nil {
			return nil, err
		}
		result[k] = picked
	}

	return result, nil
}

// isSameOrChildPath reports whether the dot-notated path is for key or for something nested in it.
func isSameOrChildPath(path string, key string) bool {
	return strings.HasPrefix(path, key) && (len(path) == len(key) || path[len(key)] == '.')
}
