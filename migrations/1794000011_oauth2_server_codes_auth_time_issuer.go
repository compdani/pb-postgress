package migrations

import (
	"github.com/pocketbase/pocketbase/core"
)

// adds the sign-in time and the issuer of the authorization codes
// (reported as the id_token "auth_time" and "iss" claims)
func init() {
	core.SystemMigrations.Register(func(txApp core.App) error {
		col, err := txApp.FindCollectionByNameOrId(core.CollectionNameOAuth2Codes)
		if err != nil {
			return err
		}

		if col.Fields.GetByName("authTime") == nil {
			col.Fields.Add(&core.NumberField{Name: "authTime", System: true, OnlyInt: true})
		}
		if col.Fields.GetByName("issuer") == nil {
			col.Fields.Add(&core.TextField{Name: "issuer", System: true, Max: 2048})
		}

		return txApp.Save(col)
	}, func(txApp core.App) error {
		col, err := txApp.FindCollectionByNameOrId(core.CollectionNameOAuth2Codes)
		if err != nil {
			return nil
		}

		// system fields can't be removed, so they are unmarked first
		for _, name := range []string{"authTime", "issuer"} {
			if field := col.Fields.GetByName(name); field != nil {
				field.SetSystem(false)
			}
		}
		if err := txApp.Save(col); err != nil {
			return err
		}

		col.Fields.RemoveByName("authTime")
		col.Fields.RemoveByName("issuer")

		return txApp.Save(col)
	})
}
