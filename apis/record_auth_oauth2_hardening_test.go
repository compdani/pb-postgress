package apis_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"
)

const (
	oauth2TestPath   = "/api/collections/users/oauth2-server"
	hostedTestOrigin = "https://id.example.com"
)

func newHardenedOAuth2TestServer(t *testing.T) *oauth2TestServer {
	t.Helper()
	s := newOAuth2TestServer(t)
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.SessionDuration = 3600
	collection.OAuth2Server.RootDiscovery = true
	collection.OAuth2Server.Popup.Enabled = true
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *oauth2TestServer) hardenedForm() url.Values {
	form := s.authorizeParams(nil)
	form.Set("identity", "test@example.com")
	form.Set("password", "1234567890")
	return form
}

func (s *oauth2TestServer) hardenedRequest(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, hostedTestOrigin+path, strings.NewReader(body))
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

func (s *oauth2TestServer) hosted(method, path, body string, headers map[string]string, cookie *http.Cookie) *httptest.ResponseRecorder {
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	if method == http.MethodPost {
		h["Origin"] = hostedTestOrigin
	}
	for key, value := range headers {
		h[key] = value
	}
	if cookie != nil {
		h["Cookie"] = cookie.Name + "=" + cookie.Value
	}
	return s.hardenedRequest(method, path, body, h)
}

func oauth2TestBody(t *testing.T, res *httptest.ResponseRecorder, status int) map[string]any {
	t.Helper()
	if res.Code != status {
		t.Fatalf("expected status %d, got %d: %s", status, res.Code, res.Body)
	}
	var data map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func oauth2TestLocation(t *testing.T, res *httptest.ResponseRecorder, status int) url.Values {
	t.Helper()
	if res.Code != status {
		t.Fatalf("expected status %d, got %d: %s", status, res.Code, res.Body)
	}
	location, err := url.Parse(res.Header().Get("Location"))
	if err != nil || location.Host == "" {
		t.Fatalf("invalid redirect location %q: %v", res.Header().Get("Location"), err)
	}
	return location.Query()
}

func exchangeHardenedCode(t *testing.T, s *oauth2TestServer, code string) map[string]any {
	t.Helper()
	res := s.do(http.MethodPost, "/api/collections/users/oauth2-server/token", oauth2TestTokenForm(code, nil), nil)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("code exchange failed: %d %s", res.StatusCode, body)
	}
	var data map[string]any
	if err := json.NewDecoder(res.Body).Decode(&data); err != nil {
		t.Fatal(err)
	}
	return data
}

// hostedPlainRequest sends a request that reached the server as plain http
// (eg. behind a TLS terminating proxy).
func (s *oauth2TestServer) hostedPlainRequest(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://id.example.com"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

func TestHostedSubmitBehindTLSProxy(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	// the application url doesn't name the public host
	s.app.Settings().Meta.AppURL = "http://localhost:8090"

	login := oauth2TestPath + "/authorize"
	form := s.hardenedForm()

	proxy := map[string]string{"Origin": "https://id.example.com", "X-Forwarded-Proto": "https"}
	res := s.hostedPlainRequest(http.MethodPost, login, form.Encode(), proxy)
	if params := oauth2TestLocation(t, res, http.StatusSeeOther); params.Get("code") == "" {
		t.Fatalf("Expected an authorization code, got %v", params)
	}
	if cookies := res.Result().Cookies(); len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("Expected a Secure session cookie, got %v", cookies)
	}

	// a proxy that doesn't forward the scheme isn't supported (fails closed)
	res = s.hostedPlainRequest(http.MethodPost, login, form.Encode(), map[string]string{"Origin": "https://id.example.com"})
	if res.Code != http.StatusForbidden {
		t.Fatalf("Expected the post without the forwarded scheme to be rejected, got %d", res.Code)
	}

	res = s.hostedPlainRequest(http.MethodPost, login, form.Encode(), map[string]string{"Origin": "https://other.example.com", "X-Forwarded-Proto": "https"})
	if res.Code != http.StatusForbidden {
		t.Fatalf("Expected a cross-site post to be rejected, got %d", res.Code)
	}
}

func TestPopupOriginBehindTLSProxy(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "http://localhost:8090"
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.Popup.Origins = []string{"https://id.example.com"}
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}

	res := s.hostedPlainRequest(http.MethodGet, "/api/collections/users/auth-methods", "", map[string]string{
		"Sec-Fetch-Site":    "same-origin",
		"X-Forwarded-Proto": "https",
	})
	data := oauth2TestBody(t, res, http.StatusOK)

	authURL := ""
	providers, _ := data["oauth2"].(map[string]any)["providers"].([]any)
	for _, p := range providers {
		if p := p.(map[string]any); p["name"] == "sso" {
			authURL, _ = p["authURL"].(string)
		}
	}
	if !strings.HasPrefix(authURL, "https://id.example.com/api/collections/users/oauth2-server/authorize?") {
		t.Fatalf("Expected an https sso auth url, got %q (%v)", authURL, data)
	}
	if !strings.Contains(authURL, "popup_origin="+url.QueryEscape("https://id.example.com")) {
		t.Fatalf("Expected the sso code to be bound to the https origin, got %q", authURL)
	}
}

