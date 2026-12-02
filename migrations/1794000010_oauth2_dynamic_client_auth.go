package migrations

import "github.com/pocketbase/pocketbase/core"

func init() {
	core.SystemMigrations.Register(func(app core.App) error {
		col, err := app.FindCollectionByNameOrId("_oauth2ServerClients")
		if err != nil {
			return err
		}
		col.Fields.Add(
			&core.TextField{Name: "tokenAuthMethod", System: true},
			&core.TextField{Name: "secretHash", System: true, Hidden: true},
		)
		return app.Save(col)
	}, nil)
}
