export function databaseAccordion(pageData) {
    function parseIntOrZero(val) {
        const parsed = parseInt(val, 10);
        return Number.isNaN(parsed) ? 0 : parsed;
    }

    function totalMaxConns() {
        const db = pageData.formSettings.database || {};
        return (db.maxWriteConns || 0) + (db.maxReadConns || 0);
    }

    return t.details(
        {
            pbEvent: "databaseAccordion",
            className: "accordion database-accordion",
            name: "settingsAccordion",
        },
        t.summary(
            null,
            t.i({ className: "ri-database-2-line", ariaHidden: true }),
            t.span({ className: "txt" }, "Database"),
            t.div({ className: "flex-fill" }),
            () => {
                const db = pageData.formSettings.database || {};
                return t.span(
                    { className: "label" },
                    `${db.maxWriteConns || 0} write / ${db.maxReadConns || 0} read`,
                );
            },
            () => {
                if (!app.utils.isEmpty(app.store.errors?.database)) {
                    return t.i({
                        className: "ri-error-warning-fill txt-danger",
                        ariaDescription: app.attrs.tooltip("Has errors", "left"),
                    });
                }
            },
        ),
        t.div(
            { className: "alert info m-b-sm" },
            t.div(
                { className: "content" },
                t.p(
                    null,
                    "Max PostgreSQL connections per instance: ",
                    t.strong(null, () => totalMaxConns()),
                    " (",
                    () => pageData.formSettings.database.maxWriteConns || 0,
                    " write + ",
                    () => pageData.formSettings.database.maxReadConns || 0,
                    " read).",
                ),
                t.p(
                    null,
                    "Changes apply immediately without restarting. When running multiple PgBase instances against one PostgreSQL server, keep total connections across all instances within PostgreSQL's ",
                    t.code(null, "max_connections"),
                    ".",
                ),
            ),
        ),
        t.div(
            { className: "grid sm" },
            t.div(
                { className: "col-lg-4" },
                t.div(
                    { className: "field" },
                    t.label(
                        { htmlFor: "database.maxWriteConns" },
                        t.span({ className: "txt" }, "Max write connections"),
                        t.i({
                            className: "ri-information-line link-faded",
                            ariaDescription: app.attrs.tooltip(
                                "Maximum concurrent PostgreSQL connections for write transactions (NonconcurrentDB). Default: 20 (min 1, max 50).",
                                "right",
                            ),
                        }),
                    ),
                    t.input({
                        id: "database.maxWriteConns",
                        name: "database.maxWriteConns",
                        type: "number",
                        min: 1,
                        max: 50,
                        step: 1,
                        required: true,
                        value: () => pageData.formSettings.database.maxWriteConns || "",
                        oninput: (e) => {
                            pageData.formSettings.database.maxWriteConns = parseIntOrZero(e.target.value);
                        },
                    }),
                ),
                t.div({ className: "field-help" }, "Default: 20 (min 1, max 50)."),
            ),
            t.div(
                { className: "col-lg-4" },
                t.div(
                    { className: "field" },
                    t.label(
                        { htmlFor: "database.maxReadConns" },
                        t.span({ className: "txt" }, "Max read connections"),
                        t.i({
                            className: "ri-information-line link-faded",
                            ariaDescription: app.attrs.tooltip(
                                "Maximum concurrent PostgreSQL connections for read queries and auxiliary activity logs (ConcurrentDB). Default: 120 (min 1, max 500).",
                                "right",
                            ),
                        }),
                    ),
                    t.input({
                        id: "database.maxReadConns",
                        name: "database.maxReadConns",
                        type: "number",
                        min: 1,
                        max: 500,
                        step: 1,
                        required: true,
                        value: () => pageData.formSettings.database.maxReadConns || "",
                        oninput: (e) => {
                            pageData.formSettings.database.maxReadConns = parseIntOrZero(e.target.value);
                        },
                    }),
                ),
                t.div({ className: "field-help" }, "Default: 120 (min 1, max 500)."),
            ),
            t.div(
                { className: "col-lg-4" },
                t.div(
                    { className: "field" },
                    t.label(
                        { htmlFor: "database.maxIdleConns" },
                        t.span({ className: "txt" }, "Max idle connections"),
                        t.i({
                            className: "ri-information-line link-faded",
                            ariaDescription: app.attrs.tooltip(
                                "Maximum idle PostgreSQL connections kept open per pool (automatically capped by each pool's max connections). Default: 15 (min 1, max 100).",
                                "right",
                            ),
                        }),
                    ),
                    t.input({
                        id: "database.maxIdleConns",
                        name: "database.maxIdleConns",
                        type: "number",
                        min: 1,
                        max: 100,
                        step: 1,
                        required: true,
                        value: () => pageData.formSettings.database.maxIdleConns || "",
                        oninput: (e) => {
                            pageData.formSettings.database.maxIdleConns = parseIntOrZero(e.target.value);
                        },
                    }),
                ),
                t.div({ className: "field-help" }, "Default: 15 per pool (min 1, max 100)."),
            ),
            t.div(
                { className: "col-lg-4" },
                t.div(
                    { className: "field" },
                    t.label(
                        { htmlFor: "database.queryTimeout" },
                        t.span({ className: "txt" }, "Query timeout (in seconds)"),
                        t.i({
                            className: "ri-information-line link-faded",
                            ariaDescription: app.attrs.tooltip(
                                "Overrides the default query timeout in seconds. Leave empty or 0 to use the server default (--queryTimeout flag, 30s). Max: 300s.",
                                "right",
                            ),
                        }),
                    ),
                    t.input({
                        id: "database.queryTimeout",
                        name: "database.queryTimeout",
                        type: "number",
                        min: 0,
                        max: 300,
                        step: 1,
                        placeholder: "Default (30s)",
                        value: () => pageData.formSettings.database.queryTimeout || "",
                        oninput: (e) => {
                            pageData.formSettings.database.queryTimeout = parseIntOrZero(e.target.value);
                        },
                    }),
                ),
                t.div({ className: "field-help" }, "Leave empty or 0 for server default (30s). Max: 300s."),
            ),
            t.div(
                { className: "col-lg-8 flex flex-align-center" },
                t.div(
                    { className: "field m-b-0" },
                    t.input({
                        id: "database.statementCache",
                        name: "database.statementCache",
                        type: "checkbox",
                        className: "switch",
                        checked: () => Boolean(pageData.formSettings.database.statementCache),
                        onchange: (e) => {
                            pageData.formSettings.database.statementCache = e.target.checked;
                        },
                    }),
                    t.label(
                        { htmlFor: "database.statementCache" },
                        t.span({ className: "txt" }, "Enable prepared statement cache"),
                        t.i({
                            className: "ri-information-line link-faded",
                            ariaDescription: app.attrs.tooltip(
                                "Caches frequently executed PostgreSQL record queries per connection. Disable if running behind a transaction-mode pooler like PgBouncer.",
                                "right",
                            ),
                        }),
                    ),
                ),
            ),
        ),
    );
}
