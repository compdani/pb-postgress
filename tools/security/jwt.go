package security

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// ParseUnverifiedJWT parses JWT and returns its claims
// but DOES NOT verify the signature.
//
// It verifies only the exp, iat and nbf claims.
func ParseUnverifiedJWT(token string) (jwt.MapClaims, error) {
	claims := jwt.MapClaims{}

	parser := &jwt.Parser{}
	_, _, err := parser.ParseUnverified(token, claims)

	if err == nil {
		err = jwt.NewValidator(jwt.WithIssuedAt()).Validate(claims)
	}

	return claims, err
}

// UnverifiedJWT is a parsed JWT whose signature is not verified yet.
type UnverifiedJWT struct {
	token  *jwt.Token
	claims jwt.MapClaims
}

// DecodeJWT is similar to [ParseUnverifiedJWT] but it allows
// verifying the token later without having to parse it again.
//
// It is intended for the tokens whose key depends on their claims.
func DecodeJWT(token string) (*UnverifiedJWT, error) {
	claims := jwt.MapClaims{}

	parsed, _, err := (&jwt.Parser{}).ParseUnverified(token, claims)
	if err != nil {
		return nil, err
	}

	if err := jwt.NewValidator(jwt.WithIssuedAt()).Validate(claims); err != nil {
		return nil, err
	}

	return &UnverifiedJWT{token: parsed, claims: claims}, nil
}

// UnverifiedClaims returns the token claims.
//
// They MUST NOT be trusted before a successful [UnverifiedJWT.Verify] call.
func (t *UnverifiedJWT) UnverifiedClaims() jwt.MapClaims {
	return t.claims
}

// Verify checks the token signature and its time based claims.
//
// It accepts and rejects the same tokens as [ParseJWT].
func (t *UnverifiedJWT) Verify(verificationKey string) error {
	// note: the algorithm is specified by the token, so it must be always checked
	if t.token.Method != jwt.SigningMethodHS256 {
		return fmt.Errorf("%w: signing method %v is invalid", jwt.ErrTokenSignatureInvalid, t.token.Method.Alg())
	}

	// everything before the last delimiter, aka. "header.claims"
	signed := t.token.Raw[:strings.LastIndexByte(t.token.Raw, '.')]

	if err := t.token.Method.Verify(signed, t.token.Signature, []byte(verificationKey)); err != nil {
		return fmt.Errorf("%w: %w", jwt.ErrTokenSignatureInvalid, err)
	}

	if err := jwt.NewValidator().Validate(t.claims); err != nil {
		return fmt.Errorf("%w: %w", jwt.ErrTokenInvalidClaims, err)
	}

	return nil
}

// ParseJWT verifies and parses JWT and returns its claims.
func ParseJWT(token string, verificationKey string) (jwt.MapClaims, error) {
	parser := jwt.NewParser(jwt.WithValidMethods([]string{"HS256"}))

	parsedToken, err := parser.Parse(token, func(t *jwt.Token) (any, error) {
		return []byte(verificationKey), nil
	})
	if err != nil {
		return nil, err
	}

	if claims, ok := parsedToken.Claims.(jwt.MapClaims); ok && parsedToken.Valid {
		return claims, nil
	}

	return nil, errors.New("unable to parse token")
}

// NewJWT generates and returns new HS256 signed JWT.
func NewJWT(payload jwt.MapClaims, signingKey string, duration time.Duration) (string, error) {
	claims := jwt.MapClaims{
		// @todo consider with the refactoring to either remove the
		// duration argument or make it always take precedence?
		"exp": time.Now().Add(duration).Unix(),
	}

	for k, v := range payload {
		claims[k] = v
	}

	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(signingKey))
}
