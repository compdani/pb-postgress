package migrations_test

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
)

func TestOAuth2CodesAuthTimeIssuerMigrationDownUp(t *testing.T) {
	app, err := tests.NewTestApp(t)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()

	const file = "1794000011_oauth2_server_codes_auth_time_issuer.go"
	var list core.MigrationsList
	for _, migration := range core.SystemMigrations.Items() {
		if migration.File == file {
			list.Add(migration)
		}
	}
	runner := core.NewMigrationsRunner(app, list)

	checkFields := func(present bool) {
		t.Helper()
		collection, err := app.FindCollectionByNameOrId(core.CollectionNameOAuth2Codes)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"authTime", "issuer"} {
			field := collection.Fields.GetByName(name)
			if (field != nil) != present || (present && !field.GetSystem()) {
				t.Fatalf("unexpected field %s: %#v", name, field)
			}
		}
	}
	if applied, err := runner.Down(1); err != nil || len(applied) != 1 || applied[0] != file {
		t.Fatalf("down: %v (%v)", applied, err)
	}
	checkFields(false)
	if applied, err := runner.Up(); err != nil || len(applied) != 1 || applied[0] != file {
		t.Fatalf("up: %v (%v)", applied, err)
	}
	checkFields(true)
}
