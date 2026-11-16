# GoNext Server

A small Nextcloud-compatible server written in Go. It implements enough of the Nextcloud API for the official mobile apps to work with files, notes, contacts, and calendars.

## Architecture Overview

### Core Components

**`internal/server/`** — Main server package containing all HTTP handlers and business logic.

| File | Purpose |
|------|---------|
| `server.go` | Server initialization, background maintenance (rescans, cleanup), HTTP entry point |
| `dav.go` | WebDAV routing: files, calendars, address books, principals, photos, uploads |
| `files.go` | WebDAV file operations: PROPFIND, GET/HEAD, PUT, MKCOL, DELETE, MOVE, COPY, PROPPATCH, REPORT, SEARCH |
| `login.go` | Login flow v1 and v2, rendering login pages, app password generation |
| `ocs.go` | OCS API endpoints (capabilities, shares, user management) |
| `users.go` | User CRUD operations, password hashing (bcrypt), default collection creation |
| `notes.go` | Notes API v1 and v0.2 |
| `davxml.go` | WebDAV XML helpers: parsing, escaping, multistatus responses |
| `ical.go` | iCalendar parsing for CalDAV/CardDAV |
| `search.go` | File search (unified search API used by mobile apps) |
| `preview.go` | Image/video thumbnail generation |
| `albums.go` | Photo album API |
| `direct.go` | Direct download links with time-limited tokens |
| `uploads.go` | Chunked upload handling |
| `shares.go` | Share management, public link handling |
| `sharing_test.go` | Share functionality tests |
| `disk_unix.go` / `disk_windows.go` | Platform-specific disk operations |
| `vfs.go` | Virtual file system abstraction |
| `dirmtime.go` | Directory mtime tracking |
| `security.go` | Trusted proxies / client IP, brute force limiter, bcrypt concurrency cap, quota + disk write limits, default security headers |
| `module.go` | Module system: `Module`/`Host` API (routes, app bar, migrations, jobs, file access, page rendering, Files "open with"/"new" integration), `gonext module` state |
| `events.go` | Synchronous event bus (`file.written`, `file.deleted`, `file.moved`, `user.created`, `user.deleted`, module topics) |
| `builtin_modules.go` | Files, Calendar, Contacts, Tasks, Notes, Passwords, Photos registered as modules |
| `totp.go` | Two-factor authentication (TOTP, backup codes, QR code) and logins waiting for a second factor or device grant |
| `limited.go` | Limited (chat-only) accounts: the router marks requests outside their area; sessions and credential checks of limited accounts fail for marked requests |
| `navbar.go` | App bar icons and links (icon with the title below it on hover), shared by the web layout and the Tasks app |

### Modules

Everything beyond the core (login, accounts, WebDAV, CalDAV/CardDAV, OCS, shares) is a **module** (`server.Module`). A module registers routes, an app bar entry, its own tables (`Host.Migrate`, versioned per module), background jobs, event subscriptions, and Files integration through the `*server.Host` it gets in `Init`. Modules never touch each other's tables; they communicate through the event bus. Modules can be switched off (`gonext module disable <id>`, stored in the `config` table, applied at the next start); `files` is required.

- Built-in modules live in `internal/server/builtin_modules.go` (they wrap existing handlers).
- Other modules live in `internal/modules/<id>/` and are listed in `modules.go` (`extraModules`).
- Route lookup: the core `switch` in `server.go` first, then exact module routes, then the longest module prefix.
- App bar entries (`Host.AddNav`) carry an `Icon` (inner markup of a 24×24 stroke SVG).
- **Limited accounts** (`User.Limited`, created by `Host.CreateMember`, e.g. from a chat invite) may only use the web login, their account page and modules that called `Host.OpenToMembers()`. This is enforced once in `route()` (`markLimited`) + `webSessionFromRequest` / `checkCredentials` (never Basic auth, never app passwords), so handlers need no checks of their own. `gonext user promote` makes them full accounts.

