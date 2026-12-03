import { pageSuperuserLogin } from "@/auth/pageSuperuserLogin";
import { pageCollections } from "@/collections/pageCollections";
import { pageLogs } from "@/logs/pageLogs";
import { pageApplicationSettings } from "@/settings/application/pageApplicationSettings";
import { pageBackupsSettings } from "@/settings/backups/pageBackupsSettings";
import { pageCronsSettings } from "@/settings/crons/pageCronsSettings";
import { pageInstanceCollections } from "@/settings/instance/pageInstanceCollections";
import { pageMailSettings } from "@/settings/mail/pageMailSettings";
import { settingsSidebar } from "@/settings/settingsSidebar";
import { pageSQLConsole } from "@/settings/sql/pageSQLConsole";
import { pageStorageSettings } from "@/settings/storage/pageStorageSettings";
import { pageExportCollections } from "@/settings/sync/pageExportCollections";
import { pageImportCollections } from "@/settings/sync/pageImportCollections";

window.app = window.app || {};
window.app.routes = window.app.routes || {};

window.app.routes.fallbackPath = "#/collections";

/**
 * @callback RouteHandler
 * @param {Object} route
 * @param {string} route.path
 * @param {Object} route.query
 * @param {Object} route.params
 * @param {RegExp} route.regex
 * @param {string} route.pattern
 * @return {HtmlElement|Promise<HtmlElement>} The page to render.
 */

/**
 * Registers a new guest-only route.
 * If the user is authenticated, they are redirected to the home page.
 *
 * Example:
 *
 * ```js
 * app.routes.guestOnly("#/guest", (route) => {
 *     return t.div({ className: "page" }, "Guest page")
 * })
 * ```
 *
 * @param {string} path
 * @param {RouteHandler} handler
 */
app.routes.guestOnly = function(path, handler) {
    if (app.store._ready) {
        throw new Error("the router is already initialized");
    }

    routeDefs[path] = renderRoute(handler, false, () => !authenticatedUserID(), "#/");
};

/**
 * Registers a new superuser-only route (the layout has a top-nav header).
 * If the user is not authenticated, they are redirected to the login page.
 *
 * Example:
 *
 * ```js
 * app.routes.superuserOnly("#/example", (route) => {
 *     return t.div({ className: "page" }, "Superuser accessible page")
 * })
 * ```
 *
 * @param {string} path
 * @param {RouteHandler} handler
 */
app.routes.superuserOnly = function(path, handler) {
    if (app.store._ready) {
        throw new Error("the router is already initialized");
    }

    routeDefs[path] = renderRoute(handler, true, authenticatedUserID, "#/login");
};

/**
 * Adds a page under Settings → Extensions before the router starts.
 * Use an app-specific ID, such as "property-notifications".
 *
 * @param {{id: string, label: string, icon?: string, inExtensions?: boolean}} options
 * @param {RouteHandler} render Renders the page content inside the Settings layout.
 * @return {string} The dashboard hash path.
 */
app.routes.settingsPage = function(options, render) {
    const { id, label, icon, inExtensions } = options ?? {};
    const href = extensionRoutePath("#/settings/extensions/", id, label, render);
    app.routes.superuserOnly(href, async (route) => {
        app.store.title = label;
        const content = await render(route);
        return t.div(
            { className: "page" },
            settingsSidebar(),
            t.div(
                { className: "page-content full-height" },
                t.header(
                    { className: "page-header" },
                    t.nav(
                        { className: "breadcrumbs" },
                        t.div({ className: "breadcrumb-item" }, "Settings"),
                        t.div({ className: "breadcrumb-item" }, label),
                    ),
                ),
                t.div({ className: "wrapper m-b-base" }, content),
                t.footer({ className: "page-footer" }, app.components.credits()),
            ),
        );
    });

    const link = { href, label, icon };
    const groups = app.store.settingsNavGroups;
    groups.Extensions = [...(groups.Extensions ?? []), link];
    if (inExtensions) {
        app.store.headerExtensionLinks.push({ ...link });
    }
    return href;
};

/**
 * Adds a standalone superuser page to the Extensions dropdown.
 *
 * @param {{id: string, label: string, icon?: string}} options
 * @param {RouteHandler} render Renders the full page below the dashboard header.
 * @return {string} The dashboard hash path.
 */
app.routes.extensionPage = function(options, render) {
    const { id, label, icon } = options ?? {};
    const href = extensionRoutePath("#/extensions/", id, label, render);
    app.routes.superuserOnly(href, (route) => {
        app.store.title = label;
        return render(route);
    });
    app.store.headerExtensionLinks.push({ href, label, icon });
    return href;
};

