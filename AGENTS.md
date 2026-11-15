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
| `totp.go` | Two-factor authentication (TOTP, backup codes, QR code) and logins waiting for a second factor or device grant |

### Data Storage

- **SQLite** (`data/gonext.db`) — All metadata, users, app passwords, calendars, contacts, shares, login flows, direct links, password resets
- **File system** — User files stored under `data/users/<name>/files/…`
- **Notes** — Markdown files in `data/users/<name>/Notes/`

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

### Scripts

Located in `scripts/`:
- `nextcloud-dav-export.php` — Exports CalDAV/CardDAV data from Nextcloud
- `bitwarden_cli_check.mjs` — Tests Bitwarden CLI compatibility
- `passwords_client_check.py` / `passwords_web_check.mjs` — Tests Passwords app encryption
- `tasks_board_check.mjs` — Validates kanban board structure

## Common Commands

```sh
# Build
go build -o gonext .
./build.sh                    # Cross-compile for multiple platforms

# Run
./gonext serve -listen :8080 -data ./data
./gonext serve -base-url https://cloud.example.com -data ./data

# User management
./gonext user add -display "Alice" -email alice@example.com alice
./gonext user quota alice 10737418240   # 10 GB
./gonext user list
./gonext user del alice -purge
./gonext user 2fa-off alice             # recover an account after losing the 2FA phone

# Import from Nextcloud
./gonext import-nextcloud nextcloud-dav.json
./gonext import-nextcloud -map robert=roq nextcloud-dav.json

# Password reset
./gonext user reset-link -base-url https://cloud.example.com alice
./gonext user add -reset-link -email bob@example.com -base-url https://cloud.example.com bob
```