func TestOAuth2ServerBaseURLScheme(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "http://localhost:8090"
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.IssuerURL = ""
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}
	s.app.Settings().Meta.AppURL = ""

	scenarios := []struct{ target, proto, issuer string }{
		{"http://id.example.com", "", "http://id.example.com"},
		{"http://id.example.com", "https", "https://id.example.com"},
		{"http://id.example.com", "https, http", "https://id.example.com"},
		{"http://192.168.1.20:8090", "", "http://192.168.1.20:8090"},
		{"http://localhost:8090", "", "http://localhost:8090"},
		{"https://id.example.com", "http", "https://id.example.com"},
	}
	for _, sc := range scenarios {
		req := httptest.NewRequest(http.MethodGet, sc.target+oauth2TestPath+"/.well-known/openid-configuration", nil)
		if sc.proto != "" {
			req.Header.Set("X-Forwarded-Proto", sc.proto)
		}
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)
		data := oauth2TestBody(t, rec, http.StatusOK)
		if data["issuer"] != sc.issuer+oauth2TestPath {
			t.Fatalf("%s (%q): expected issuer %s, got %v", sc.target, sc.proto, sc.issuer+oauth2TestPath, data["issuer"])
		}
	}
}

func TestHostedSignInOverPlainHTTPOnLAN(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "http://localhost:8090"

	req := httptest.NewRequest(http.MethodPost, "http://192.168.1.20:8090"+oauth2TestPath+"/authorize", strings.NewReader(s.hardenedForm().Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://192.168.1.20:8090")
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)

	if params := oauth2TestLocation(t, rec, http.StatusSeeOther); params.Get("code") == "" {
		t.Fatalf("Expected an authorization code, got %v", params)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Secure {
		t.Fatalf("Expected a non-Secure session cookie over plain http, got %v", cookies)
	}
}

func TestHostedSubmitAppliesMethodRateLimit(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().RateLimits.Enabled = true
	s.app.Settings().RateLimits.Rules = []core.RateLimitRule{
		{Label: "users:authWithPassword", MaxRequests: 1, Duration: 60},
	}

	login := oauth2TestPath + "/authorize"
	form := s.hardenedForm()
	form.Set("password", "incorrect")

	if res := s.hosted(http.MethodPost, login, form.Encode(), nil, nil); res.Code != http.StatusBadRequest {
		t.Fatalf("Expected the first guess to be checked, got %d", res.Code)
	}
	if res := s.hosted(http.MethodPost, login, form.Encode(), nil, nil); res.Code != http.StatusTooManyRequests {
		t.Fatalf("Expected the authWithPassword rule to apply to the hosted form, got %d", res.Code)
	}

	// the hosted form and the endpoint share the counter
	direct := s.hardenedRequest(http.MethodPost, "/api/collections/users/auth-with-password",
		`{"identity":"test@example.com","password":"incorrect"}`, map[string]string{"Content-Type": "application/json"})
	if direct.Code != http.StatusTooManyRequests {
		t.Fatalf("Expected the endpoint to share the hosted form counter, got %d", direct.Code)
	}
}

func TestHostedSubmitSharesEndpointRateLimit(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().RateLimits.Enabled = true
	s.app.Settings().RateLimits.Rules = []core.RateLimitRule{
		{Label: "users:authWithPassword", MaxRequests: 1, Duration: 60},
	}

	direct := s.hardenedRequest(http.MethodPost, "/api/collections/users/auth-with-password",
		`{"identity":"test@example.com","password":"incorrect"}`, map[string]string{"Content-Type": "application/json"})
	if direct.Code != http.StatusBadRequest {
		t.Fatalf("Expected the first guess to be checked, got %d", direct.Code)
	}

	form := s.hardenedForm()
	form.Set("password", "incorrect")
	if res := s.hosted(http.MethodPost, oauth2TestPath+"/authorize", form.Encode(), nil, nil); res.Code != http.StatusTooManyRequests {
		t.Fatalf("Expected the hosted form to share the endpoint counter, got %d", res.Code)
	}
}

func TestHostedSubmitSharesEndpointGenericRules(t *testing.T) {
	t.Parallel()

	for _, label := range []string{"*:auth", "POST /api/collections/users/auth-with-password/", "/api/"} {
		t.Run(label, func(t *testing.T) {
			s := newHardenedOAuth2TestServer(t)
			s.app.Settings().RateLimits.Enabled = true
			s.app.Settings().RateLimits.Rules = []core.RateLimitRule{
				{Label: label, MaxRequests: 1, Duration: 60},
			}

			direct := s.hardenedRequest(http.MethodPost, "/api/collections/users/auth-with-password",
				`{"identity":"test@example.com","password":"incorrect"}`, map[string]string{"Content-Type": "application/json"})
			if direct.Code != http.StatusBadRequest {
				t.Fatalf("Expected the first guess to be checked, got %d", direct.Code)
			}

			form := s.hardenedForm()
			form.Set("password", "incorrect")
			if res := s.hosted(http.MethodPost, oauth2TestPath+"/authorize", form.Encode(), nil, nil); res.Code != http.StatusTooManyRequests {
				t.Fatalf("Expected the hosted form to share the endpoint counter, got %d", res.Code)
			}
		})
	}
}

func TestHostedSubmitUsesOnlyTheEndpointRule(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().RateLimits.Enabled = true
	s.app.Settings().RateLimits.Rules = []core.RateLimitRule{
		{Label: "users:authWithPassword", MaxRequests: 10, Duration: 60},
		{Label: "/api/", MaxRequests: 1, Duration: 60},
	}

	// like the endpoint, the hosted form is limited only by the authWithPassword rule
	form := s.hardenedForm()
	form.Set("password", "incorrect")
	for i := 0; i < 3; i++ {
		if res := s.hosted(http.MethodPost, oauth2TestPath+"/authorize", form.Encode(), nil, nil); res.Code != http.StatusBadRequest {
			t.Fatalf("Expected attempt %d to be checked, got %d", i+1, res.Code)
		}
	}
	direct := s.hardenedRequest(http.MethodPost, "/api/collections/users/auth-with-password",
		`{"identity":"test@example.com","password":"incorrect"}`, map[string]string{"Content-Type": "application/json"})
	if direct.Code != http.StatusBadRequest {
		t.Fatalf("Expected the shared counter to have allowances left, got %d", direct.Code)
	}
}

func TestHostedSubmitAppliesEndpointPathRateLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		useID      bool
		withMethod bool
	}{
		{name: "collection name with method", withMethod: true},
		{name: "collection name without method"},
		{name: "collection ID with method", useID: true, withMethod: true},
		{name: "collection ID without method", useID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHardenedOAuth2TestServer(t)
			collection, err := s.app.FindCollectionByNameOrId("users")
			if err != nil {
				t.Fatal(err)
			}
			identifier := collection.Name
			if tc.useID {
				identifier = collection.Id
			}
			collectionPath := "/api/collections/" + identifier
			path := collectionPath + "/auth-with-password"
			label := path
			if tc.withMethod {
				label = http.MethodPost + " " + path
			}
			s.app.Settings().RateLimits.Enabled = true
			s.app.Settings().RateLimits.Rules = []core.RateLimitRule{
				{Label: label, MaxRequests: 1, Duration: 60},
			}

			direct := s.hardenedRequest(http.MethodPost, path,
				`{"identity":"test@example.com","password":"incorrect"}`, map[string]string{"Content-Type": "application/json"})
			if direct.Code != http.StatusBadRequest {
				t.Fatalf("Expected the first guess to be checked, got %d: %s", direct.Code, direct.Body)
			}

			form := s.hardenedForm()
			form.Set("password", "incorrect")
			res := s.hosted(http.MethodPost, collectionPath+"/oauth2-server/authorize", form.Encode(), nil, nil)
			if res.Code != http.StatusTooManyRequests {
				t.Fatalf("Expected the hosted form to share the counter for %q, got %d", label, res.Code)
			}
		})
	}
}

