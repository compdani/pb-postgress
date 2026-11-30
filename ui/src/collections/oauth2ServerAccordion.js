export function oauth2ServerAccordion(collection) {
    const uniqueId = "oauth2Server_" + app.utils.randomString();

    const data = store({
        get config() {
            if (!collection.oauth2Server) {
                collection.oauth2Server = {
                    enabled: false,
                    codeDuration: 120,
                    sessionDuration: 2592000,
                    clients: [],
                    popup: { enabled: false, origins: [] },
                };
            }

            if (!collection.oauth2Server.popup) {
                collection.oauth2Server.popup = { enabled: false, origins: [] };
            }

            if (!collection.oauth2Server.registration) {
                collection.oauth2Server.registration = { enabled: false, allowedRedirectHosts: [], rateLimit: 10 };
            }

            if (!Array.isArray(collection.oauth2Server.clients)) {
                collection.oauth2Server.clients = [];
            }

            return collection.oauth2Server;
        },
        get baseURL() {
            return app.pb.buildURL(
                "/api/collections/" + encodeURIComponent(collection.name || "COLLECTION") + "/oauth2-server",
            );
        },
    });

    // older collections can have no code duration saved, which is required once enabled
    function ensureDefaults() {
        if (!data.config.codeDuration) {
            data.config.codeDuration = 120;
        }
    }

    function clearClientErrors(index) {
        app.utils.deleteByPath(app.store.errors, "oauth2Server.clients." + index);
    }

    function addClient() {
        data.config.clients.push({
            id: "",
            name: "",
            secret: app.utils.randomSecret(40),
            redirectURIs: [],
        });

        if (data.config.clients.length == 1) {
            data.config.enabled = true;
            ensureDefaults();
        }
    }

    function clientCard(client, index) {
        const clientId = uniqueId + ".clients." + index;
        const prefix = "oauth2Server.clients." + index;

        return t.div(
            { className: "col-sm-12" },
            t.div(
                { className: "grid sm oauth2-server-client" },
                t.div(
                    { className: "col-sm-6" },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: clientId + ".id", textContent: "Client ID" }),
                        t.input({
                            id: clientId + ".id",
                            name: prefix + ".id",
                            type: "text",
                            required: true,
                            spellcheck: false,
                            placeholder: "eg. event-pocket",
                            value: () => client.id || "",
                            oninput: (e) => (client.id = e.target.value.trim()),
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-6" },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: clientId + ".name", textContent: "Display name" }),
                        t.input({
                            id: clientId + ".name",
                            name: prefix + ".name",
                            type: "text",
                            placeholder: "Shown on the sign-in page",
                            value: () => client.name || "",
                            oninput: (e) => (client.name = e.target.value),
                        }),
                    ),
                ),
                t.div(
                    { className: "col-sm-12" },
                    t.div(
                        { className: "field" },
                        t.input({
                            type: "checkbox",
                            id: clientId + ".public",
                            name: prefix + ".public",
                            checked: () => !!client.public,
                            onchange: (e) => {
                                client.public = e.target.checked;
                                client.secret = client.public ? "" : app.utils.randomSecret(40);
                            },
                        }),
                        t.label({
                            htmlFor: clientId + ".public",
                            textContent: "Public client (requires PKCE S256; no ID token)",
                        }),
                    ),
                    t.div(
                        { className: "field", hidden: () => !!client.public },
                        t.label({ htmlFor: clientId + ".secret", textContent: "Client secret" }),
                        t.input({
                            id: clientId + ".secret",
                            name: prefix + ".secret",
                            type: "text",
                            autocomplete: "off",
                            spellcheck: false,
                            disabled: () => !!client.public,
                            required: () => !client.public && typeof client.secret != "undefined",
                            placeholder: () => (typeof client.secret == "undefined" ? "* * * * * * (stored)" : ""),
                            value: () => client.secret || "",
                            oninput: (e) => (client.secret = e.target.value.trim()),
                        }),
                        t.button(
                            {
                                type: "button",
                                className: "btn secondary transparent sm m-t-5",
                                disabled: () => !!client.public,
                                onclick: () => (client.secret = app.utils.randomSecret(40)),
                            },
                            t.i({ className: "ri-refresh-line", ariaHidden: true }),
                            t.span({ className: "txt" }, "Generate new secret"),
                        ),
                    ),
                    t.div(
                        { className: "field-help", hidden: () => !!client.public },
                        () => {
                            if (typeof client.secret == "undefined") {
                                return "The stored secret is never shown again. Leave it as is to keep it.";
                            }

                            return "Copy the secret now. After saving it won't be shown again.";
                        },
                    ),
                ),
                t.div(
                    { className: "col-sm-12" },
                    t.div(
                        { className: "field" },
                        t.label({ htmlFor: clientId + ".redirectURIs", textContent: "Redirect URIs (one per line)" }),
                        t.textarea({
                            id: clientId + ".redirectURIs",
                            name: prefix + ".redirectURIs",
                            rows: 2,
                            required: true,
                            spellcheck: false,
                            placeholder: "https://example.com/auth/callback",
                            value: () => (client.redirectURIs || []).join("\n"),
                            onchange: (e) => {
                                client.redirectURIs = e.target.value
                                    .split("\n")
                                    .map((v) => v.trim())
                                    .filter(Boolean);
                            },
                        }),
                    ),
                    t.div(
                        { className: "field-help" },
                        "Exact match. Plain http is allowed only for localhost.",
                    ),
                ),
                t.div(
                    { className: "col-sm-12 txt-right" },
                    t.button(
                        {
                            type: "button",
                            className: "btn danger transparent sm",
                            onclick: () => {
                                app.modals.confirm(
                                    `Do you really want to remove client "${
                                        client.name || client.id || "new client"
                                    }"?`,
                                    () => {
                                        clearClientErrors(index);
                                        data.config.clients.splice(index, 1);

                                        if (
                                            data.config.clients.length == 0 && !data.config.popup.enabled
                                            && !data.config.registration.enabled
                                        ) {
                                            data.config.enabled = false;
                                        }
                                    },
                                );
                            },
                        },
                        t.i({ className: "ri-delete-bin-7-line", ariaHidden: true }),
                        t.span({ className: "txt" }, "Remove client"),
                    ),
                ),
                t.div({ className: "col-sm-12" }, t.hr()),
            ),
        );
    }

    return t.details(
        {
            pbEvent: "oauth2ServerAccordion",
            name: "auth-methods",
            className: "accordion oauth2-server-accordion",
        },
        t.summary(
            null,
            t.i({ className: "ri-key-2-line", ariaHidden: true }),
            t.span({ className: "txt", textContent: "OAuth2 server (sign in other apps)" }),
            t.span({
                className: () => `label m-l-auto ${data.config.enabled ? "success" : ""}`,
                textContent: () => (data.config.enabled ? "Enabled" : "Disabled"),
            }),
            () => {
                if (app.utils.isEmpty(app.store.errors?.oauth2Server)) {
                    return;
                }

                return t.i({
                    className: "ri-error-warning-fill txt-danger",
                    ariaDescription: app.attrs.tooltip("Has errors", "left"),
                });
            },
        ),
        t.div(
            { className: "grid sm" },
            t.div(
                { className: "col-sm-12" },
                t.div(
                    { className: "alert info" },
                    t.div(
                        { className: "content" },
                        t.p(
                            null,
                            "Lets other apps sign in records of this collection with the OAuth2 authorization code flow (PKCE S256 supported). "
                                + "The issued access token is the regular auth token of this collection.",
                        ),
                        t.p(
                            null,
                            "Discovery: ",
                            t.code(null, () => data.baseURL + "/.well-known/openid-configuration"),
                        ),
                        t.p(
                            null,
                            "To sign in another PgBase app with it (popup + realtime, passkeys on this single domain), "
                                + "add an OIDC provider in that app's auth collection with the client id/secret and:",
                        ),
                        t.p(null, "Auth URL: ", t.code(null, () => data.baseURL + "/authorize")),
                        t.p(null, "Token URL: ", t.code(null, () => data.baseURL + "/token")),
                        t.p(null, "User info URL: ", t.code(null, () => data.baseURL + "/userinfo")),
                        t.p(
                            null,
                            "and register ",
                            t.code(null, "https://<that app>/api/oauth2-redirect"),
                            " as the client redirect URI. Apps sharing this database sign in the same record.",
                        ),
                    ),
                ),
            ),
            t.div(
                { className: "col-sm-6" },
                t.div(
                    { className: "field" },
                    t.input({
                        type: "checkbox",
                        id: uniqueId + ".enabled",
                        name: "oauth2Server.enabled",
                        className: "switch",
                        checked: () => data.config.enabled,
                        onchange: (e) => {
                            data.config.enabled = e.target.checked;
                            if (e.target.checked) {
                                ensureDefaults();
                            }
                        },
                    }),
                    t.label({ htmlFor: uniqueId + ".enabled", textContent: "Enable" }),
                ),
            ),
            t.div(
                { className: "col-sm-6" },
                t.div(
                    { className: "field" },
                    t.label({
                        htmlFor: uniqueId + ".codeDuration",
                        textContent: "Authorization code duration (in seconds)",
                    }),
                    t.input({
                        type: "number",
                        id: uniqueId + ".codeDuration",
                        name: "oauth2Server.codeDuration",
                        min: 10,
                        max: 600,
                        step: 1,
                        required: () => data.config.enabled,
                        value: () => data.config.codeDuration || "",
                        oninput: (e) => (data.config.codeDuration = parseInt(e.target.value, 10)),
                    }),
                ),
            ),
            t.div(
                { className: "col-sm-12" },
                t.div(
                    { className: "field" },
                    t.label({
                        htmlFor: uniqueId + ".sessionDuration",
                        textContent: "Remember sign-in for (in seconds, 0 = always ask)",
                    }),
                    t.input({
                        type: "number",
                        id: uniqueId + ".sessionDuration",
                        name: "oauth2Server.sessionDuration",
                        min: 0,
                        max: 31536000,
                        step: 1,
                        value: () => data.config.sessionDuration ?? 0,
                        oninput: (e) => (data.config.sessionDuration = parseInt(e.target.value, 10) || 0),
                    }),
                ),
                t.div(
                    { className: "field-help" },
                    "Single sign-on: while remembered, other apps sign the user in without showing this page again. "
                        + "Ends on sign out (/oauth2-server/logout), password change or expiry. 2592000 = 30 days.",
                ),
            ),
            t.div(
                { className: "col-sm-12" },
                t.div(
                    { className: "field" },
                    t.input({
                        type: "checkbox",
                        id: uniqueId + ".popup.enabled",
                        name: "oauth2Server.popup.enabled",
                        className: "switch",
                        checked: () => data.config.popup.enabled,
                        onchange: (e) => {
                            data.config.popup.enabled = e.target.checked;
                            if (e.target.checked) {
                                data.config.enabled = true;
                                ensureDefaults();
                            }
                        },
                    }),
                    t.label({
                        htmlFor: uniqueId + ".popup.enabled",
                        textContent: "Popup sign-in for your own frontends (no client needed)",
                    }),
                ),
                t.div(
                    { className: "field-help" },
                    "Your frontend signs in with a popup on this page, without handling the password: ",
                    t.code(
                        null,
                        "await pb.collection(\"" + (collection.name || "COLLECTION")
                            + "\").authWithOAuth2({ provider: \"sso\" })",
                    ),
                    ". No extra setup, it appears as the \"sso\" provider for the allowed origins below.",
                ),
            ),
            () => {
                if (!data.config.popup.enabled) {
                    return;
                }

                return t.div(
                    { className: "col-sm-12" },
                    t.div(
                        { className: "field" },
                        t.label({
                            htmlFor: uniqueId + ".popup.origins",
                            textContent: "Popup sign-in allowed origins (one per line)",
                        }),
                        t.textarea({
                            id: uniqueId + ".popup.origins",
                            name: "oauth2Server.popup.origins",
                            rows: 2,
                            spellcheck: false,
                            placeholder: "https://app.example.com\nhttp://localhost:5173",
                            value: () => (data.config.popup.origins || []).join("\n"),
                            onchange: (e) => {
                                data.config.popup.origins = e.target.value
                                    .split("\n")
                                    .map((v) => v.trim())
                                    .filter(Boolean);
                            },
                        }),
                    ),
                    t.div(
                        { className: "field-help" },
                        "Sites that may open the popup. Only the Application URL (and this server on localhost) is allowed implicitly, so list every other frontend origin.",
                    ),
                );
            },
            t.div(
                { className: "col-sm-12" },
                t.div(
                    { className: "field" },
                    t.label({
                        htmlFor: uniqueId + ".issuerURL",
                        textContent: "Sign-in app URL",
                    }),
                    t.input({
                        id: uniqueId + ".issuerURL",
                        name: "oauth2Server.issuerURL",
                        type: "url",
                        spellcheck: false,
                        placeholder: "https://pocket.example.com",
                        value: () => data.config.issuerURL || "",
                        onchange: (e) => data.config.issuerURL = e.target.value.trim(),
                    }),
                ),
                t.div(
                    { className: "field-help" },
                    "Public address of the app that hosts the sign-in when several apps share this database. Every app then uses it as the issuer and redirects its sign-in page there (the popup sign-in stays on each app). Leave empty to use each app's Application URL.",
                ),
            ),
            t.div(
                { className: "col-sm-12" },
                t.div(
                    { className: "field" },
                    t.input({
                        type: "checkbox",
                        id: uniqueId + ".registration.enabled",
                        name: "oauth2Server.registration.enabled",
                        className: "switch",
                        checked: () => !!data.config.registration.enabled,
                        onchange: (e) => {
                            data.config.registration.enabled = e.target.checked;
                            ensureDefaults();
                        },
                    }),
                    t.label({
                        htmlFor: uniqueId + ".registration.enabled",
                        textContent: "Dynamic registration (unverified public clients)",
                    }),
                ),
                t.div(
                    { className: "field-help" },
                    "Manage self-registered clients in the ",
                    t.code(null, "_oauth2ServerClients"),
                    " system collection. Delete a record or set revoked to revoke future grants and exchanges. Existing access tokens remain valid.",
                ),
            ),
            () => {
                if (!data.config.registration.enabled) {
                    return;
                }

                return t.div(
                    { className: "col-sm-12" },
                    t.div(
                        { className: "field" },
                        t.label({
                            htmlFor: uniqueId + ".registration.allowedRedirectHosts",
                            textContent: "Allowed redirect hosts (one per line)",
                        }),
                        t.textarea({
                            id: uniqueId + ".registration.allowedRedirectHosts",
                            name: "oauth2Server.registration.allowedRedirectHosts",
                            rows: 2,
                            spellcheck: false,
                            placeholder: "app.example.com",
                            value: () => (data.config.registration.allowedRedirectHosts || []).join("\n"),
                            onchange: (e) => {
                                data.config.registration.allowedRedirectHosts = e.target.value
                                    .split("\n")
                                    .map((v) => v.trim())
                                    .filter(Boolean);
                            },
                        }),
                    ),
                    t.div({ className: "field-help" }, "Leave empty to allow all HTTPS hosts."),
                );
            },
            () => {
                if (!data.config.registration.enabled) {
                    return;
                }

                return t.div(
                    { className: "col-sm-12" },
                    t.div(
                        { className: "field" },
                        t.label({
                            htmlFor: uniqueId + ".registration.rateLimit",
                            textContent: "Registrations per IP per hour (0 = default 10)",
                        }),
                        t.input({
                            type: "number",
                            id: uniqueId + ".registration.rateLimit",
                            name: "oauth2Server.registration.rateLimit",
                            min: 0,
                            max: 10000,
                            step: 1,
                            value: () => data.config.registration.rateLimit ?? 0,
                            oninput: (e) => (data.config.registration.rateLimit = parseInt(e.target.value, 10) || 0),
                        }),
                    ),
                );
            },
            t.div(
                { className: "col-sm-12" },
                t.div(
                    { className: "field" },
                    t.input({
                        type: "checkbox",
                        id: uniqueId + ".rootDiscovery",
                        name: "oauth2Server.rootDiscovery",
                        className: "switch",
                        checked: () => !!data.config.rootDiscovery,
                        onchange: (e) => (data.config.rootDiscovery = e.target.checked),
                    }),
                    t.label({
                        htmlFor: uniqueId + ".rootDiscovery",
                        textContent: "Serve root discovery (only one auth collection)",
                    }),
                ),
            ),
            () => data.config.clients.map((client, index) => clientCard(client, index)),
            t.div(
                { className: "col-sm-12" },
                t.button(
                    {
                        type: "button",
                        className: "btn lg block secondary",
                        onclick: addClient,
                    },
                    t.i({ className: "ri-add-line", ariaHidden: true }),
                    t.span({ className: "txt" }, "Add client"),
                ),
            ),
        ),
    );
}
