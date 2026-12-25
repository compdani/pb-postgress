package apis_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/compdani/pb-postgress/apis"
	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
)

// The rules that are evaluated without a query must have the same
// outcome as their equivalents that are checked in the database.
func TestRecordCrudStaticRules(t *testing.T) {
	t.Parallel()

	app, _ := tests.NewTestApp(t)
	defer app.Cleanup()

	user, err := app.FindAuthRecordByEmail("users", "test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	userToken, err := user.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	superuser, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, "test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	superuserToken, err := superuser.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}

	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}

	do := func(method, url, token, body string) (int, string) {
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	signed := `@request.auth.id != ""`

	for name, rule := range map[string]string{
		"static_rule": signed,
		"query_rule":  signed + ` && (id != "" || id = "")`,
	} {
		_, isStatic := core.EvalStaticRule(user.Collection(), rule, &core.RequestInfo{Auth: user})
		if isStatic != (name == "static_rule") {
			t.Fatalf("[%s] unexpected static state %v", name, isStatic)
		}

		collection := core.NewBaseCollection(name)
		collection.Fields.Add(&core.TextField{Name: "title"})
		collection.ListRule, collection.ViewRule = &rule, &rule
		collection.CreateRule, collection.UpdateRule, collection.DeleteRule = &rule, &rule, &rule
		if err := app.Save(collection); err != nil {
			t.Fatal(err)
		}

		base := "/api/collections/" + name + "/records"

		for _, client := range []struct {
			name    string
			token   string
			allowed bool
		}{
			{"guest", "", false},
			{"user", userToken, true},
			{"superuser", superuserToken, true},
		} {
			record := core.NewRecord(collection)
			record.Set("title", "test")
			if err := app.Save(record); err != nil {
				t.Fatal(err)
			}

			total, err := app.CountRecords(collection)
			if err != nil {
				t.Fatal(err)
			}

			check := func(label string, method, url, body string, allowedStatus, deniedStatus int) string {
				t.Helper()
				expected := deniedStatus
				if client.allowed {
					expected = allowedStatus
				}
				status, response := do(method, url, client.token, body)
				if status != expected {
					t.Errorf("[%s %s %s] expected status %d, got %d: %s", name, client.name, label, expected, status, response)
				}
				return response
			}

			response := check("list", http.MethodGet, base, "", 200, 200)
			if strings.Contains(response, record.Id) != client.allowed || strings.Contains(response, `"totalItems":0`) == client.allowed {
				t.Errorf("[%s %s] unexpected list: %s", name, client.name, response)
			}
			check("list with invalid filter", http.MethodGet, base+"?filter=missing=1", "", 400, 400)

			check("view", http.MethodGet, base+"/"+record.Id, "", 200, 404)
			check("view missing", http.MethodGet, base+"/missing", "", 404, 404)
			check("update", http.MethodPatch, base+"/"+record.Id, `{"title":"new"}`, 200, 404)
			check("update missing", http.MethodPatch, base+"/missing", `{"title":"new"}`, 404, 404)
			check("create", http.MethodPost, base, `{"title":"created"}`, 200, 400)

			newTotal, err := app.CountRecords(collection)
			if err != nil {
				t.Fatal(err)
			}
			if (newTotal == total+1) != client.allowed || (newTotal == total) == client.allowed {
				t.Errorf("[%s %s] unexpected total %d -> %d", name, client.name, total, newTotal)
			}
			latest, err := app.FindRecordById(collection, record.Id)
			if err != nil {
				t.Fatal(err)
			}
			if (latest.GetString("title") == "new") != client.allowed {
				t.Errorf("[%s %s] unexpected title %q", name, client.name, latest.GetString("title"))
			}

			check("delete", http.MethodDelete, base+"/"+record.Id, "", 204, 404)
			check("delete missing", http.MethodDelete, base+"/missing", "", 404, 404)
			if _, err := app.FindRecordById(collection, record.Id); (err != nil) != client.allowed {
				t.Errorf("[%s %s] unexpected delete result %v", name, client.name, err)
			}
		}
	}
}
