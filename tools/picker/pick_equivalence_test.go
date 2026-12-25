package picker

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/compdani/pb-postgress/tools/plainjson"
	"github.com/compdani/pb-postgress/tools/search"
	"github.com/compdani/pb-postgress/tools/types"
)

type testExportable struct{ data map[string]any }

func (e *testExportable) export() map[string]any      { return e.data }
func (e testExportable) MarshalJSON() ([]byte, error) { return json.Marshal(e.data) }

// embeds an exportable but has its own serialization
type testExportableProxy struct{ *testExportable }

func (e testExportableProxy) MarshalJSON() ([]byte, error) { return []byte(`{"a":"proxy"}`), nil }

type testMarshaler struct{}

func (testMarshaler) MarshalJSON() ([]byte, error) { return []byte(`{"a":{"b":1,"c":2},"b":3}`), nil }

type testStruct struct {
	A any    `json:"a"`
	B []byte `json:"b,omitempty"`
}

func init() {
	plainjson.Register((*testExportable).export)
}

// slowPick is the straightforward marshal->unmarshal->delete implementation
// that defines the expected Pick result.
func slowPick(data any, rawFields string) (any, error) {
	fields, err := parseFields(rawFields)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil, err
	}
	switch data.(type) {
	case search.Result, *search.Result:
		if m, ok := decoded.(map[string]any); ok {
			err = slowPickFields(m["items"], fields)
		}
	default:
		err = slowPickFields(decoded, fields)
	}
	return decoded, err
}

func slowPickFields(data any, fields map[string]Modifier) error {
	switch v := data.(type) {
	case map[string]any:
		return slowPickMap(v, fields)
	case []any:
		if len(v) == 0 {
			return nil
		}
		if _, ok := v[0].(map[string]any); !ok {
			return nil
		}
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if err := slowPickMap(m, fields); err != nil {
				return err
			}
		}
	}
	return nil
}

func slowPickMap(data map[string]any, fields map[string]Modifier) error {
	if len(fields) == 0 {
		return nil
	}

	if m, ok := fields["*"]; ok {
		for k := range data {
			var exists bool
			for f := range fields {
				if strings.HasPrefix(f+".", k+".") {
					exists = true
					break
				}
			}
			if !exists {
				fields[k] = m
			}
		}
	}

DataLoop:
	for k := range data {
		matching := map[string]Modifier{}
		for f, m := range fields {
			if !strings.HasPrefix(f+".", k+".") {
				continue
			}
			remains := strings.TrimSuffix(strings.TrimPrefix(f+".", k+"."), ".")
			if remains == "" {
				if m != nil {
					var err error
					if data[k], err = m.Modify(data[k]); err != nil {
						return err
					}
				}
				continue DataLoop
			}
			matching[remains] = m
		}
		if len(matching) == 0 {
			delete(data, k)
			continue
		}
		if err := slowPickFields(data[k], matching); err != nil {
			return err
		}
	}

	return nil
}

func TestPickEquivalence(t *testing.T) {
	keys := []string{"a", "b", "c", "ab", "expand"}
	rnd := rand.New(rand.NewPCG(1, 2))
	date, _ := types.ParseDateTime("2024-01-02 03:04:05.678Z")

	var randMap func(depth int) map[string]any
	var randValue func(depth int) any
	randMap = func(depth int) map[string]any {
		m := map[string]any{}
		for range rnd.IntN(5) {
			m[keys[rnd.IntN(len(keys))]] = randValue(depth - 1)
		}
		return m
	}
	randValue = func(depth int) any {
		n := 28
		if depth <= 0 {
			n = 20
		}
		switch rnd.IntN(n) {
		case 0:
			return nil
		case 1:
			return "<p>lorem <b>ipsum</b> & dolor</p>"
		case 2:
			return "inv\xff\xfealid"
		case 3:
			return 1<<62 + 1
		case 4:
			return int64(-5)
		case 5:
			return float32(0.1)
		case 6:
			return 1.5e30
		case 7:
			return date
		case 8:
			return types.DateTime{}
		case 9:
			return types.JSONRaw(`{"a":{"b":1.0,"c":12345678901234567890},"b":[{"a":1},{"b":2}],"c":"<b>x</b>"}`)
		case 10:
			return types.JSONRaw(nil)
		case 11:
			return types.GeoPoint{Lon: 1, Lat: 2.5}
		case 12:
			return testMarshaler{}
		case 13:
			return &testStruct{A: map[string]any{"a": 1, "b": 2}, B: []byte("x")}
		case 14:
			return testExportableProxy{&testExportable{map[string]any{"b": 1}}}
		case 15:
			return []string{"x", "y"}
		case 16:
			return types.JSONArray[string]{"x"}
		case 17:
			return (*testExportable)(nil)
		case 18:
			return [][]string{nil, {}, {"x"}}[rnd.IntN(3)]
		case 19:
			return true
		case 20, 21:
			return randMap(depth)
		case 22:
			return []any{randMap(depth), randMap(depth), randValue(depth - 1)}
		case 23:
			return []map[string]any{randMap(depth), nil, randMap(depth)}
		case 24:
			return &testExportable{randMap(depth)}
		case 25:
			return []*testExportable{{randMap(depth)}, nil, {randMap(depth)}}
		case 26:
			return &[]*testExportable{{randMap(depth)}, {randMap(depth)}}
		default:
			return []any{randValue(depth - 1), randMap(depth)}
		}
	}
	randPath := func() string {
		parts := make([]string, 1+rnd.IntN(3))
		for i := range parts {
			parts[i] = append(keys, "*", "0")[rnd.IntN(len(keys)+2)]
		}
		return strings.Join(parts, ".") + []string{"", "", "", ":excerpt(3)", ":excerpt(5,true)"}[rnd.IntN(5)]
	}

	for range 100_000 {
		paths := make([]string, rnd.IntN(4))
		for i := range paths {
			paths[i] = randPath()
		}
		fields := strings.Join(paths, ",")

		data := randValue(4)
		switch rnd.IntN(5) {
		case 0:
			data = &search.Result{Items: data, Page: 1, PerPage: 2, TotalItems: -1, TotalPages: -1}
		case 1:
			data = search.Result{Items: data}
		}

		before, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}

		encoded, err := plainjson.Append(nil, data)
		if err != nil || string(encoded) != string(before) {
			t.Fatalf("expected json\n%s\ngot\n%s (%v)", before, encoded, err)
		}

		expected, expectedErr := slowPick(data, fields)
		result, err := Pick(data, fields)

		if (err != nil) != (expectedErr != nil) || !reflect.DeepEqual(result, expected) {
			t.Fatalf("[%s] %s\nexpected\n%#v (%v)\ngot\n%#v (%v)", fields, before, expected, expectedErr, result, err)
		}

		if after, _ := json.Marshal(data); string(after) != string(before) {
			t.Fatalf("[%s] the original data was modified\n%s\n%s", fields, before, after)
		}
	}
}

type testErrModifier struct{}

func (testErrModifier) Modify(any) (any, error) { return nil, errors.New("test") }

func TestPickModifierError(t *testing.T) {
	Modifiers["testErr"] = func(...string) (Modifier, error) { return testErrModifier{}, nil }
	defer delete(Modifiers, "testErr")

	if _, err := Pick(map[string]any{"a": 1}, "a:testErr"); err == nil {
		t.Fatal("Expected the modifier error to be returned")
	}
}