func TestHostedSubmitRateLimitPrefersExactIdPathRule(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collectionPath := "/api/collections/" + collection.Id
	s.app.Settings().RateLimits.Enabled = true
	s.app.Settings().RateLimits.Rules = []core.RateLimitRule{
		{Label: "POST /api/collections/users/", MaxRequests: 100, Duration: 60},
		{Label: "POST " + collectionPath + "/auth-with-password", MaxRequests: 1, Duration: 60},
	}

	direct := s.hardenedRequest(http.MethodPost, collectionPath+"/auth-with-password",
		`{"identity":"test@example.com","password":"incorrect"}`, map[string]string{"Content-Type": "application/json"})
	if direct.Code != http.StatusBadRequest {
		t.Fatalf("Expected the first request to reach password validation, got %d: %s", direct.Code, direct.Body)
	}

	form := s.hardenedForm()
	form.Set("password", "incorrect")
	res := s.hosted(http.MethodPost, collectionPath+"/oauth2-server/authorize", form.Encode(), nil, nil)
	if res.Code != http.StatusTooManyRequests {
		t.Fatalf("Expected the hosted form to share the exact ID path counter, got %d", res.Code)
	}
}

func TestOAuth2ServerCollectionIdPaths(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}

	idPath := "/api/collections/" + collection.Id + "/oauth2-server"
	for _, path := range []string{idPath + "/.well-known/openid-configuration", "/.well-known/openid-configuration" + idPath} {
		data := oauth2TestBody(t, s.hardenedRequest(http.MethodGet, path, "", nil), http.StatusOK)
		if data["issuer"] != "https://id.example.com"+idPath {
			t.Fatalf("Expected the issuer to match the discovery url, got %v", data["issuer"])
		}
	}

	// a code issued under the id path keeps its issuer when exchanged under the name path
	values := oauth2TestLocation(t, s.hosted(http.MethodPost, idPath+"/authorize", s.hardenedForm().Encode(), nil, nil), http.StatusSeeOther)
	if values.Get("iss") != hostedTestOrigin+idPath {
		t.Fatalf("Unexpected authorization response issuer %q", values.Get("iss"))
	}
	tokens := exchangeHardenedCode(t, s, values.Get("code"))
	claims, err := security.ParseUnverifiedJWT(tokens["id_token"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if claims["iss"] != values.Get("iss") {
		t.Fatalf("Expected the id_token issuer %q, got %v", values.Get("iss"), claims["iss"])
	}

	// the root discovery keeps the collection name
	data := oauth2TestBody(t, s.hardenedRequest(http.MethodGet, "/.well-known/openid-configuration", "", nil), http.StatusOK)
	if data["issuer"] != hostedTestOrigin+oauth2TestPath {
		t.Fatalf("Unexpected root discovery issuer %v", data["issuer"])
	}
}

func TestOAuth2ServerJWKSExponent(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)

	// a key with a non-default public exponent
	key := testRSAKeyWithExponent(t, 3)
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.SigningKey = base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(key))
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}

	data := oauth2TestBody(t, s.hardenedRequest(http.MethodGet, oauth2TestPath+"/jwks", "", nil), http.StatusOK)
	keys, _ := data["keys"].([]any)
	if len(keys) != 1 {
		t.Fatalf("Expected one key, got %v", data)
	}
	raw, err := base64.RawURLEncoding.DecodeString(keys[0].(map[string]any)["e"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if e := new(big.Int).SetBytes(raw).Int64(); e != 3 {
		t.Fatalf("Expected the key exponent 3, got %d", e)
	}
}

func testRSAKeyWithExponent(t *testing.T, e int) *rsa.PrivateKey {
	t.Helper()
	exponent := big.NewInt(int64(e))
	one := big.NewInt(1)
	for {
		p, err := rand.Prime(rand.Reader, 1024)
		if err != nil {
			t.Fatal(err)
		}
		q, err := rand.Prime(rand.Reader, 1024)
		if err != nil {
			t.Fatal(err)
		}
		phi := new(big.Int).Mul(new(big.Int).Sub(p, one), new(big.Int).Sub(q, one))
		d := new(big.Int).ModInverse(exponent, phi)
		if d == nil || p.Cmp(q) == 0 {
			continue
		}
		key := &rsa.PrivateKey{PublicKey: rsa.PublicKey{N: new(big.Int).Mul(p, q), E: e}, D: d, Primes: []*big.Int{p, q}}
		key.Precompute()
		if key.N.BitLen() < 2048 {
			continue
		}
		return key
	}
}

func TestOIDCAuthTime(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	idTokenClaims := func(code string) jwt.MapClaims {
		t.Helper()
		tokens := exchangeHardenedCode(t, s, code)
		claims, err := security.ParseUnverifiedJWT(tokens["id_token"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return claims
	}

	user, err := s.app.FindAuthRecordByEmail("users", "test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	token, err := user.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	silent := s.hardenedRequest(http.MethodGet, oauth2TestPath+"/authorize?"+s.authorizeParams(map[string]string{"prompt": "none"}).Encode(), "", map[string]string{"Authorization": token})
	code := oauth2TestLocation(t, silent, http.StatusSeeOther).Get("code")
	if claims := idTokenClaims(code); claims["auth_time"] != nil {
		t.Fatalf("Expected no auth_time for silent authorization, got %v", claims["auth_time"])
	}

	// fresh sign-in on the hosted page
	before := time.Now().Unix()
	res := s.hosted(http.MethodPost, oauth2TestPath+"/authorize", s.hardenedForm().Encode(), nil, nil)
	params := oauth2TestLocation(t, res, http.StatusSeeOther)
	claims := idTokenClaims(params.Get("code"))
	if authTime, _ := claims["auth_time"].(float64); int64(authTime) < before-1 || int64(authTime) > time.Now().Unix()+1 {
		t.Fatalf("Expected a fresh auth_time, got %v", claims["auth_time"])
	}
	signedInAt := int64(claims["auth_time"].(float64))

	// remembered sign-in keeps the original time
	cookies := res.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("Expected the remembered session cookie, got %v", cookies)
	}
	cookieClaims, err := security.ParseUnverifiedJWT(cookies[0].Value)
	if err != nil || cookieClaims["authTime"] != claims["auth_time"] {
		t.Fatalf("Expected code and cookie to share the authentication time, got %v (%v)", cookieClaims, err)
	}
	time.Sleep(1100 * time.Millisecond)
	form := s.hardenedForm()
	form.Del("identity")
	form.Del("password")
	form.Set("prompt", "none")
	params = oauth2TestLocation(t, s.hosted(http.MethodGet, oauth2TestPath+"/authorize?"+form.Encode(), "", nil, cookies[0]), http.StatusFound)
	claims = idTokenClaims(params.Get("code"))
	if authTime, _ := claims["auth_time"].(float64); int64(authTime) != signedInAt {
		t.Fatalf("Expected the remembered auth_time %d, got %v", signedInAt, claims["auth_time"])
	}
}

func TestPasskeyConfigRequiresRPIDWithOrigins(t *testing.T) {
	t.Parallel()

	config := core.PasskeyConfig{Enabled: true, Origins: []string{"https://example.com"}}
	if err := config.Validate(); err == nil {
		t.Fatal("Expected custom origins without a relying party id to fail")
	}

	config.RPID = "example.com"
	if err := config.Validate(); err != nil {
		t.Fatalf("Expected a valid config, got %v", err)
	}
}

func TestHostedSessionCookieSecureOverTLS(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	// a leftover plain http application url for the same host
	s.app.Settings().Meta.AppURL = "http://id.example.com"

	res := s.hosted(http.MethodPost, oauth2TestPath+"/authorize", s.hardenedForm().Encode(), map[string]string{"Origin": hostedTestOrigin}, nil)
	oauth2TestLocation(t, res, http.StatusSeeOther)
	cookies := res.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("Expected a Secure session cookie over TLS, got %v", cookies)
	}
}

func TestHostedSessionCookieSecureWithDefaultPortAppURL(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "https://id.example.com:443"

	res := s.hostedPlainRequest(http.MethodPost, oauth2TestPath+"/authorize", s.hardenedForm().Encode(), map[string]string{"Origin": "https://id.example.com"})
	oauth2TestLocation(t, res, http.StatusSeeOther)
	cookies := res.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("Expected a Secure session cookie, got %v", cookies)
	}
}

func TestHostedSessionCookieSecureWithIPv6AppURL(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "https://[2001:db8:0:0:0:0:0:1]:443"

	req := httptest.NewRequest(http.MethodPost, "http://[2001:db8::1]"+oauth2TestPath+"/authorize", strings.NewReader(s.hardenedForm().Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://[2001:db8::1]")
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)

	oauth2TestLocation(t, rec, http.StatusSeeOther)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("Expected a Secure session cookie, got %v", cookies)
	}
}

func TestHostedProviderCallbackKeepsRequestHost(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "https://id.example.com:443"
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2.Enabled = true
	collection.OAuth2.Providers = []core.OAuth2ProviderConfig{{Name: hostedTestProvider, ClientId: "test", ClientSecret: "test"}}
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}

	form := s.hardenedForm()
	form.Del("identity")
	form.Del("password")
	form.Set("provider", hostedTestProvider)

	req := httptest.NewRequest(http.MethodPost, "http://id.example.com:443"+oauth2TestPath+"/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://id.example.com")
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("Expected a redirect to the provider, got %d: %s", rec.Code, rec.Body)
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := location.Query().Get("redirect_uri"); got != "https://id.example.com:443/api/oauth2-redirect" {
		t.Fatalf("Expected the callback to keep the request host, got %q", got)
	}
}

