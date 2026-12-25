package security_test

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/compdani/pb-postgress/tools/security"
	"github.com/golang-jwt/jwt/v5"
)

// DecodeJWT and Verify must accept the same tokens as ParseUnverifiedJWT followed by ParseJWT.
func TestDecodeJWTEquivalence(t *testing.T) {
	const key = "test_key"

	sign := func(method jwt.SigningMethod, signingKey any, claims jwt.MapClaims) string {
		token, err := jwt.NewWithClaims(method, claims).SignedString(signingKey)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	encode := func(str string) string { return base64.RawURLEncoding.EncodeToString([]byte(str)) }

	now := time.Now().Unix()
	valid := sign(jwt.SigningMethodHS256, []byte(key), jwt.MapClaims{"id": "a", "exp": now + 100})
	parts := strings.Split(valid, ".")

	tokens := map[string]string{
		"valid":            valid,
		"no exp":           sign(jwt.SigningMethodHS256, []byte(key), jwt.MapClaims{"id": "a"}),
		"empty claims":     sign(jwt.SigningMethodHS256, []byte(key), jwt.MapClaims{}),
		"null claims":      sign(jwt.SigningMethodHS256, []byte(key), nil),
		"wrong key":        sign(jwt.SigningMethodHS256, []byte("other"), jwt.MapClaims{"id": "a"}),
		"HS384":            sign(jwt.SigningMethodHS384, []byte(key), jwt.MapClaims{"id": "a"}),
		"HS512":            sign(jwt.SigningMethodHS512, []byte(key), jwt.MapClaims{"id": "a"}),
		"none":             sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, jwt.MapClaims{"id": "a"}),
		"none header":      encode(`{"alg":"none"}`) + "." + parts[1] + ".",
		"RS256 header":     encode(`{"alg":"RS256"}`) + "." + parts[1] + "." + parts[2],
		"unknown alg":      encode(`{"alg":"abc"}`) + "." + parts[1] + "." + parts[2],
		"missing alg":      encode(`{}`) + "." + parts[1] + "." + parts[2],
		"expired":          sign(jwt.SigningMethodHS256, []byte(key), jwt.MapClaims{"exp": now - 1}),
		"exp string":       sign(jwt.SigningMethodHS256, []byte(key), jwt.MapClaims{"exp": "abc"}),
		"nbf future":       sign(jwt.SigningMethodHS256, []byte(key), jwt.MapClaims{"nbf": now + 100}),
		"iat future":       sign(jwt.SigningMethodHS256, []byte(key), jwt.MapClaims{"iat": now + 100}),
		"iat past":         sign(jwt.SigningMethodHS256, []byte(key), jwt.MapClaims{"iat": now - 100}),
		"changed claims":   parts[0] + "." + encode(`{"id":"b"}`) + "." + parts[2],
		"no signature":     parts[0] + "." + parts[1] + ".",
		"short signature":  parts[0] + "." + parts[1] + "." + parts[2][:20],
		"2 parts":          parts[0] + "." + parts[1],
		"4 parts":          valid + ".a",
		"invalid base64":   parts[0] + "." + parts[1] + ".$$",
		"padded signature": valid + "=",
		"invalid json":     parts[0] + "." + encode(`{`) + "." + parts[2],
		"empty":            "",
		"dots":             "..",
	}

	for name, token := range tokens {
		t.Run(name, func(t *testing.T) {
			expectedClaims, unverifiedErr := security.ParseUnverifiedJWT(token)
			decoded, err := security.DecodeJWT(token)
			if (err != nil) != (unverifiedErr != nil) {
				t.Fatalf("Expected decode error %v, got %v", unverifiedErr, err)
			}
			if err != nil {
				return
			}

			if len(decoded.UnverifiedClaims()) != len(expectedClaims) || decoded.UnverifiedClaims()["id"] != expectedClaims["id"] {
				t.Fatalf("Expected claims %v, got %v", expectedClaims, decoded.UnverifiedClaims())
			}

			for _, k := range []string{key, "other", ""} {
				_, expectedErr := security.ParseJWT(token, k)
				if err := decoded.Verify(k); (err != nil) != (expectedErr != nil) {
					t.Fatalf("[%q] expected verify error %v, got %v", k, expectedErr, err)
				}
			}
		})
	}

	// expired after it was decoded (the precision is in seconds)
	short := sign(jwt.SigningMethodHS256, []byte(key), jwt.MapClaims{"exp": time.Now().Unix() + 2})
	decoded, err := security.DecodeJWT(short)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2100 * time.Millisecond)
	if err := decoded.Verify(key); err == nil {
		t.Fatal("Expected the token to be expired")
	}
}
