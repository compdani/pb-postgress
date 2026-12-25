package inflector_test

import (
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/compdani/pb-postgress/tools/inflector"
)

// compares the results with the regex implementations that define them
func TestRegexEquivalence(t *testing.T) {
	columnifyRegex := regexp.MustCompile(`[^\w\.\*\-\_\@\#]+`)
	snakecaseRegex := regexp.MustCompile(`[\W_]+`)

	snakecase := func(str string) string {
		var result strings.Builder
		for _, word := range snakecaseRegex.Split(str, -1) {
			if word == "" {
				continue
			}
			if result.Len() > 0 {
				result.WriteString("_")
			}
			for i, c := range word {
				if unicode.IsUpper(c) && i > 0 && !unicode.IsUpper(rune(word[i-1])) {
					result.WriteString("_")
				}
				result.WriteRune(c)
			}
		}
		return strings.ToLower(result.String())
	}

	alphabet := []string{"a", "z", "A", "Z", "0", "9", "_", ".", "*", "-", "@", "#", " ", "`", "[", "é", "Ж", "\xff", "\x00", "界", "K"}
	rnd := rand.New(rand.NewPCG(1, 2))

	for range 200_000 {
		var sb strings.Builder
		for range rnd.IntN(12) {
			sb.WriteString(alphabet[rnd.IntN(len(alphabet))])
		}
		str := sb.String()

		if expected, v := columnifyRegex.ReplaceAllString(str, ""), inflector.Columnify(str); v != expected {
			t.Fatalf("[Columnify %q] expected %q, got %q", str, expected, v)
		}
		if expected, v := snakecase(str), inflector.Snakecase(str); v != expected {
			t.Fatalf("[Snakecase %q] expected %q, got %q", str, expected, v)
		}
	}
}