func TestHostedSubmitOriginChecks(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "http://localhost:8090"
	login := oauth2TestPath + "/authorize"

	scenarios := []struct {
		name   string
		target string
		proto  string
		origin string
		ok     bool
	}{
		{"tls request with its own origin", "https://id.example.com", "", "https://id.example.com", true},
		{"tls request with the http origin of the same host", "https://id.example.com", "", "http://id.example.com", false},
		{"plain request with its own origin", "http://id.example.com", "", "http://id.example.com", true},
		{"plain request with the https origin (no forwarded scheme)", "http://id.example.com", "", "https://id.example.com", false},
		{"proxied request with the https origin", "http://id.example.com", "https", "https://id.example.com", true},
		{"proxied request with the http origin", "http://id.example.com", "https", "http://id.example.com", false},
		{"proxied request with the https origin of another port", "http://id.example.com", "https", "https://id.example.com:8443", false},
		{"proxied request with another host", "http://id.example.com", "https", "https://other.example.com", false},
		{"ipv4 request with the ipv4-mapped ipv6 origin", "http://1.2.3.4", "https", "https://[::ffff:1.2.3.4]", false},
		{"proxied ipv4 request with its https origin", "http://1.2.3.4", "https", "https://1.2.3.4", true},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, sc.target+login, strings.NewReader(s.hardenedForm().Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", sc.origin)
			if sc.proto != "" {
				req.Header.Set("X-Forwarded-Proto", sc.proto)
			}
			rec := httptest.NewRecorder()
			s.handler.ServeHTTP(rec, req)

			if sc.ok && rec.Code != http.StatusSeeOther {
				t.Fatalf("Expected the post to be accepted, got %d: %s", rec.Code, rec.Body)
			}
			if !sc.ok && rec.Code != http.StatusForbidden {
				t.Fatalf("Expected the post to be rejected, got %d", rec.Code)
			}
		})
	}
}

