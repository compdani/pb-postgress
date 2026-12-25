package plainjson_test

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/compdani/pb-postgress/tools/plainjson"
)

func checkAppend(t *testing.T, value any) {
	t.Helper()

	expected, expectedErr := json.Marshal(value)
	result, err := plainjson.Append([]byte("prefix"), value)

	if (err != nil) != (expectedErr != nil) {
		t.Fatalf("%#v: expected error %v, got %v", value, expectedErr, err)
	}
	if err == nil && string(result) != "prefix"+string(expected) {
		t.Fatalf("%#v: expected\n%s\ngot\n%s", value, expected, result[6:])
	}
}

func TestAppendStrings(t *testing.T) {
	for r := rune(0); r < 0x3000; r++ {
		checkAppend(t, "a"+string(r)+"b")
	}

	rnd := rand.New(rand.NewPCG(1, 2))
	for range 100_000 {
		raw := make([]byte, rnd.IntN(10))
		for i := range raw {
			raw[i] = byte(rnd.IntN(256))
		}
		checkAppend(t, string(raw))
		checkAppend(t, map[string]any{string(raw): 1, "a": string(raw)})
	}
}

func TestAppendNumbers(t *testing.T) {
	for _, v := range []float64{
		0, math.Copysign(0, -1), 1, -1, 0.1, -2.5, 1e14, 1e15, 1e15 + 1, 1 << 53, 1e20, 1e21, 1e22, 1e-6, 1e-7, 1e100,
		math.MaxFloat64, math.SmallestNonzeroFloat64, math.NaN(), math.Inf(1), math.Inf(-1),
	} {
		checkAppend(t, v)
	}
	for _, v := range []any{math.MaxInt64, int64(math.MinInt64), uint64(math.MaxUint64), int8(-1), float32(0.1), json.Number("1.0")} {
		checkAppend(t, v)
	}

	rnd := rand.New(rand.NewPCG(1, 2))
	for range 100_000 {
		checkAppend(t, math.Float64frombits(rnd.Uint64()))
		checkAppend(t, float64(rnd.Int64N(1<<60))/float64(int(1)<<rnd.IntN(60)))
	}
}

func TestAppendNested(t *testing.T) {
	large := map[string]any{}
	for i := range 100 {
		large[strings.Repeat("k", i)] = []any{i, nil, []string(nil), map[string]any(nil), []any(nil), struct{ A string }{"<"}}
	}
	checkAppend(t, large)

	cyclic := map[string]any{}
	cyclic["a"] = []any{cyclic}
	checkAppend(t, cyclic)
	if _, err := plainjson.ToPlain(cyclic); err == nil {
		t.Fatal("Expected an error for a cyclic value")
	}
}
