package apis_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/pocketbase/pocketbase/tools/subscriptions"
)

// a stale stored token must not prevent signing in again
func TestStaleTokenSignIn(t *testing.T) {
	t.Parallel()

	const staleToken = "eyJhbGciOiJIUzI1NiJ9.eyJpZCI6IjRxMXhsY2xtZmxva3UzMyIsInR5cGUiOiJhdXRoIiwiY29sbGVjdGlvbklkIjoiX3BiX3VzZXJzX2F1dGhfIiwiZXhwIjoxNjQwOTkxNjYxLCJyZWZyZXNoYWJsZSI6dHJ1ZX0.2D3tmqPn3vc5LoqqCz8V-iCDVXo9soYiH0d32G7FQT4"

	app, err := tests.NewTestApp(t)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()

	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}

	client := subscriptions.NewDefaultClient()
	app.SubscriptionsBroker().Register(client)

	const base = "/api/collections/users"
	realtimeBody := func(topics string) string {
		return `{"clientId":"` + client.Id() + `","subscriptions":[` + topics + `]}`
	}

	// status 0 means anything but 401
	scenarios := []struct {
		method, url, body string
		status            int
	}{
		{http.MethodGet, base + "/auth-methods", "", 200},
		{http.MethodPost, base + "/auth-with-password", `{"identity":"test@example.com","password":"invalid"}`, 400},
		{http.MethodPost, base + "/auth-with-oauth2", `{}`, 0},
		{http.MethodPost, base + "/auth-with-otp", `{}`, 0},
		{http.MethodPost, base + "/auth-with-passkey", `{}`, 0},
		{http.MethodPost, base + "/request-otp", `{}`, 0},
		{http.MethodPost, base + "/request-passkey", `{}`, 0},
		{http.MethodPost, base + "/request-password-reset", `{}`, 0},
		{http.MethodPost, base + "/confirm-password-reset", `{}`, 0},
		{http.MethodPost, base + "/request-verification", `{}`, 0},
		{http.MethodPost, base + "/confirm-verification", `{}`, 0},
		{http.MethodPost, base + "/confirm-email-change", `{}`, 0},
		{http.MethodPost, "/api/realtime", realtimeBody(`"@oauth2"`), 204},

		// still rejected
		{http.MethodPost, "/api/realtime", realtimeBody(`"demo2/*"`), 401},
		{http.MethodPost, "/api/realtime", realtimeBody(`"@oauth2","demo2/*"`), 401},
		{http.MethodPost, "/api/realtime", realtimeBody(``), 401},
		{http.MethodPost, base + "/auth-refresh", "", 401},
		{http.MethodPost, base + "/request-email-change", `{}`, 401},
		{http.MethodPost, base + "/request-passkey-registration", `{}`, 401},
		{http.MethodGet, base + "/oauth2-server/userinfo", "", 401},
		{http.MethodGet, "/api/collections/demo2/records", "", 401},
	}

	for _, s := range scenarios {
		t.Run(s.url+s.body, func(t *testing.T) {
			req := httptest.NewRequest(s.method, s.url, strings.NewReader(s.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", staleToken)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != s.status && (s.status != 0 || rec.Code == 401) {
				t.Fatalf("expected status %d, got %d: %s", s.status, rec.Code, rec.Body.String())
			}
		})
	}
}