func TestHostedSessionCookieSecureBehindProxyOnAnotherHost(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	// a plain http application url of another host
	s.app.Settings().Meta.AppURL = "http://localhost:8090"

	// a TLS terminating proxy for another public host, forwarding the scheme
	req := httptest.NewRequest(http.MethodPost, "http://login.example.com"+oauth2TestPath+"/authorize", strings.NewReader(s.hardenedForm().Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://login.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)

	oauth2TestLocation(t, rec, http.StatusSeeOther)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("Expected a Secure session cookie, got %v", cookies)
	}
}

func TestOAuth2ServerIssuerFollowsPublicURL(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.IssuerURL = ""
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}
	// the default application url of another host
	s.app.Settings().Meta.AppURL = "http://localhost:8090"

	req := httptest.NewRequest(http.MethodGet, "http://id.example.com"+oauth2TestPath+"/.well-known/openid-configuration", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	data := oauth2TestBody(t, rec, http.StatusOK)
	if data["issuer"] != "https://id.example.com"+oauth2TestPath {
		t.Fatalf("Expected the public issuer, got %v", data["issuer"])
	}
}

func TestPopupLoopbackOriginBehindProxy(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "http://localhost:8090"
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.Popup.Origins = nil
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "http://localhost/api/collections/users/auth-methods", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	data := oauth2TestBody(t, rec, http.StatusOK)

	found := false
	providers, _ := data["oauth2"].(map[string]any)["providers"].([]any)
	for _, p := range providers {
		if p := p.(map[string]any); p["name"] == "sso" {
			found = strings.HasPrefix(p["authURL"].(string), "https://localhost/")
		}
	}
	if !found {
		t.Fatalf("Expected the https loopback sso provider, got %v", data)
	}
}

func TestHostedProviderCallbackBehindProxy(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "http://localhost:8090"
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2.Enabled = true
	collection.OAuth2.Providers = []core.OAuth2ProviderConfig{{Name: hostedTestProvider, ClientId: "test", ClientSecret: "test"}}
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}

	form := s.hardenedForm()
	form.Del("identity")
	form.Del("password")
	form.Set("provider", hostedTestProvider)

	req := httptest.NewRequest(http.MethodPost, "http://login.example.com"+oauth2TestPath+"/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://login.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("Expected a redirect to the provider, got %d: %s", rec.Code, rec.Body)
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := location.Query().Get("redirect_uri"); got != "https://login.example.com/api/oauth2-redirect" {
		t.Fatalf("Expected the https callback, got %q", got)
	}
	for _, c := range rec.Result().Cookies() {
		if !c.Secure {
			t.Fatalf("Expected Secure cookies, got %v", c)
		}
	}
}

func TestHostedLogoutClearsBothCollectionPaths(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}

	// sign in through the name path
	res := s.hosted(http.MethodPost, oauth2TestPath+"/authorize", s.hardenedForm().Encode(), map[string]string{"Origin": hostedTestOrigin}, nil)
	oauth2TestLocation(t, res, http.StatusSeeOther)

	// sign out through the id path
	idPath := "/api/collections/" + collection.Id + "/oauth2-server"
	logout := s.hosted(http.MethodGet, idPath+"/logout", "", map[string]string{"Sec-Fetch-Site": "same-origin"}, nil)
	paths := map[string]bool{}
	for _, c := range logout.Result().Cookies() {
		if c.MaxAge < 0 {
			paths[c.Path] = true
		}
	}
	if !paths[oauth2TestPath] || !paths[idPath] {
		t.Fatalf("Expected the name and id path cookies to be cleared, got %v", logout.Result().Cookies())
	}
}

