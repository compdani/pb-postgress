PgBase Superuser dashboard UI
======================================================================

This is the PgBase Superuser dashboard UI (built with Shablon and Vite).

Although it could be used independently, it is intended to be embedded and extended
as part of the PgBase app executable (hence the `dist` directory and `embed.go` file).

> [!WARNING]
> Most dashboard internals are experimental. The settings-page helper below is
> available in PgBase.

## Add an app settings page

Ship a `main.js` with your Go app and append its filesystem to
`ServeEvent.UIExtensions`. The dashboard loads the script before it starts its
router. Apps can ship their settings pages with their binaries.

```go
// Imports: embed, io/fs, github.com/pocketbase/pocketbase/core

//go:embed adminui
var adminUI embed.FS

func registerAdminUI(app core.App) {
    app.OnServe().BindFunc(func(e *core.ServeEvent) error {
        assets, err := fs.Sub(adminUI, "adminui")
        if err != nil {
            return err
        }
        e.UIExtensions = append(e.UIExtensions, core.UIExtension{
            Name: "property",
            FS:   assets,
        })
        return e.Next()
    })
}
```

Call `registerAdminUI(app)` before starting PgBase. In `adminui/main.js`,
register the page with an app-specific ID and return its content.

```js
app.routes.settingsPage(
    { id: "property-notifications", label: "Property notifications", icon: "ri-notification-line" },
    () => t.section({ className: "block" }, t.p(null, "Manage Property Pocket notifications.")),
);
```

The page appears under **Settings → Extensions** and has its own bookmarkable
URL at `/_/#/settings/extensions/property-notifications`. The renderer may
return an element or a promise for one. Use `app.pb.send(...)` to load and save
settings through your app's own API routes. Bind those routes with
`apis.RequireSuperuserAuth()` and keep settings validation and persistence in
the app. The dashboard serves extension assets publicly, so keep secrets and
private configuration out of the bundled files.

For a standalone dashboard page, use `app.routes.superuserOnly(path, render)`
from the same extension script. Dashboard extensions run as trusted code in
the superuser UI and share its authenticated PocketBase client.

## Development

Download the repository and run the appropriate console commands:

```sh
# install dependencies
npm install

# start a dev server with hot reload at localhost:5173
npm run dev

# or generate production ready bundle in dist/ directory
npm run build
```
