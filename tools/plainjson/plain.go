// Package plainjson implements faster alternatives of json marshal and
// marshal->unmarshal for the values that are usually part of the API responses.
//
// The result is always the same as with the standard encoding/json package,
// which is also used for all types that are not explicitly handled.
package plainjson

import (
	"encoding/json"
	"math"
	"reflect"
	"unicode/utf8"

	"github.com/compdani/pb-postgress/tools/types"
)

// maxDepth is the nesting level after which the values are always handled by
// the encoding/json package because it can detect and report cyclic values.
const maxDepth = 500

// exporter converts a value of a registered type to the map used for its json serialization.
type exporter func(value any) map[string]any

// note: populated only on init
var exporters = map[reflect.Type]exporter{}

// Register registers a function that returns the map from which the
// json representation of the T values is created, so that their fields could
// be picked without serializing the entire value.
//
// The json object keys of the T values must be sorted.
//
// It is applied only to the values that are exactly of type T
// (e.g. it is not used for the structs that embed T).
//
// It is not safe for concurrent use and must be called on package init.
func Register[T any](export func(value T) map[string]any) {
	exporters[reflect.TypeFor[T]()] = func(value any) map[string]any {
		return export(value.(T))
	}
}

// isExportable reports whether t is a registered type
// or a slice (or a pointer to a slice) of a registered type.
func isExportable(t reflect.Type) bool {
	if _, ok := exporters[t]; ok {
		return true
	}

	elem, ok := sliceElem(t)

	return ok && exporters[elem] != nil
}

// sliceElem returns the type of the items of a
// regular (aka. without a custom type name) slice or pointer to a slice.
func sliceElem(t reflect.Type) (reflect.Type, bool) {
	if t.Kind() == reflect.Pointer && t.Name() == "" {
		t = t.Elem()
	}
	if t.Kind() != reflect.Slice || t.Name() != "" {
		return nil, false
	}

	return t.Elem(), true
}

// Unwrap converts value to the map[string]any, []any or scalar that
// is expected after its json marshal->unmarshal.
//
// To avoid unnecessary work, the nested map and slice values are left as they
// are, unless plain is true, in which case there is nothing left to be converted.
//
// The result could be the original map or slice so it must not be modified.
func Unwrap(value any) (result any, plain bool, err error) {
	switch v := value.(type) {
	case nil:
		return nil, true, nil
	case bool:
		return v, true, nil
	case string:
		if utf8.ValidString(v) {
			return v, true, nil
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return v, true, nil
		}
	case int:
		return float64(v), true, nil
	case int64:
		return float64(v), true, nil
	case types.DateTime:
		return v.String(), true, nil
	case map[string]any:
		if v == nil {
			return nil, true, nil
		}
		return v, false, nil
	case []any:
		if v == nil {
			return nil, true, nil
		}
		return v, false, nil
	case []string:
		return toAnySlice(v)
	case []map[string]any:
		return toAnySlice(v)
	case types.JSONRaw:
		if len(v) == 0 {
			return nil, true, nil
		}
		err = json.Unmarshal(v, &result)
		return result, true, err
	default:
		rv := reflect.ValueOf(value)

		if !isExportable(rv.Type()) {
			break
		}

		if rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil, true, nil
		}

		if export, ok := exporters[rv.Type()]; ok {
			return export(value), false, nil
		}

		if rv.Kind() == reflect.Pointer {
			rv = rv.Elem()
		}
		if rv.IsNil() {
			return nil, true, nil
		}
		items := make([]any, rv.Len())
		for i := range items {
			items[i] = rv.Index(i).Interface()
		}
		return items, false, nil
	}

	// fallback to json serialization to ensure that
	// the related json.Marshaler implementations are invoked
	result, err = roundTrip(value)

	return result, true, err
}

func roundTrip(value any) (result any, err error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}

	err = json.Unmarshal(encoded, &result)

	return result, err
}

func toAnySlice[T any](items []T) (any, bool, error) {
	if items == nil {
		return nil, true, nil
	}

	result := make([]any, len(items))
	for i, item := range items {
		result[i] = item
	}

	return result, false, nil
}

// ToPlain is similar to Unwrap but converts all nested values too
// and always returns a new map or slice.
func ToPlain(value any) (any, error) {
	return toPlain(value, 0)
}

func toPlain(value any, depth int) (any, error) {
	if depth > maxDepth {
		return roundTrip(value)
	}

	unwrapped, plain, err := Unwrap(value)
	if err != nil || plain {
		return unwrapped, err
	}

	switch v := unwrapped.(type) {
	case map[string]any:
		result := make(map[string]any, len(v))
		for k, item := range v {
			if result[k], err = toPlain(item, depth+1); err != nil {
				return nil, err
			}
		}
		return result, nil
	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			if result[i], err = toPlain(item, depth+1); err != nil {
				return nil, err
			}
		}
		return result, nil
	default:
		return v, nil
	}
}