func TestOAuth2ServerSchemeDoesNotDependOnOrigin(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.IssuerURL = ""
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}
	s.app.Settings().Meta.AppURL = ""

	// the issuer is the same with or without a browser origin
	for _, origin := range []string{"", "https://id.example.com"} {
		req := httptest.NewRequest(http.MethodGet, "http://id.example.com"+oauth2TestPath+"/.well-known/openid-configuration", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)
		data := oauth2TestBody(t, rec, http.StatusOK)
		if data["issuer"] != "http://id.example.com"+oauth2TestPath {
			t.Fatalf("Expected the same issuer for origin %q, got %v", origin, data["issuer"])
		}
	}
}

func TestHostedSubmitRequiresOrigin(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	login := oauth2TestPath + "/authorize"

	for _, site := range []string{"", "same-origin"} {
		res := s.hosted(http.MethodPost, login, s.hardenedForm().Encode(), map[string]string{"Origin": "", "Sec-Fetch-Site": site}, nil)
		if res.Code != http.StatusForbidden {
			t.Fatalf("Expected a post without Origin (Sec-Fetch-Site %q) to be rejected, got %d", site, res.Code)
		}
		if cookies := res.Result().Cookies(); len(cookies) != 0 {
			t.Fatalf("Expected no cookies, got %v", cookies)
		}
	}
}

func TestPopupRedirectURLMustMatchPublicOrigin(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "http://localhost:8090"
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.Popup.Origins = nil
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}

	// an https (proxied) loopback server
	req := httptest.NewRequest(http.MethodGet, "http://localhost/api/collections/users/auth-methods", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	data := oauth2TestBody(t, rec, http.StatusOK)

	authURL := ""
	providers, _ := data["oauth2"].(map[string]any)["providers"].([]any)
	for _, p := range providers {
		if p := p.(map[string]any); p["name"] == "sso" {
			authURL, _ = p["authURL"].(string)
		}
	}
	if authURL == "" {
		t.Fatalf("Expected the sso provider, got %v", data)
	}

	for redirect, ok := range map[string]bool{
		"https://localhost/api/oauth2-redirect":         true,
		"https://localhost:443/api/oauth2-redirect":     true,
		"http://localhost/api/oauth2-redirect":          false,
		"https://other.example.com/api/oauth2-redirect": false,
	} {
		req := httptest.NewRequest(http.MethodGet, strings.Replace(authURL, "https://localhost", "http://localhost", 1)+url.QueryEscape(redirect), nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)

		rejected := rec.Code != http.StatusOK
		if ok == rejected {
			t.Fatalf("%s: expected accepted=%v, got %d %s", redirect, ok, rec.Code, rec.Body)
		}
	}
}

func TestOAuth2ServerIssuerWithoutDefaultPort(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.IssuerURL = ""
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}
	s.app.Settings().Meta.AppURL = ""

	for _, host := range []string{"id.example.com", "id.example.com:443"} {
		req := httptest.NewRequest(http.MethodGet, "http://"+host+oauth2TestPath+"/.well-known/openid-configuration", nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)
		data := oauth2TestBody(t, rec, http.StatusOK)
		if data["issuer"] != "https://id.example.com"+oauth2TestPath {
			t.Fatalf("%s: expected the issuer without the default port, got %v", host, data["issuer"])
		}
	}
}

