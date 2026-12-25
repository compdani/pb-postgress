package inflector

import (
	"regexp"
	"strings"
	"unicode"
)

// UcFirst converts the first character of a string into uppercase.
func UcFirst(str string) string {
	if str == "" {
		return ""
	}

	s := []rune(str)

	return string(unicode.ToUpper(s[0])) + string(s[1:])
}

// Columnify strips invalid db identifier characters.
func Columnify(str string) string {
	for i := 0; i < len(str); i++ {
		if isColumnChar(str[i]) {
			continue
		}

		// has at least one invalid character
		result := make([]byte, i, len(str))
		copy(result, str)
		for i++; i < len(str); i++ {
			if isColumnChar(str[i]) {
				result = append(result, str[i])
			}
		}

		return string(result)
	}

	return str
}

// isColumnChar reports whether c is one of the characters allowed by Columnify.
//
// Note that all bytes of the multi-byte (aka. non-ASCII) characters are invalid.
func isColumnChar(c byte) bool {
	switch c {
	case '_', '.', '*', '-', '@', '#':
		return true
	default:
		return isAlphanumeric(c)
	}
}

func isAlphanumeric(c byte) bool {
	return (c >= 'a' && c <= 'z') || isUpper(c) || (c >= '0' && c <= '9')
}

func isUpper(c byte) bool {
	return c >= 'A' && c <= 'Z'
}

// Sentenize converts and normalizes string into a sentence.
func Sentenize(str string) string {
	str = strings.TrimSpace(str)
	if str == "" {
		return ""
	}

	str = UcFirst(str)

	lastChar := str[len(str)-1:]
	if lastChar != "." && lastChar != "?" && lastChar != "!" {
		return str + "."
	}

	return str
}

// Sanitize sanitizes `str` by removing all characters satisfying `removePattern`.
// Returns an error if the pattern is not valid regex string.
func Sanitize(str string, removePattern string) (string, error) {
	exp, err := regexp.Compile(removePattern)
	if err != nil {
		return "", err
	}

	return exp.ReplaceAllString(str, ""), nil
}

// Snakecase removes all non word characters and converts any english text into a snakecase.
// "ABBREVIATIONS" are preserved, eg. "myTestDB" will become "my_test_db".
func Snakecase(str string) string {
	// the size is arbitrary and large enough for most of the strings
	var buf [64]byte
	result := buf[:0]

	// note: the bytes of the multi-byte characters are always non word ones
	var prev byte // the previous character of the current word (if any)
	for i := 0; i < len(str); i++ {
		c := str[i]

		// split at any non word character and underscore
		if !isAlphanumeric(c) {
			prev = 0
			continue
		}

		if prev == 0 {
			// new word
			if len(result) > 0 {
				result = append(result, '_')
			}
		} else if isUpper(c) && !isUpper(prev) {
			// is not a following uppercase character
			result = append(result, '_')
		}

		prev = c

		if isUpper(c) {
			c += 'a' - 'A'
		}
		result = append(result, c)
	}

	return string(result)
}

// Camelize converts the provided string to its "CamelCased" version
// (non alphanumeric characters are removed).
//
// For example:
//
//	inflector.Camelize("send_email") // "SendEmail"
func Camelize(str string) string {
	var result strings.Builder

	var isPrevSpecial bool

	for _, c := range str {
		if !unicode.IsLetter(c) && !unicode.IsNumber(c) {
			isPrevSpecial = true
			continue
		}

		if isPrevSpecial || result.Len() == 0 {
			isPrevSpecial = false
			result.WriteRune(unicode.ToUpper(c))
		} else {
			result.WriteRune(c)
		}
	}

	return result.String()
}
