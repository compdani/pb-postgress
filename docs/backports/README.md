# Upstream backports

PgBase follows [PocketBase](https://ganigeorgiev.com/pocketbase/pocketbase)
selectively. Upstream releases are reviewed and the changes that fit are
ported. Each note in this folder lists what landed, how the port differs from
upstream, and what changed for code built on PgBase.

PgBase release tags identify fork releases, not upstream versions. To check
whether an upstream behavior is present, use the upstream and fork commits
listed in the notes.

## Releases

| Upstream release | Status | Note |
|---|---|---|
| v0.40.6 | Selective backport (`ecb62fec`) | [Changelog](../../CHANGELOG.md#v0406-postgres-fork-backports) |
| v0.41.x | Partly ported with the v0.40.6 work, per item in the review | [v0.42.3 review](v0.42.3-review.md) |
| v0.42.0–v0.42.3 | Ported (`793f9fd8`) | [v0.42.x](v0.42.md) |
| v0.43.0 | Ported, except the OAuth2 redirect confirmation page | [v0.43.x](v0.43.md) |
| v0.43.1 | Ported, except the SQLite driver bump | [v0.43.x](v0.43.md) |

## Getting upstream sources

Upstream moved from GitHub to BugStage at `ganigeorgiev.com` in v0.41.0. The
local `upstream` git remote stops at that move. Use these sources instead:

- **Release notes:** the BugStage records API, for example
  `https://ganigeorgiev.com/api/collections/releases/records?filter=tag="v0.43.1"`.
  The release pages are a JavaScript app, so plain fetches return a shell or 404.
- **Source code:** the Go module proxy, for example
  `https://proxy.golang.org/ganigeorgiev.com/pocketbase/@v/v0.43.1.zip`.
  To get the release diff, compare two versions.
- **Commits:** the BugStage git API (`/api/git/pocketbase/pocketbase/...`). It
  blocks clients that make many requests in a row, so prefer the module proxy
  for diffs.

Keep downloads outside the repository and never execute them.

PgBase's module path is `github.com/compdani/pb-postgress`, so upstream sources
must have their imports rewritten before they are compared or patched. Map
`ganigeorgiev.com/pocketbase/pocketbase/...` to `github.com/compdani/pb-postgress/...`.
Keep the helper modules (`dbx`, `ozzo-validation`, `tygoja`, `fexpr`) on the
paths PgBase's `go.mod` uses. Leave links to upstream issues and discussions
unchanged.

## Recording future backports

For each landed change, record the upstream tag and commit, the PgBase
commit, the behavior adopted, any fork-specific adjustments, and the tests
that ran. Record each port as a `vX.Y.md` note in this folder, including a
"Compatibility differences from upstream" section, and link it in the table
above. Keep proposed or skipped changes in the note until they land. For
SQLite-specific changes, check for a PostgreSQL equivalent before porting the
behavior.

For changes on shared paths, verify the matching PgBase integration before
recording the port as complete.

- **Database and schema** use PostgreSQL migrations and test existing shared
  databases, instance scoping, and cross-instance cache and realtime behavior.
- **Auth and routing** exercise native OAuth2 and SSO, token exchange, passkeys,
  stale-token recovery, and MCP discovery as applicable.
- **Dashboard** rebuild the embedded bundle and check the extension loader,
  independent Settings and Extensions navigation, and routes affected by the port.
- **Storage and lifecycle** exercise PgBase's portable backup and restore,
  S3 compatibility, logs, and startup or shutdown as applicable.