func TestHostedProviderCallbackKeepsPublicScheme(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = "http://localhost:8090"
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2.Enabled = true
	collection.OAuth2.Providers = []core.OAuth2ProviderConfig{{Name: hostedTestProvider, ClientId: "abc", ClientSecret: "123"}}
	collection.OAuth2Server.IssuerURL = ""
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}
	user, err := s.app.FindAuthRecordByEmail("users", "test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	user.SetVerified(true)
	if err := s.app.Save(user); err != nil {
		t.Fatal(err)
	}

	idPath := "/api/collections/" + collection.Id + "/oauth2-server"
	form := s.hardenedForm()
	form.Del("identity")
	form.Del("password")
	form.Set("provider", hostedTestProvider)

	// the proxy forwards the scheme for the sign-in start...
	req := httptest.NewRequest(http.MethodPost, "http://login.example.com"+idPath+"/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://login.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	start := httptest.NewRecorder()
	s.handler.ServeHTTP(start, req)
	if start.Code != http.StatusSeeOther {
		t.Fatalf("Expected a redirect to the provider, got %d: %s", start.Code, start.Body)
	}
	provider, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	binding := start.Result().Cookies()
	if len(binding) == 0 {
		t.Fatal("Missing provider browser binding cookie")
	}

	// ...but not for the callback
	callback := "http://login.example.com/api/oauth2-redirect?" + url.Values{"state": {provider.Query().Get("state")}, "code": {"mock-code"}}.Encode()
	req = httptest.NewRequest(http.MethodGet, callback, nil)
	req.AddCookie(binding[0])
	res := httptest.NewRecorder()
	s.handler.ServeHTTP(res, req)

	params := oauth2TestLocation(t, res, http.StatusSeeOther)
	if params.Get("iss") != "https://login.example.com"+idPath {
		t.Fatalf("Expected the https issuer of the sign-in start, got %v", params)
	}
	sessions := 0
	for _, c := range res.Result().Cookies() {
		if c.MaxAge < 0 {
			continue
		}
		sessions++
		if c.Path != idPath {
			t.Fatalf("Expected the remembered cookie to use %s, got %s", idPath, c.Path)
		}
		if !c.Secure {
			t.Fatalf("Expected Secure cookies, got %v", c)
		}
	}
	if sessions == 0 {
		t.Fatalf("Expected the remembered session cookie, got %v", res.Result().Cookies())
	}
}

func TestHostedProviderCallbackOverHTTPSAfterHTTPStart(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().Meta.AppURL = ""
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2.Enabled = true
	collection.OAuth2.Providers = []core.OAuth2ProviderConfig{{Name: hostedTestProvider, ClientId: "abc", ClientSecret: "123"}}
	collection.OAuth2Server.IssuerURL = ""
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}
	user, err := s.app.FindAuthRecordByEmail("users", "test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	user.SetVerified(true)
	if err := s.app.Save(user); err != nil {
		t.Fatal(err)
	}

	form := s.hardenedForm()
	form.Del("identity")
	form.Del("password")
	form.Set("provider", hostedTestProvider)

	// the sign-in starts over plain http...
	req := httptest.NewRequest(http.MethodPost, "http://login.example.com"+oauth2TestPath+"/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://login.example.com")
	start := httptest.NewRecorder()
	s.handler.ServeHTTP(start, req)
	if start.Code != http.StatusSeeOther {
		t.Fatalf("Expected a redirect to the provider, got %d: %s", start.Code, start.Body)
	}
	provider, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	binding := start.Result().Cookies()
	if len(binding) == 0 {
		t.Fatal("Missing provider browser binding cookie")
	}

	// ...and the callback arrives over https (eg. https enabled in the meantime)
	callback := "https://login.example.com/api/oauth2-redirect?" + url.Values{"state": {provider.Query().Get("state")}, "code": {"mock-code"}}.Encode()
	req = httptest.NewRequest(http.MethodGet, callback, nil)
	req.AddCookie(binding[0])
	res := httptest.NewRecorder()
	s.handler.ServeHTTP(res, req)

	oauth2TestLocation(t, res, http.StatusSeeOther)
	sessions := 0
	for _, c := range res.Result().Cookies() {
		if c.MaxAge < 0 {
			continue
		}
		sessions++
		if !c.Secure {
			t.Fatalf("Expected a Secure cookie over https, got %v", c)
		}
	}
	if sessions == 0 {
		t.Fatalf("Expected the remembered session cookie, got %v", res.Result().Cookies())
	}
}

func TestHostedLogoutConfirmation(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	path := oauth2TestPath + "/logout"
	params := url.Values{
		"client_id":                {oauth2TestClientId},
		"post_logout_redirect_uri": {oauth2TestRedirectURI},
		"state":                    {"confirmed"},
	}
	for _, site := range []string{"", "cross-site", "same-site"} {
		res := s.hosted(http.MethodGet, path+"?"+params.Encode(), "", map[string]string{"Sec-Fetch-Site": site}, nil)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Sign out?") ||
			!strings.Contains(res.Body.String(), `name="state" value="confirmed"`) || len(res.Result().Cookies()) != 0 {
			t.Fatalf("expected confirmation for Sec-Fetch-Site %q, got %d with cookies %v", site, res.Code, res.Result().Cookies())
		}
	}

	for _, headers := range []map[string]string{
		{"Origin": ""},
		{"Origin": "null"},
		{"Origin": "https://other.example.com"},
		{"Sec-Fetch-Site": "cross-site"},
	} {
		res := s.hosted(http.MethodPost, path, params.Encode(), headers, nil)
		if res.Code != http.StatusForbidden || len(res.Result().Cookies()) != 0 {
			t.Fatalf("expected logout to be rejected for %v, got %d", headers, res.Code)
		}
	}

	res := s.hosted(http.MethodPost, path+"?state=query", params.Encode(), nil, nil)
	if q := oauth2TestLocation(t, res, http.StatusFound); q.Get("state") != "confirmed" {
		t.Fatalf("expected the form state, got %v", q)
	}
	if cookies := res.Result().Cookies(); len(cookies) != 2 || cookies[0].MaxAge >= 0 || cookies[1].MaxAge >= 0 {
		t.Fatalf("expected both session cookies to be cleared, got %v", cookies)
	}

	res = s.hosted(http.MethodPost, path+"?"+params.Encode(), "", nil, nil)
	if res.Code != http.StatusOK || res.Header().Get("Location") != "" {
		t.Fatalf("expected logout POST to use only form values, got %d %q", res.Code, res.Header().Get("Location"))
	}
}

func TestLogoutRedirectOnlyForConfiguredClients(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	collection.OAuth2Server.Registration = core.OAuth2ServerRegistrationConfig{
		Enabled:              true,
		AllowedRedirectHosts: []string{"client.example.com"},
	}
	if err := s.app.Save(collection); err != nil {
		t.Fatal(err)
	}

	const registeredRedirect = "https://client.example.com/callback"
	reg := oauth2TestBody(t, s.hardenedRequest(http.MethodPost, oauth2TestPath+"/register",
		`{"redirect_uris":["`+registeredRedirect+`"],"token_endpoint_auth_method":"none"}`,
		map[string]string{"Content-Type": "application/json"}), http.StatusCreated)
	clientID, _ := reg["client_id"].(string)
	if clientID == "" {
		t.Fatalf("Expected a registered client, got %v", reg)
	}

	for _, tc := range []struct {
		name         string
		clientID     string
		redirectURI  string
		wantStatus   int
		wantLocation string
	}{
		{"dynamically registered", clientID, registeredRedirect, http.StatusBadRequest, ""},
		{"configured", oauth2TestClientId, oauth2TestRedirectURI, http.StatusFound, oauth2TestRedirectURI + "?state=bye"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := url.Values{
				"client_id":                {tc.clientID},
				"post_logout_redirect_uri": {tc.redirectURI},
				"state":                    {"bye"},
			}
			res := s.hardenedRequest(http.MethodGet, oauth2TestPath+"/logout?"+query.Encode(), "",
				map[string]string{"Sec-Fetch-Site": "same-origin"})
			if location := res.Header().Get("Location"); res.Code != tc.wantStatus || location != tc.wantLocation {
				t.Fatalf("Expected status %d and Location %q, got %d and %q",
					tc.wantStatus, tc.wantLocation, res.Code, location)
			}
			if tc.wantStatus == http.StatusBadRequest && !strings.Contains(res.Body.String(), "The return address") {
				t.Fatal("Expected the logout error page")
			}
		})
	}
}

