package plainjson

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/compdani/pb-postgress/tools/types"
)

// Append appends the json.Marshal(value) result to dst.
//
// The registered types are encoded with their appender (see [RegisterAppender])
// or, if they don't have one, from their exported map (see [Register]).
func Append(dst []byte, value any) ([]byte, error) {
	return appendValue(dst, value, 0)
}

func appendValue(dst []byte, value any, depth int) ([]byte, error) {
	if depth > maxDepth {
		return appendMarshaled(dst, value)
	}

	switch v := value.(type) {
	case nil:
		return append(dst, "null"...), nil
	case bool:
		return strconv.AppendBool(dst, v), nil
	case string:
		return appendString(dst, v), nil
	case int:
		return strconv.AppendInt(dst, int64(v), 10), nil
	case int64:
		return strconv.AppendInt(dst, v, 10), nil
	case float64:
		// (-0 is encoded as "-0")
		if i := int64(v); math.Abs(v) < 1e15 && float64(i) == v && (i != 0 || !math.Signbit(v)) {
			return strconv.AppendInt(dst, i, 10), nil
		}
	case types.DateTime:
		dst = append(dst, '"')
		dst = append(dst, v.String()...)
		return append(dst, '"'), nil
	case []string:
		return appendSlice(dst, v, func(dst []byte, item string) ([]byte, error) {
			return appendString(dst, item), nil
		})
	case []any:
		return appendSlice(dst, v, func(dst []byte, item any) ([]byte, error) {
			return appendValue(dst, item, depth+1)
		})
	case map[string]any:
		return appendMap(dst, v, depth)
	case types.JSONRaw:
		// always serialized with the standard package in order to be compacted and escaped
	default:
		t := reflect.TypeOf(value)
		if appendFunc, ok := appenders[t]; ok {
			return appendFunc(dst, value, Nested{depth + 1})
		}
		if elem, ok := sliceElem(t); ok && appenders[elem] != nil {
			return appendRegisteredSlice(dst, reflect.ValueOf(value), appenders[elem], Nested{depth + 1})
		}
		if isExportable(t) {
			unwrapped, _, err := Unwrap(value)
			if err != nil {
				return dst, err
			}
			return appendValue(dst, unwrapped, depth+1)
		}
	}

	return appendMarshaled(dst, value)
}

// appender appends the json representation of a value of a registered type.
type appender func(dst []byte, value any, nested Nested) ([]byte, error)

// note: populated only on init
var appenders = map[reflect.Type]appender{}

// RegisterAppender registers a function that appends the json representation of
// the T values directly to dst, aka. without creating an intermediate map.
//
// The appended json must be always the same as the json.Marshal(value) one.
//
// The function is not called for nil pointers.
//
// Similar to [Register], it is applied only to the values that are exactly of
// type T, it is not safe for concurrent use and must be called on package init.
func RegisterAppender[T any](appendFunc func(dst []byte, value T, nested Nested) ([]byte, error)) {
	t := reflect.TypeFor[T]()
	isPointer := t.Kind() == reflect.Pointer

	appenders[t] = func(dst []byte, value any, nested Nested) ([]byte, error) {
		if isPointer && reflect.ValueOf(value).IsNil() {
			return append(dst, "null"...), nil
		}
		return appendFunc(dst, value.(T), nested)
	}
}

// Nested appends the parts of a value that is being encoded by a registered appender.
type Nested struct {
	depth int
}

// Append is the same as the package level [Append], but it
// keeps track of the nesting level in order to detect cyclic values.
func (n Nested) Append(dst []byte, value any) ([]byte, error) {
	return appendValue(dst, value, n.depth)
}

// AppendString appends str as a json string (e.g. for an object key).
func (n Nested) AppendString(dst []byte, str string) []byte {
	return appendString(dst, str)
}

func appendRegisteredSlice(dst []byte, rv reflect.Value, appendItem appender, nested Nested) ([]byte, error) {
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return append(dst, "null"...), nil
		}
		rv = rv.Elem()
	}
	if rv.IsNil() {
		return append(dst, "null"...), nil
	}

	var err error

	dst = append(dst, '[')
	for i := range rv.Len() {
		if i > 0 {
			dst = append(dst, ',')
		}
		if dst, err = appendItem(dst, rv.Index(i).Interface(), nested); err != nil {
			return dst, err
		}
	}

	return append(dst, ']'), nil
}

func appendMarshaled(dst []byte, value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return dst, err
	}

	return append(dst, encoded...), nil
}

func appendSlice[T any](dst []byte, items []T, appendItem func(dst []byte, item T) ([]byte, error)) ([]byte, error) {
	if items == nil {
		return append(dst, "null"...), nil
	}

	var err error

	dst = append(dst, '[')
	for i, item := range items {
		if i > 0 {
			dst = append(dst, ',')
		}
		if dst, err = appendItem(dst, item); err != nil {
			return dst, err
		}
	}

	return append(dst, ']'), nil
}

func appendMap(dst []byte, m map[string]any, depth int) ([]byte, error) {
	if m == nil {
		return append(dst, "null"...), nil
	}

	// the size is arbitrary and large enough for most of the maps
	var buf [32]string
	keys := buf[:0]
	for k := range m {
		if !utf8.ValidString(k) {
			return appendMarshaled(dst, m)
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var err error

	dst = append(dst, '{')
	for i, k := range keys {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = appendString(dst, k)
		dst = append(dst, ':')
		if dst, err = appendValue(dst, m[k], depth+1); err != nil {
			return dst, err
		}
	}

	return append(dst, '}'), nil
}

const hexChars = "0123456789abcdef"

// appendString appends a quoted and HTML escaped json string.
func appendString(dst []byte, str string) []byte {
	dst = append(dst, '"')

	start := 0
	for i := 0; i < len(str); {
		c := str[i]

		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(str[i:])
			switch {
			case r == utf8.RuneError && size == 1:
				dst = append(dst, str[start:i]...)
				dst = append(dst, "\uFFFD"...)
				start = i + size
			case r == '\u2028' || r == '\u2029':
				dst = append(dst, str[start:i]...)
				dst = append(dst, `\u202`...)
				dst = append(dst, hexChars[r&0xF])
				start = i + size
			}
			i += size
			continue
		}

		if c >= ' ' && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
			i++
			continue
		}

		dst = append(dst, str[start:i]...)
		switch c {
		case '"', '\\':
			dst = append(dst, '\\', c)
		case '\b':
			dst = append(dst, `\b`...)
		case '\f':
			dst = append(dst, `\f`...)
		case '\n':
			dst = append(dst, `\n`...)
		case '\r':
			dst = append(dst, `\r`...)
		case '\t':
			dst = append(dst, `\t`...)
		default:
			dst = append(dst, `\u00`...)
			dst = append(dst, hexChars[c>>4], hexChars[c&0xF])
		}
		i++
		start = i
	}

	dst = append(dst, str[start:]...)

	return append(dst, '"')
}