function extensionRoutePath(prefix, id, label, render) {
    if (typeof id !== "string" || !/^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(id)) {
        throw new Error("extension page ID must be a lowercase slug");
    }
    if (typeof label !== "string" || !label.trim() || typeof render !== "function") {
        throw new Error("extension page requires a label and render function");
    }

    const href = prefix + id;
    if (Object.hasOwn(routeDefs, href)) {
        throw new Error("extension page is already registered: " + id);
    }
    return href;
}

/**
 * Registers a new route with a blank layout.
 * This route layout doesn't perform any access check to allow more advanced customizations.
 *
 * Example:
 *
 * ```js
 * app.routes.blank("#/blank", (route) => {
 *     return t.div({ className: "page" }, "Blank layout page")
 * })
 * ```
 *
 * @param {string} path
 * @param {RouteHandler} handler
 */
app.routes.blank = function(path, handler) {
    if (app.store._ready) {
        throw new Error("the router is already initialized");
    }

    routeDefs[path] = renderRoute(handler, false);
};

function authenticatedUserID() {
    return app.pb.authStore.isValid ? app.pb.authStore.record?.id : undefined;
}

function renderRoute(handler, showHeader, access = () => true, redirect) {
    return async (route) => {
        const navigation = ++navigationVersion;
        const hash = window.location.hash;
        const initialAccess = access();
        if (!initialAccess) {
            window.location.hash = redirect;
            return;
        }

        app.store.showHeader = showHeader;
        const page = await handler(route);
        if (navigation === navigationVersion && hash === window.location.hash && initialAccess === access()) {
            app.store.page = page;
        }
    };
}

const routeDefs = {};
let navigationVersion = 0;
let destroyRouter;
export function initRouter() {
    navigationVersion++;
    if (destroyRouter) {
        destroyRouter();
    }

    destroyRouter = router(routeDefs, { fallbackPath: app.routes.fallbackPath });
}

// -------------------------------------------------------------------

app.routes.guestOnly("#/pbinstall/{token}", async (route) => {
    const { pageInstaller } = await import("@/auth/pageInstaller");
    return pageInstaller(route);
});
app.routes.guestOnly("#/login", (route) => {
    return pageSuperuserLogin(route);
});
app.routes.guestOnly("#/request-password-reset", async (route) => {
    const { pageRequestSuperuserPasswordReset } = await import("@/auth/pageRequestSuperuserPasswordReset");
    return pageRequestSuperuserPasswordReset(route);
});

// email confirmation actions
app.routes.blank("#/auth/confirm-password-reset/{token}", async (route) => {
    const { pageConfirmPasswordReset } = await import("@/auth/pageConfirmPasswordReset");
    return pageConfirmPasswordReset(route);
});
app.routes.blank("#/auth/confirm-verification/{token}", async (route) => {
    const { pageConfirmVerification } = await import("@/auth/pageConfirmVerification");
    return pageConfirmVerification(route);
});
app.routes.blank("#/auth/confirm-email-change/{token}", async (route) => {
    const { pageConfirmEmailChange } = await import("@/auth/pageConfirmEmailChange");
    return pageConfirmEmailChange(route);
});

// oauth2 redirect pages
app.routes.blank("#/auth/oauth2-redirect-success", async (route) => {
    const { pageOAuth2RedirectSuccess } = await import("@/auth/pageOAuth2RedirectSuccess");
    return pageOAuth2RedirectSuccess(route);
});
app.routes.blank("#/auth/oauth2-redirect-failure", async (route) => {
    const { pageOAuth2RedirectFailure } = await import("@/auth/pageOAuth2RedirectFailure");
    return pageOAuth2RedirectFailure(route);
});

app.routes.superuserOnly("#/collections", pageCollections);
app.routes.superuserOnly("#/logs", pageLogs);
app.routes.superuserOnly("#/settings", pageApplicationSettings);
app.routes.superuserOnly("#/settings/mail", pageMailSettings);
app.routes.superuserOnly("#/settings/storage", pageStorageSettings);
app.routes.superuserOnly("#/settings/instance-collections", pageInstanceCollections);
app.routes.superuserOnly("#/settings/backups", pageBackupsSettings);
app.routes.superuserOnly("#/settings/crons", pageCronsSettings);
app.routes.superuserOnly("#/settings/export-collections", pageExportCollections);
app.routes.superuserOnly("#/settings/import-collections", pageImportCollections);
app.routes.superuserOnly("#/settings/sql", pageSQLConsole);