**Campfire** (`internal/modules/campfire`, nav "Chat"): rooms (open, private, direct; everyone has a notes room with themselves, a direct room with one member, made on first bootstrap), sidebar sorted by latest activity, notification levels per person and room (`campfire_prefs`: everything, mentions, nothing, invisible; default everything; they drive Web Push, sounds (`assets/sounds.mjs`, Web Audio, one tab plays via Web Locks), badges and the sidebar), notes written by the server (`campfire_messages.kind`: huddle started/ended; not unread, not editable), history, Markdown (`assets/md.mjs`, escape-first), mentions, avatars, presence, typing, one-time invite links/QR codes that create limited accounts, Web Push (VAPID + RFC 8291 encryption with the standard library, `push.go`), PWA (`sw.js` network first with an offline copy; the page compares its `app-version` meta with `api/version` on start, reconnect and return to the foreground and reloads when safe — installed apps are resumed, not reloaded; generated PNG icons). Transport is one SSE stream per tab (`api/events`) plus JSON POSTs, like `collab`; presence lives only in memory (`hub.go`). File attachments (`files.go`, table `campfire_files`, uploads claimed by the message that is sent with them, previews for big pictures, served with `sandbox` CSP; full accounts can copy from Files via `Host.Files`). Voice huddles (`huddle.go`): a Pion SFU, one PeerConnection per tab, Opus plus VP8 for screen sharing (only inside a huddle: every connection has a receive-only video transceiver whose mid comes with each offer; the browser puts the screen on it and `huddle/screen` forces a new offer; key frame requests of viewers go to the sharer), all media on one UDP port (`ice.UniversalUDPMux`) plus ICE-TCP on the same port number, ports opened lazily on first join; the server always offers (`huddle-offer` on the tab's SSE stream, re-offers when tracks change, `dirty` until the answer arrives), the browser answers; speaking indicators are computed in the browser (`assets/huddle.mjs`). Options come from `serve` flags (`-huddle-port`, `-huddle-ip`, `-huddle-stun`) via `campfire.Options`. The front end is plain ES modules in `assets/` (not bundled).

**Collaborative editors** (`internal/collab`): Documents (`docs`, `.docx` and `.md`), Sheets (`sheets`, `.xlsx` and `.csv`) and Slides (`slides`, `.pptx`) are built with `collab.NewEditorModule`. The browser keeps the document in a Yjs CRDT; the server is a content-agnostic relay (`collab.Hub`): it numbers and stores updates per file id, streams them with Server-Sent Events, lets the first editor seed an empty room from the file, and on save stores the full CRDT state plus the rendered file (written with the module id as event source). A `file.written` event from any other source resets the room (new epoch, editors reload); deleted files drop it; idle saved rooms are pruned hourly. Files stay ordinary files. An editor module can convert files (`EditorConfig.Decode`/`Encode`): Sheets turns `.xlsx` into a JSON workbook for the browser and back (`internal/modules/sheets/xlsx`), Documents turns `.docx` into ProseMirror JSON in the schema of `web/docs/schema.js` and back (`internal/modules/docs/docx`), Slides turns `.pptx` into a presentation model (slides, backgrounds, notes, positioned text boxes and pictures; text in the schema of `web/slides/schema.js`) and back (`internal/modules/slides/pptx`, resolving placeholders, master text styles, theme colours and groups); all pure Go. Pictures live in a per-file media store while editing (`<module>_media`, `collab.Media`, API `media`/`browse` when `EditorConfig.Images`), referenced as `media:<id>`, and are embedded into the file on save. A file with features the editor cannot keep (charts, pivot tables, macros, …) opens **read only** with "Make an editable copy" (`saveas` API); never silently drop content of user files. Office formats are the main formats (`.xlsx`, `.docx`, `.pptx`), plain formats (`.csv`, `.md`) the simple mode; PDF comes from the browser's print dialog. The editors have no app bar entries: files are created and opened from the Files app.

**Front end** (`web/`): editor sources (`web/collab`, `web/docs`, `web/sheets`, `web/slides`) are bundled by `tools/jsbuild`, a separate Go module that resolves npm packages itself (`web/deps.json` → `web/deps.lock.json`, integrity-checked tarballs into `web/node_modules`) and bundles with esbuild's Go API. The bundles (plus CSS and a `.LICENSES.txt` per bundle) are committed under `internal/modules/*/assets/`, so `go build` needs nothing else. **No Node.js/npm**: use the Go tool for building and Deno for JS tests.

### Data Storage

- **SQLite** (`data/gonext.db`) — All metadata, users, app passwords, calendars, contacts, shares, login flows, direct links, password resets
- **File system** — User files stored under `data/users/<name>/files/…`
- **Notes** — Markdown files in `data/users/<name>/Notes/`
- **Collaboration state** — `<module>_rooms` / `<module>_updates` tables (CRDT update logs); the files themselves stay ordinary files

### Key Design Decisions

1. **Single-user-per-process** — The server handles one user's data at a time via authentication; each user has their own isolated data directory.

2. **WebDAV-first file API** — Files are served via WebDAV, with special headers for mtime (`X-OC-Mtime`), ctime (`X-OC-CTime`), and checksums (`OC-Checksum`).

3. **App password model** — Mobile apps receive a random 72-character app password per device. The server stores only the SHA-256 hash; the password itself is never stored.

4. **Login flow v2** — Uses tokens with a 20-minute TTL. The user confirms the device on a "Grant access" page (after the 2FA code, if enabled). The server derives the public URL from `X-Forwarded-Proto` / `X-Forwarded-Host` when `BaseURL` is not set, but only from trusted proxies (`-trusted-proxies`). Emailed links always use `BaseURL`.

7. **Credential checks go through `checkCredentials` / `beginAttempt`** — never compare passwords directly: these apply the brute force limiter (per client and per account) and the 2FA rule (with 2FA on, Basic auth needs an app password). File writes go through `storeFile`, which enforces quota and disk reserve.

5. **Background maintenance** — The server runs periodic tasks:
   - Initial scan on startup
   - Rescan every 15 minutes (configurable via `-rescan`)
   - Cleanup of stale uploads and login flows (hourly)

6. **Cross-platform binaries** — Built with `CGO_ENABLED=0` for static linking. The SQLite driver is pure Go (`modernc.org/sqlite`), requiring no C toolchain.

### Testing

```sh
go test ./...
go tool govulncheck ./...   # known vulnerabilities (also run by build.sh)
```

Key test files:
- `server_test.go` — End-to-end HTTP API tests (login, WebDAV, chunked uploads, search, previews, Notes API, CalDAV, CardDAV)
- `sharing_test.go` — User shares, public links, upload headers
- `tasks_test.go` — Tasks API with CalDAV clients
- `albums_test.go` — Photo album API
- `bitwarden_test.go` — Bitwarden API compatibility
- `passwords_test.go` — Passwords app API
- `ncimport_test.go` — Nextcloud DAV import
- `recur_test.go` — Recurrence handling
- `calshare_test.go` — Calendar sharing
- `tasksattach_test.go` — Task attachments
- `webupload_test.go` — Web uploads
- `webpim_test.go` — Web PIM operations
- `webdupes_test.go` — Duplicate handling
- `dirmtime_test.go` — Directory mtime
- `security_test.go` — Trusted proxies, security headers, direct links, brute force throttling, quotas, 2FA, logout everywhere
- `internal/collab/hub_test.go` — Relay: seeding, numbering, saves/compaction, resets, pruning, slow clients
- `internal/modules/docs/docs_test.go` — Documents end to end (SSE, push, save, external change, delete, Files integration)
- `internal/modules/slides/slides_test.go` — Documents/Sheets/Slides together (file type routing, lists, assets)
- `internal/modules/campfire/campfire_test.go` — Chat end to end (SSE, history, private/direct rooms, invites and limited-account lockdown, avatars, push encryption and VAPID)
- `internal/modules/campfire/huddle_test.go` — Two Pion clients in a huddle: signalling over SSE, audio and a shared screen forwarded through the SFU, mute/leave state, huddle notes
- `internal/modules/campfire/notify_test.go` — Notes room, sidebar order, notification levels and push
- `internal/modules/campfire/files_test.go` — Attachments (previews, access, unsent uploads, HTML never served inline), sharing from Files, member app bar

Front end (Deno, after `go -C tools/jsbuild run . fetch`):

```sh
cd web && deno test --no-check --allow-env                 # formulas, CSV, Markdown/Yjs round trips, slide splitting, chat Markdown
deno run --no-check --allow-net --allow-env e2e/collab_e2e.js http://127.0.0.1:8080 alice password   # two live clients against a running server
```

### Scripts

Located in `scripts/`:
- `nextcloud-dav-export.php` — Exports CalDAV/CardDAV data from Nextcloud
- `bitwarden_cli_check.mjs` — Tests Bitwarden CLI compatibility
- `passwords_client_check.py` / `passwords_web_check.mjs` — Tests Passwords app encryption
- `tasks_board_check.mjs` — Validates kanban board structure

## Common Commands

```sh
# Build
go -C tools/jsbuild run . build   # only after changing web/ (rebuilds the committed bundles)
go -C tools/jsbuild run . lock    # after changing web/deps.json
go build -o gonext .
./build.sh                    # Cross-compile for multiple platforms

# Run
./gonext serve -listen :8080 -data ./data
./gonext serve -base-url https://cloud.example.com -data ./data
GONEXT_NAME="Kunze & Co" ./gonext serve   # workspace name in the app bar (or -name)

# Modules
./gonext module list
./gonext module disable notes      # takes effect at the next start

# User management
./gonext user add -display "Alice" -email alice@example.com alice
./gonext user quota alice 10737418240   # 10 GB
./gonext user list
./gonext user del alice -purge
./gonext user 2fa-off alice             # recover an account after losing the 2FA phone
./gonext user promote dana              # chat-only member -> full account

# Import from Nextcloud
./gonext import-nextcloud nextcloud-dav.json
./gonext import-nextcloud -map robert=roq nextcloud-dav.json

# Password reset
./gonext user reset-link -base-url https://cloud.example.com alice
./gonext user add -reset-link -email bob@example.com -base-url https://cloud.example.com bob
```