func TestHostedProviderSessionLifetime(t *testing.T) {
	t.Parallel()

	s := newHostedProvidersTestServer(t)
	_, cookie := s.startProvider(s.authorizeParams(nil), hostedTestProvider)
	if cookie.MaxAge != 900 {
		t.Fatalf("expected a 15-minute provider cookie, got %d seconds", cookie.MaxAge)
	}

	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	now := types.NowDateTime()
	for _, scenario := range []struct {
		kind    string
		age     time.Duration
		expired bool
	}{
		{core.PasskeySessionKindOAuth2Provider, 10 * time.Minute, false},
		{core.PasskeySessionKindOAuth2Provider, 16 * time.Minute, true},
		{core.PasskeySessionKindRegistration, 10 * time.Minute, true},
	} {
		session := core.NewPasskeySession(s.app)
		session.SetCollectionRef(collection.Id)
		session.SetKind(scenario.kind)
		session.SetData([]byte(`{"nonce":"test"}`))
		session.SetRaw("created", now.Add(-scenario.age))
		if err := s.app.Save(session); err != nil {
			t.Fatal(err)
		}
		if got := session.HasExpired(); got != scenario.expired {
			t.Errorf("HasExpired for %s at %s = %v", scenario.kind, scenario.age, got)
		}
		if err := s.app.DeleteExpiredPasskeySessions(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.app.FindPasskeySessionById(session.Id); (err != nil) != scenario.expired {
			t.Errorf("cleanup for %s at %s returned %v", scenario.kind, scenario.age, err)
		}
	}
}

func TestHostedSubmitAppliesPasskeyRateLimit(t *testing.T) {
	t.Parallel()

	s := newHardenedOAuth2TestServer(t)
	s.app.Settings().RateLimits.Enabled = true
	s.app.Settings().RateLimits.Rules = []core.RateLimitRule{
		{Label: "users:authWithPasskey", MaxRequests: 0, Duration: 60},
	}

	form := s.hardenedForm()
	form.Set("passkey_session", "example")
	res := s.hosted(http.MethodPost, oauth2TestPath+"/authorize", form.Encode(), nil, nil)
	if res.Code != http.StatusTooManyRequests {
		t.Fatalf("Expected the authWithPasskey rule to apply to the hosted form, got %d", res.Code)
	}
}
