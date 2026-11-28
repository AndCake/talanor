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
| `search.go` | WebDAV SEARCH (file search of the mobile apps) |
| `unisearch.go` | Search across everything (built-in module `search`, `/apps/search/?q=`, Nextcloud unified search OCS `search/providers[/{id}/search]`): `Host.AddSearch(SearchProvider{ID, Title, Order, Search})`; built in: files (names, then contents from `file_fts` with FTS5 snippets), contacts, events (next occurrence), tasks; Mail adds its own (`mail_fts`); providers run in parallel with a time limit; limited accounts only get their modules' providers. `file_fts` + `file_text` (etag per file, trigger removes deleted files) filled in the background by `indexText` (start, `file.written`, every 15 min); results open files via `?open=` in Files |
| `textextract.go` | Text of files for the index: plain text/code (Latin-1 fallback), docx/xlsx/pptx and odt/ods/odp (XML text of the parts), PDF (`ledongthuc/pdf`, recovered panics, time limit); 25 MB source / 512 KB text limits |
| `preview.go` | Image/video thumbnail generation |
| `albums.go` | Photo album API |
| `backup.go` | Backups (Administration → Backup: `backup.dir`, `interval`, `keep`; `gonext backup`, `backup list`, `backup verify`, `restore`): a folder `gonext-YYYYMMDD-HHMMSS` per backup with `VACUUM INTO` database copy, the rest of the data folder (without previews and unfinished uploads) with unchanged files hard-linked to the previous backup, `BACKUP.json`; written to `.partial-…`, integrity-checked, then renamed; oldest pruned; status in `config` `backup:status`, shown in the overview checklist; retried an hour after a failure; restore only into an empty folder |
| `notify.go` | Notifications (built-in module `notifications`): `Host.Notify(u, Notification{App, Subject, Message, Link, ObjectType, ObjectID})` stores one (same object = replaced, 300 kept per user) and publishes `notification.created` (Chat sends it as Web Push to the devices with chat notifications on); bell with unread count in the app bar (`NavItem.Count`, `navBadges`), list + reminder settings at `/apps/notifications/` (viewing marks read), Nextcloud notifications OCS API (list/get/delete/delete-all) for the mobile apps; calendar reminders: a job every minute fires VALARMs of events (also repeating) and tasks due since the last run (relative/absolute triggers, `ACKNOWLEDGED` skipped, completed tasks skipped), `reminders_sent` against repeats, optional email (`user_settings` `notify.reminders`, `notify.reminder_email`); file, calendar/address book and album shares notify the recipient |
| `photos.go` | Photos web app (`/apps/photos/`, `webassets/photos.mjs`): timeline of the user's pictures and videos (date taken, Live Photos = picture + video with the same name in a folder), albums (own and shared with you; members add their own pictures, `album_files.added_by`, and see what others added through the album only while they are members), public album links, map of places (own small tile map, tiles through `phototiles.go`, setting `photos.map_tiles`/`map_attribution`, empty = no map); `photo_meta` (date + GPS per file) filled in the background by `indexPhotos` (start, `file.written`, every 15 min) |
| `phototiles.go` | Map tiles for Places through the server (`/apps/photos/tiles/{z}/{x}/{y}.png`, logged-in users only): identifying User-Agent and Referer, at most 2 upstream connections, cache in `data/cache/tiles` (not backed up) fresh ≥ 7 days or the provider's max-age, If-Modified-Since revalidation, stale tiles served when the provider fails, failures not retried for a minute, pruned to 512 MB hourly; the browser never contacts the provider (OSM's tile usage policy) |
| `photometa.go` | Date taken and GPS position from EXIF (JPEG, PNG, TIFF/raw, HEIC/HEIF/AVIF via `iinf`/`iloc`) and movie headers (`mvhd`, `©xyz`, Apple `keys`/`ilst`); dates are wall clock time stored as UTC seconds |
| `direct.go` | Direct download links with time-limited tokens |
| `uploads.go` | Chunked upload handling |
| `shares.go` | Share management, public link handling |
| `sharing_test.go` | Share functionality tests |
| `disk_unix.go` / `disk_windows.go` | Platform-specific disk operations |
| `vfs.go` | Virtual file system abstraction |
| `history.go` | Trash bin and file versions: user-facing deletes (WebDAV, web Files, Notes, task attachments, overwriting MOVE) call `trashPath` (moves to `users/<name>/trash/<id>`, rows to `trash`/`trash_files` so a restore keeps the file ids and versions; `deletePath` stays the permanent delete); `storeFile` keeps the replaced content as a version (`keepVersion`, hard link before the rename, `file_versions`, thinned like Nextcloud by `expireVersions`); settings `files.trash_days` (30) / `files.version_days` (365), 0 = off; trash + versions never exceed the quota together with the files (`trimHistory` drops the oldest), but are not shown as used space; hourly `expireHistory` |
| `davhistory.go` | Nextcloud DAV endpoints `trashbin/<user>/trash/<name>.d<id>` (PROPFIND/GET/DELETE, MOVE to `restore/`) and `versions/<user>/versions/<fileid>/<mtime>` (PROPFIND/GET/DELETE, MOVE to `restore/target`); capabilities `undelete`/`versioning` |
| `webhistory.go` | Web pages `/apps/files/trash` (restore, download, delete for good, empty) and `/apps/files/versions?path=` (download, restore, delete) |
| `dirmtime.go` | Directory mtime tracking |
| `security.go` | Trusted proxies / client IP, brute force limiter, bcrypt concurrency cap, quota + disk write limits, default security headers |
| `module.go` | Module system: `Module`/`Host` API (routes, app bar, migrations, jobs and background tasks, file access, storage usage, smarthost `SendRaw`, page rendering, Files "open with"/"new" integration), `gonext module` state |
| `events.go` | Synchronous event bus (`file.written`, `file.deleted`, `file.moved`, `user.created`, `user.deleted`, `notification.created`, module topics) |
| `builtin_modules.go` | Files, Calendar, Contacts, Tasks, Notes, Passwords, Photos registered as modules |
| `totp.go` | Two-factor authentication (TOTP, backup codes, QR code) and logins waiting for a second factor or device grant |
| `vault.go` / `vaultcrypt.go` | Vault (built-in module `vault`, `webassets/vault.mjs`): end-to-end encrypted folder `/Vault`, part of the Files app (no app bar entry): `Files → Vault` (`?dir=/Vault`, only the user's own folder, also before it exists) shows the vault view in the Files frame, `?raw=1` the `.gnv` files; the folder has a padlock icon and an "encrypted" badge, the Files footer a Vault link; files put there unencrypted (sync apps, Move) are listed with Encrypt, which uploads the encrypted copy, reads it back and deletes the original for good (`api/plain`, no trash/versions); `/apps/vault/` redirects. The browser derives a key from the passphrase (PBKDF2-SHA256, 600k) that wraps a random data key (`.vault.json`), encrypts files in 1 MiB AES-GCM chunks with the name/type in an encrypted header (`<random>.gnv`, format documented in `vaultcrypt.go`), lists by reading only headers (Range), decrypts into blob URLs for the viewer/download, locks after 15 min idle; changing the passphrase rewrites only the key file (old one to the trash). The server only stores bytes (`api/list`, `api/config`, `api/file`); `gonext vault decrypt -key .vault.json files…` opens them offline. No recovery without the passphrase |
| `passkeys.go` / `webauthn.go` | Passkeys for the web login (standard library WebAuthn: small CBOR reader, ES256/RS256/PS256/EdDSA, attestation `none`, origin + RP ID = server address's host): added on the account page with the current password (`/settings/passkeys`, discoverable credentials, per-user random handle `passkey.handle`), used on the login page by button or autofill (`/login/passkey`, `webassets/passkey.mjs`); one-use challenges (5 min), brute force limiter, signature counter going back refused; without user verification accounts with 2FA still get the code page (`/login?challenge=`); needs HTTPS (or localhost) and a domain name |
| `limited.go` | Limited (chat-only) accounts: the router marks requests outside their area; sessions and credential checks of limited accounts fail for marked requests |
| `itip.go` | Scheduling (iTIP/iMIP): `planSchedule` diffs old/new versions of a calendar object (CalDAV PUT/DELETE, web calendar save/delete, answers) into REQUEST/CANCEL/REPLY messages published as `calendar.itip` (`*ITIP`, sent by the Mail module); `Host.Calendar(u)` `Inspect`/`Process`/`Respond` for incoming invitations; `Host.AddAddresses` (users' mail addresses, turns scheduling on) |
| `settings.go` | Instance settings: `SettingsSection`/`SettingField` registry (core sections `general`, `email`; modules add theirs with `Host.AddSettings`), stored in `config` as `setting:<section>.<key>`, typed validation (size, duration, list, bool, password), overrides (`Config.Overrides` from the old flags/env vars, stored once and shown read only; old `Config` fields like `Name`/`SMTP` only override), live values (`s.name()`, `s.smtp()`, trusted proxies, disk reserve), `Restart` fields read at startup and `restartPending` |
| `admin.go` | Administration (`/settings/admin`, admins only): overview + checklist + live system monitor, users (create with password or set-password link, profile/quota/groups, password, 2FA off, log out, promote, delete), groups, generic settings pages (+ a section's `Extra`/`Action`), apps on/off, restart (`Config.CanRestart`, `RestartRequested`); first-run `/setup` creates the first administrator |
| `sysstats.go` | System monitor of the overview (`/settings/admin/stats`, JSON polled every 2 s): CPU per core, memory/swap, network rates and totals, load, uptime, disk; sampled only while someone looks (stops 5 min after the last request), 5 minutes of history; readers in `sysstats_linux.go` (`/proc`), other systems show only disk space |
| `groups.go` | Groups (`user_groups`, `user_group_members`); members of `admin` are administrators (`IsAdmin`); the last admin cannot be removed or deleted; on servers without admins the oldest full account becomes admin at start |
| `certs.go` | Let's Encrypt certificates (`x/crypto/acme/autocert`, setting `certificates.acme`, cache in `data/certs`): the server address's host when the main listener serves HTTPS itself (`serve -acme` → `Config.ACME`, `Server.TLSConfig`), names modules ask for with `Host.Certificate(host)` (the MX host); HTTP-01 answered before routing on every listener and by `Server.HTTPHandler` (`serve -http :80`, else redirect to HTTPS), TLS-ALPN-01 on 443; own backoff between failed attempts (autocert has none; CA rate limits), certificates fetched in the background, status + "Try again now" in Administration → Certificates, warning in the overview checklist |
| `navbar.go` | App bar icons and links (icon with the title below it on hover), shared by the web layout and the Tasks app |
| `calsettings.go` | Settings page of one calendar (`/apps/calendar/settings?col=…`): name/color, sharing, booking pages (list, editor, upcoming bookings), import/export, sync address, delete; the month view only links to it |
| `booking.go` | Booking pages (Calendly-like; tables `booking_pages`, `booking_bookings`, migrated by the calendar module): per calendar, allowed lengths, weekly hours per weekday in a time zone, notice, horizon, buffers, start-time step, max per day, calendars not checked for conflicts (`free_cals`). Free slots = hours minus busy events (not TRANSPARENT/cancelled/declined; all-day events block unless TRANSPARENT). Public `/book/<link>` (week view in the visitor's time zone, no login) and `/book/cancel/<token>` (secret link, .ics, cancel). A booking is stored with `storeScheduled` with the visitor as guest (iTIP invitation when Mail is on, else a plain confirmation via SMTP), under `bookingState.mu` so a slot is booked once; per-client and per-page rate limits, honeypot |
| `passwords.go` / `webassets/passwords.mjs` / `passwords.css` / `pwimport.mjs` | Passwords (Nextcloud Passwords API + web UI, `/apps/passwords/`): the vault is end-to-end encrypted in the browser (`pwcrypto.mjs`). Web UI: sidebar (all items, favorites, folders, reused/weak smart lists), list with letter avatars and search (`/` focuses, `n` new, arrows), detail pane with copy buttons (clipboard cleared after 30 s), strength meter, local generator, auto-lock after 10 min idle, one pane at a time on phones. **Import** (dialog, all in the browser): `pwimport.mjs` parses a CSV (RFC 4180, delimiter detected) from 1Password, Bitwarden, LastPass, Dashlane, KeePass(XC), Proton Pass, Apple Passwords, Chrome/Edge/Brave, Firefox or any CSV with name/url/username/password columns; TOTP and Bitwarden custom fields become custom fields, folders are created from the file, entries already in the vault (same name, user, URL, password) are skipped, entries are encrypted and created 4 at a time. **Export** writes an unencrypted CSV after a warning |
| `taskscomments.go` | Comments on task cards (Trello/Deck-like): `task_comments` table by board + card UID (not in the VTODO, so CalDAV clients can't write in others' names), Markdown (`webassets/tasks/md.mjs`, the chat renderer plus headings), newest first; API `boards/<id>/comments` (GET `?card=` with board members, POST, PATCH own, DELETE own or any as board owner); read-only members may comment; counts per card in the board list (card tiles); @mentions of board members notify them (link `/apps/tasks/?card=<uid>` opens the card); deleting a card deletes its comments |

### Modules

Everything beyond the core (login, accounts, WebDAV, CalDAV/CardDAV, OCS, shares) is a **module** (`server.Module`). A module registers routes, an app bar entry, its own tables (`Host.Migrate`, versioned per module), background jobs, event subscriptions, and Files integration through the `*server.Host` it gets in `Init`. Modules never touch each other's tables; they communicate through the event bus. Modules can be switched off (`gonext module disable <id>`, stored in the `config` table, applied at the next start); `files` is required.

- Built-in modules live in `internal/server/builtin_modules.go` (they wrap existing handlers).
- Other modules live in `internal/modules/<id>/` and are listed in `modules.go` (`extraModules`).
- Route lookup: the core `switch` in `server.go` first, then exact module routes, then the longest module prefix.
- App bar entries (`Host.AddNav`) carry an `Icon` (inner markup of a 24×24 stroke SVG).
- A module that is enabled but cannot run (e.g. Mail without a domain) calls `Host.Inactive(reason)` in `Init` and returns early; the Apps page shows "not active" with the reason and a link to the module's settings.
- TLS: a module that needs a certificate takes `Host.Certificate(hostname)` (nil when Let's Encrypt is off) as `GetCertificate`; Mail uses its certificate files while valid and falls back to it (`tlsConfig` in `mail.go`).
- Settings: `Host.AddSettings(SettingsSection{Fields, Extra, Action})` adds a page to the administration; `Host.Setting("key")` (or `"email.smtp_host"`) reads values. Modules read their options in `Init`; options passed to `New(...)` (tests) win over the settings. No new `serve` flags or env vars: everything but `-listen`/`-data`/TLS files is a setting.
- **Limited accounts** (`User.Limited`, created by `Host.CreateMember`, e.g. from a chat invite) may only use the web login, their account page and modules that called `Host.OpenToMembers()`. This is enforced once in `route()` (`markLimited`) + `webSessionFromRequest` / `checkCredentials` (never Basic auth, never app passwords), so handlers need no checks of their own. `gonext user promote` makes them full accounts.

**Forms** (`internal/modules/forms`, nav "Forms"): forms with sections; a single choice/dropdown option can jump to a later section (`Option.Goto`), a section has a default next (`Section.Next`: next, section id, `submit`); jumps only go forward so every path ends (`model.go`, `Def.Validate`/`Path`/`Final`). Questions can be conditional (`Question.Show`: rules on earlier questions — is, is not, contains, answered, not answered, more/less than — all or any): hidden questions are not required, their answers are dropped and hidden branching questions don't jump; the rules are evaluated in question order, so a hidden question's answer doesn't count for later ones. Question types in the editor: "Choices" is `choice` (radio buttons) or `checkboxes` ("Allow several answers"). The editor is a plain ES module (`assets/editor.mjs`; sections collapse to a summary, remembered per tab) that saves the whole definition as JSON (`api/save`, stale-window check via `updated`). People fill `/form/<link>` one section per page rendered on the server, without the app bar (a small "Made with GoNext" footer; also on booking pages): earlier answers travel as hidden fields, the server recomputes the path on each step and checks everything again on submit (answers off the path are dropped). `assets/fill.mjs` shows/hides questions live with the same rules; without JavaScript, questions depending on the current section stay visible and the server ignores them when hidden. Access "anyone with the link" or "accounts only" (user name recorded). Responses are stored in `forms_responses` and appended to an `.xlsx` in the owner's Files (`sheet.go`, via `sheets/xlsx`): header row matched by question text, new columns at the end, other sheets/formulas kept, answers written as text (leading apostrophe), timestamp as an Excel date. Files with features the model can't keep are never overwritten: responses stay pending, the error shows on the responses page ("Write to the file now"), retried every 10 minutes. Optional email per response (`Host.SendMail`).

**Campfire** (`internal/modules/campfire`, nav "Chat"): rooms (open, private, direct; everyone has a notes room with themselves, a direct room with one member, made on first bootstrap), sidebar sorted by latest activity, notification levels per person and room (`campfire_prefs`: everything, mentions, nothing, invisible; default everything; they drive Web Push, sounds (`assets/sounds.mjs`, Web Audio, one tab plays via Web Locks), badges and the sidebar), notes written by the server (`campfire_messages.kind`: huddle started/ended; not unread, not editable), history, Markdown (`assets/md.mjs`, escape-first), mentions, avatars, presence, typing, one-time invite links/QR codes that create limited accounts, Web Push (VAPID + RFC 8291 encryption with the standard library, `push.go`), PWA (`sw.js` network first with an offline copy; the page compares its `app-version` meta with `api/version` on start, reconnect and return to the foreground and reloads when safe — installed apps are resumed, not reloaded; generated PNG icons). Transport is one SSE stream per tab (`api/events`) plus JSON POSTs, like `collab`; presence lives only in memory (`hub.go`). File attachments (`files.go`, table `campfire_files`, uploads claimed by the message that is sent with them, previews for big pictures, served with `sandbox` CSP; full accounts can copy from Files via `Host.Files`). Voice huddles (`huddle.go`): a Pion SFU, one PeerConnection per tab, Opus plus VP8 for cameras and screen sharing (only inside a huddle: every connection has two receive-only video transceivers, screen and camera, whose mids come with each offer (`video`, `camera`); the browser puts the screen or camera on its one and `huddle/screen` / `huddle/camera` force a new offer; forwarded streams are named `u<user>` microphone, `c<user>` camera, `s<user>` screen; key frame requests of viewers go to the sender; cameras show as a strip below shared screens or as a grid, your own mirrored), all media on one UDP port (`ice.UniversalUDPMux`) plus ICE-TCP on the same port number, ports opened lazily on first join; the server always offers (`huddle-offer` on the tab's SSE stream, re-offers when tracks change, `dirty` until the answer arrives), the browser answers; speaking indicators are computed in the browser (`assets/huddle.mjs`). Options come from the settings (Administration → Chat: `campfire.huddle_port`, `huddle_ips`, `stun`; `settings.go`) unless `campfire.Options` are given to `New`. The front end is plain ES modules in `assets/` (not bundled).

**Chat email** (`campfire/email.go`): a job every minute emails people about missed direct messages and @mentions (not plain room messages) that are still unread after 5 minutes, at most a day old, while they are not online; one email per person per round, grouped by room, with a link (`Host.AbsURL`, only with a configured server address); not for rooms set to nothing/invisible, needs outgoing email and an address; on by default, switch in the profile dialog (`api/email`, tables `campfire_mailprefs`, `campfire_mailed`). Test: `email_test.go`.

**Mail** (`internal/modules/mail`, nav "Mail", on only with a mail domain; options from Administration → Mail (`admin.go`: settings, aliases, DNS check) unless `mail.Options` are given to `New`): one domain; every full account receives `username@domain` (`+tag` allowed), aliases (`mail_aliases`, Administration → Mail or `gonext mail alias add info roq`) point other addresses at an account; limited accounts have no mailbox. **Receiving**: an SMTP listener (`smtpd.go`, `emersion/go-smtp`, setting `mail.listen`, default `127.0.0.1:2525`) that only accepts the own domain (never relays). It normally sits behind a relay on a VPS: HAProxy takes port 25 and forwards with `send-proxy-v2` through an `ssh -R 127.0.0.1:2525:127.0.0.1:2525` tunnel; `proxyproto.go` reads the PROXY v1/v2 header (required by default, `mail.proxy_protocol`, only from trusted proxies) so SPF, block lists and rate limits see the real client. `auth.go` checks SPF (`blitiri.com.ar/go/spf`), DKIM and DMARC alignment (`emersion/go-msgauth`, org domain via `x/net/publicsuffix`), optional DNS block lists (`mail.dnsbl`) and scores: DMARC `p=reject` failures are refused with 550, a score ≥ 4 goes to Junk (also mail claiming our own domain without DMARC pass); `Authentication-Results` and `Received` are prepended; DNS and storage problems answer 4xx so senders retry. **Junk filter** (`spam.go`, decided per recipient, reasons stored in `mail_messages.spam_why` and shown as "Why is this in Junk?" / "Spam check"): the message's checks (`auth.go` `verdict.Reasons`; block lists also over IPv6) plus the recipient's blocked (+10) / allowed (−10) senders (`mail_senders`, address or domain incl. subdomains, most specific wins), contacts and people they wrote to (−5), and a learned per-user Bayesian filter (`bayes.go`, SpamBayes-style chi² combination, −2…+4, used after 10 spam + 10 good) trained by moving mail into/out of Junk from the web client or IMAP MOVE/COPY (`learnMoves`/`learnCopies`; `mail_messages.learned` makes moves back and forth correct the counts; the first spam also learns up to 200 read Inbox/Archive messages as good). Allowed senders and contacts only count when SPF or DKIM confirm the From domain (`verdict.Aligned`). Threshold `mail.junk_score` (default 4). **Greylisting** (`greylist.go`, setting `mail.greylist`, default on): unknown (client /24 or /64, sender, recipient) get 451 until they retry after ≥1 min within 24 h; passed combinations and networks with 3 passes are remembered 35 days; known senders are never delayed. **Storage** follows the IMAP model (`store.go`): `mail_mailboxes` (special use, UIDVALIDITY, uidnext, modseq), `mail_messages` (UID per mailbox, a move assigns a new UID, flags as columns incl. `deleted` (`\Deleted` until EXPUNGE) and `keywords`, every change bumps the modseq, thread id from Message-ID/In-Reply-To/References), immutable `.eml` blobs in `data/users/<name>/mail/<yyyymm>/`, counted towards the quota (`Host.AddUsage`), contentless FTS5 index `mail_fts`. Trash and Junk empty after 30 days. **Sending**: the web client composes (`compose.go`, go-message), the copy with Bcc goes to Sent, local recipients get it directly, others wait in `mail_outbox` and go out through the core smarthost (`Host.SendRaw`, Administration → Outgoing email, e.g. smtp2go, which also DKIM-signs); retries with backoff for 3 days, 5xx refusals and expiry put a failure notice into the sender's Inbox. **Web client** (`api.go`, plain ES modules in `assets/`): mailboxes, list, search, threaded reader, compose window with drafts (autosaved; attachments are referenced as `{upload}`, `{file}` or `{message, part}`), attachments to/from Files, address suggestions from the user's contacts (`Host.ContactEmails`, all visible address books) and then past correspondents, SSE per tab (`api/events`). **IMAP** for mail programs (`imap.go`, `emersion/go-imap/v2` `imapserver`, setting `mail.imap_listen`, default `127.0.0.1:1143`, reached like SMTP through the relay: HAProxy `:993` → tunnel, `scripts/mail-relay/`): IMAP4rev1 with UIDPLUS, MOVE, IDLE, SPECIAL-USE, LIST-STATUS, ESEARCH/SEARCHRES, BINARY, NAMESPACE; flat mailboxes (`/` delimiter, no nesting). Logins go through `Host.CheckLogin` (= `checkCredentials` like Basic auth: limiter, app password needed with 2FA, never limited accounts; `user@domain` accepted). Without `mail.imap_tls` the listener is plain with STARTTLS (when a certificate is set) and allows logins without TLS only on connections from loopback or a trusted proxy (`splitListener` → two `imapserver.Server`s, `InsecureAuth` only on the relayed one); with it, implicit TLS. Each connection keeps its own view (UIDs = sequence numbers, the mailbox modseq it reflects); `sync` diffs that against the database after commands and in IDLE (woken by `hub.watch`, which every `hub.send` signals, plus a 30 s tick) and reports EXPUNGE/EXISTS/FETCH FLAGS, so changes from the web client, delivery, cleanup and other connections need no shared state. IMAP writes call `hub.send(…, "mailboxes")` so the web client refreshes. APPEND/COPY store new blobs (quota checked); DELETE of a mailbox moves its messages to Trash like the web client. The listener setup (PROXY header, implicit TLS or STARTTLS, relayed/direct split) is shared: `openListeners`. **Submission** for mail programs (`submit.go`, a second go-smtp server, setting `mail.submit_listen`, default `127.0.0.1:1587`, `submit_tls`, `submit_public` default `<MX host>:465`; relay HAProxy `:465` → tunnel): AUTH PLAIN/LOGIN through `Host.CheckLogin`, envelope sender and From line must be the user's own addresses, unknown local recipients refused at RCPT, remote ones only with a smarthost; the message (Bcc line removed, Date/Message-ID added when missing) goes the web client's way: a Sent copy (`auth='submission'`), local delivery, outbox; 200 messages per hour per account. When the mail program then APPENDs its own copy to Sent (same Message-ID within an hour) it replaces ours (`replaceSubmitted`), so there is one copy, with the Bcc line. The web client's "Use in other mail apps" dialog (bootstrap `imap`: host/port from `mail.imap_public` (read live, default `<MX host>:993`), user name, whether 2FA is on) lists incoming and outgoing settings with copy buttons and creates app passwords (`api/apppassword` → `Host.CreateAppPassword`, current password required). HTML mail is served by `api/html` with a CSP `sandbox` (no scripts, no forms, only `data:` images unless "Show pictures"; `cid:` parts are inlined as `data:` URLs) into an `<iframe>`. **Invitations**: `parse.go` finds the calendar part (`calendarPart`, `itip` column); on delivery to the Inbox `deliver.go` calls `Host.Calendar(u).Process` (applied only if the sender is the organizer / the answering guest); `invite.go` sends the core's `calendar.itip` messages as `multipart/mixed{alternative{text, text/calendar;method=X}, invite.ics}` (local guests directly, others through the outbox, not kept in Sent) and serves `api/invite` / `api/rsvp`; the reader shows an invitation card. Recipients of sent mail and invited guests are added to the address book "Collected contacts" (`Host.CollectContact`) unless known. `gonext mail check` / "Domain setup" check MX, the MX host address, SPF (expects `include:spf.smtp2go.com` when the smarthost is smtp2go), DMARC and postmaster@ (`dns.go`).

**Collaborative editors** (`internal/collab`): Documents (`docs`, `.docx` and `.md`), Sheets (`sheets`, `.xlsx` and `.csv`), Slides (`slides`, `.pptx`) and Whiteboards (`boards`, `.excalidraw`: the Yjs map `elements` holds each element as Excalidraw stores it (+ `_z` order), `meta.rest` the rest of the file; SVG board with pen, shapes, arrows, text, sticky notes, eraser, pasted pictures (in `files`), live pointers of others; element types it cannot draw are kept and shown as placeholders) are built with `collab.NewEditorModule`. The browser keeps the document in a Yjs CRDT; the server is a content-agnostic relay (`collab.Hub`): it numbers and stores updates per file id, streams them with Server-Sent Events, lets the first editor seed an empty room from the file, and on save stores the full CRDT state plus the rendered file (written with the module id as event source). A `file.written` event from any other source resets the room (new epoch, editors reload); deleted files drop it; idle saved rooms are pruned hourly. Files stay ordinary files. An editor module can convert files (`EditorConfig.Decode`/`Encode`): Sheets turns `.xlsx` into a JSON workbook for the browser and back (`internal/modules/sheets/xlsx`), Documents turns `.docx` into ProseMirror JSON in the schema of `web/docs/schema.js` and back (`internal/modules/docs/docx`), Slides turns `.pptx` into a presentation model (slides, backgrounds, notes, positioned text boxes and pictures; text in the schema of `web/slides/schema.js`) and back (`internal/modules/slides/pptx`, resolving placeholders, master text styles, theme colours and groups); all pure Go. Pictures live in a per-file media store while editing (`<module>_media`, `collab.Media`, API `media`/`browse` when `EditorConfig.Images`), referenced as `media:<id>`, and are embedded into the file on save. A file with features the editor cannot keep (charts, pivot tables, macros, …) opens **read only** with "Make an editable copy" (`saveas` API); never silently drop content of user files. Office formats are the main formats (`.xlsx`, `.docx`, `.pptx`), plain formats (`.csv`, `.md`) the simple mode; PDF comes from the browser's print dialog. The editors have no app bar entries: files are created and opened from the Files app.

**Front end** (`web/`): editor sources (`web/collab`, `web/docs`, `web/sheets`, `web/slides`) are bundled by `tools/jsbuild`, a separate Go module that resolves npm packages itself (`web/deps.json` → `web/deps.lock.json`, integrity-checked tarballs into `web/node_modules`) and bundles with esbuild's Go API. The bundles (plus CSS and a `.LICENSES.txt` per bundle) are committed under `internal/modules/*/assets/`, so `go build` needs nothing else. **No Node.js/npm**: use the Go tool for building and Deno for JS tests.

### Data Storage

- **SQLite** (`data/gonext.db`) — All metadata, users, app passwords, calendars, contacts, shares, login flows, direct links, password resets
- **File system** — User files stored under `data/users/<name>/files/…`; deleted items in `data/users/<name>/trash/<id>`, earlier versions in `data/users/<name>/versions/<file id>/<version id>`
- **Notes** — Markdown files in `data/users/<name>/Notes/`
- **Mail** — message files in `data/users/<name>/mail/` (outside Files); index and flags in `mail_*` tables
- **Collaboration state** — `<module>_rooms` / `<module>_updates` tables (CRDT update logs); the files themselves stay ordinary files

### Key Design Decisions

1. **Single-user-per-process** — The server handles one user's data at a time via authentication; each user has their own isolated data directory.

2. **WebDAV-first file API** — Files are served via WebDAV, with special headers for mtime (`X-OC-Mtime`), ctime (`X-OC-CTime`), and checksums (`OC-Checksum`).

3. **App password model** — Mobile apps receive a random 72-character app password per device. The server stores only the SHA-256 hash; the password itself is never stored.

4. **Login flow v2** — Uses tokens with a 20-minute TTL. The user confirms the device on a "Grant access" page (after the 2FA code, if enabled). The server derives the public URL from `X-Forwarded-Proto` / `X-Forwarded-Host` when `BaseURL` is not set, but only from trusted proxies (setting `general.trusted_proxies`). Emailed links always use the configured server address (`general.base_url`).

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
- `unisearch_test.go` — Text extraction (docx headers/footers, xlsx sheet names/strings, pptx slide order + notes, odt, Markdown, Latin-1, PDF, damaged files), snippets/FTS query escaping, search page with files by name and content, notes, contacts, events, tasks, other users' files hidden, OCS providers, index updates after delete/change
- `internal/modules/mail/search_test.go` — Mail in the search page (snippet, link to the message), other users' mail hidden
- `backup_test.go` — Backups: hard links for unchanged files, only changes copied, pruning, damaged backup detected, restore into a new folder served by a new server, refusing a non-empty folder, folder validation, schedule and retry after failure, admin page and overview warning
- `notify_test.go` — Reminders (one-off, repeating, absolute trigger acknowledged on a device, tasks due, completed tasks, no repeats, turned off), reminder wording, notification center (share notifications, bell count, page marks read, OCS list/get/delete/delete-all and capability, replacing by object, event for push, settings)
- `vault_test.go` — Vault format (round trips at chunk boundaries, wrong passphrase, re-wrapped key, names not visible, flipped byte / dropped or swapped chunks / cut short / trailing data / other vault refused) and API (token, create-only key file, replace to trash, name rules, Range reads, users separated, delete to trash)
- `passkeys_test.go` — Passkeys with a software authenticator: adding (token, password, foreign origin refused, exclude list), logging in, wrong challenge/origin, counter going back, 2FA without user verification, removed passkeys; COSE Ed25519 and broken keys, hostile CBOR
- `photos_test.go` — Photo metadata (JPEG/PNG/HEIF EXIF, movie atoms, ISO 6709), Photos app: library with Live Photos and mtime fallback, shared albums (members add their own, owner/member rights, other users locked out, unsharing hides members' pictures, public link + DAV show members' pictures), request token, re-indexing
- `bitwarden_test.go` — Bitwarden API compatibility
- `passwords_test.go` — Passwords app API
- `ncimport_test.go` — Nextcloud DAV import
- `recur_test.go` — Recurrence handling
- `calshare_test.go` — Calendar sharing (incl. the calendar settings pages)
- `booking_test.go` — Booking pages: settings validation, free slots (busy/free/cancelled events, calendars not checked, buffers, step, horizon), public week view in other time zones, booking with invitation, double booking and per-day limit, cancel link (CANCEL sent), without Mail, deleting the calendar
- `internal/modules/forms/forms_test.go` — Forms: branching paths and validation, conditional questions (hidden not required, answers dropped, hidden jumps ignored, any/all, earlier questions only; hidden attribute on the page), appending to an existing workbook, end to end (editor save, closed/preview, sections with Back, tampered section, spreadsheet contents, unreadable target file kept and written later, accounts-only, stale editor, delete)
- `tasksattach_test.go` — Task attachments
- `passwords_test.go` — Passwords API with and without encryption, web page assets; `web/passwords/pwimport_test.js` — CSV parsing and the import formats (Chrome, Bitwarden, LastPass, Firefox, 1Password, KeePass), strength
- `taskscomments_test.go` — Card comments: newest first, read-only members commenting, edit own only, owner deletes any, validation, outsiders locked out, mention notifications (members only, not the author, not again on edit), counts in the board list, removed with the card; `web/tasks/md_test.js` — comment Markdown
- `webupload_test.go` — Web uploads
- `webpim_test.go` — Web PIM operations
- `webdupes_test.go` — Duplicate handling
- `dirmtime_test.go` — Directory mtime
- `history_test.go` — Trash (DAV list/download/restore with same ids, folders, "(restored)" names, recreated parents, MOVE overwrite, purge/empty, other users, shares → owner's trash, notes, expiry, off) and versions (DAV list/get/restore/delete, renames and trash, purge, thinning, off), quota trimming, web pages
- `admin_test.go` — First-run setup, admin migration and last-admin guard, access control, system monitor, settings (validation, live values, passwords kept/removed, overrides stored), users and groups pages, apps and restart
- `internal/modules/mail/admin_test.go` — Mail options from settings, admin page with aliases
- `certs_test.go` — Let's Encrypt with a fake CA that never issues: cached certificates served (also without SNI), foreign names refused, backoff after failures and "Try again now", expired cache renewed, HTTP-01 route and redirect, setup-time names capped
- `internal/modules/mail/certs_test.go` — Mail certificate files vs Let's Encrypt fallback (valid, expired, missing files)
- `security_test.go` — Trusted proxies, security headers, direct links, brute force throttling, quotas, 2FA, logout everywhere
- `internal/collab/hub_test.go` — Relay: seeding, numbering, saves/compaction, resets, pruning, slow clients
- `internal/modules/boards/boards_test.go` — Whiteboards: new board, Files integration, Excalidraw file seeds the editor unchanged, saved indented, broken JSON refused; `web/boards/board_test.js` — file round trip keeps unknown elements and fields
- `internal/modules/docs/docs_test.go` — Documents end to end (SSE, push, save, external change, delete, Files integration)
- `internal/modules/slides/slides_test.go` — Documents/Sheets/Slides together (file type routing, lists, assets)
- `internal/modules/campfire/campfire_test.go` — Chat end to end (SSE, history, private/direct rooms, invites and limited-account lockdown, avatars, push encryption and VAPID)
- `internal/modules/campfire/huddle_test.go` — Two Pion clients in a huddle: signalling over SSE, audio and a shared screen forwarded through the SFU, mute/leave state, huddle notes
- `internal/modules/campfire/camera_test.go` — A camera on the second video transceiver forwarded as `c<user>`, camera state on/off
- `internal/modules/campfire/notify_test.go` — Notes room, sidebar order, notification levels and push
- `internal/modules/campfire/email_test.go` — Chat emails: delay, direct vs room messages, mentions, mailed once, read in time, online people, profile switch, muted rooms
- `internal/modules/campfire/files_test.go` — Attachments (previews, access, unsent uploads, HTML never served inline), sharing from Files, member app bar
- `internal/modules/mail/mail_test.go` — Mail end to end with a fake DNS and a fake smarthost: SPF/DKIM/DMARC verdicts (Inbox, Junk, 550), aliases, +tags, unknown/foreign/limited recipients, size and quota limits, PROXY header required; web client (send local + remote with Bcc, attachments, save to Files, replies and threads, flags, move with new UIDs, search, trash), outbox failures and bounces, sandboxed HTML, drafts, DNS check
- `internal/modules/mail/mail_test.go` (TestSuggestContacts) — suggestions from contacts (ranking, other users' contacts stay private) and past correspondents
- `internal/server/itip_test.go` — Scheduling rules: invitations to new guests, updates after a time change (SEQUENCE, answers reset), CANCEL for removed guests / deleted events / deleted occurrences, SCHEDULE-AGENT=CLIENT, REPLY on a changed answer (also over CalDAV), Process for REQUEST/CANCEL/REPLY with untrusted senders, nothing sent without Mail
- `internal/modules/mail/invite_test.go` — Invitations end to end: external invitation over SMTP into the calendar, card state and conflicts, accept from Mail (REPLY through the smarthost), forged vs real cancellation; guests from the web calendar (local and remote), accepting on a phone (CalDAV PUT) updates the organizer, event pages, deleting cancels
- `internal/modules/mail/mail_test.go` (TestCollectContacts) — recipients collected into "Collected contacts" (names split, known and own addresses skipped, no duplicates)
- `internal/modules/mail/spam_test.go` — Junk filter: block/allow per recipient (domain vs address rule), unconfirmed allowed senders, contacts and correspondents vs a block list, IPv6 block lists, learning from web and IMAP moves (corrections, reset, bootstrap from read mail), greylisting (delay, retry window, known senders, trusted networks, cleanup)
- `internal/modules/mail/sanitize_test.go` — HTML mail sanitizing: meta refresh (also inside `noscript`/`foreignObject`), prefetch links, frames, `javascript:` links, SVG/MathML tricks, re-parsed output stays clean
- `internal/modules/mail/submit_test.go` — Submission through the relay: AUTH required/wrong/chat-only, AUTH LOGIN with user@domain, foreign envelope sender and From line, unknown local recipient, local + remote delivery with Bcc stripped, Sent copy replaced by the program's APPEND, Date/Message-ID added, dialog data
- `internal/modules/mail/proxyproto_test.go` — PROXY protocol v1/v2 parsing, trusted sources, slow clients
- `internal/modules/mail/imap_test.go` — IMAP with go-imap's client through the relay: logins (wrong password, chat-only member, user@domain), special-use LIST, STATUS, FETCH with/without \Seen, flags and keywords both ways with the web client, IDLE on delivery, SEARCH, APPEND, COPY/MOVE seen by a second connection, EXPUNGE, web deletes reported, mailbox create/rename/delete, TRYCREATE, plaintext login rule, setup dialog data and app passwords made in Mail working for IMAP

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
- `mail-relay/` — HAProxy config and systemd unit for receiving mail through a VPS (port 25 → PROXY v2 → `ssh -R` tunnel → the SMTP listen address in Administration → Mail) and for mail programs (ports 993 and 465, TLS ended by HAProxy → the IMAP and submission listen addresses)

## Common Commands

```sh
# Build
go -C tools/jsbuild run . build   # only after changing web/ (rebuilds the committed bundles)
go -C tools/jsbuild run . lock    # after changing web/deps.json
go build -o gonext .
./build.sh                    # Cross-compile for multiple platforms

# Run (open it in a browser: the first account becomes the administrator;
# all other settings are in Administration)
./gonext serve -listen :8080 -data ./data
./gonext serve -listen :443 -http :80 -acme   # own HTTPS with Let's Encrypt (Administration → Certificates)

# Modules (also in Administration → Apps)
./gonext module list
./gonext module disable notes      # takes effect at the next start

# User management (also in Administration → Users / Groups)
./gonext user add -display "Alice" -email alice@example.com alice
./gonext user quota alice 10737418240   # 10 GB
./gonext user list
./gonext user del alice -purge
./gonext user 2fa-off alice             # recover an account after losing the 2FA phone
./gonext user promote dana              # chat-only member -> full account
./gonext user admin roq                 # make an administrator (-off to undo)

# Mail (settings in Administration → Mail / Outgoing email)
./gonext mail check -probe              # DNS records + port 25 through the relay
./gonext mail alias add postmaster roq
./gonext mail alias list

# Backups (folder and schedule in Administration → Backup)
./gonext backup                         # now, into the configured folder
./gonext backup -to /mnt/usb/gonext     # somewhere else
./gonext backup verify /mnt/backup/gonext/gonext-20260101-030000
./gonext restore -from /mnt/backup/gonext/gonext-20260101-030000 -data ./data-restored

# Vault files without the server (passphrase asked or $GONEXT_VAULT_PASSPHRASE)
./gonext vault decrypt -key data/users/alice/files/Vault/.vault.json -out ./restored data/users/alice/files/Vault/*.gnv

# Import from Nextcloud
./gonext import-nextcloud nextcloud-dav.json
./gonext import-nextcloud -map robert=roq nextcloud-dav.json

# Password reset
./gonext user reset-link alice          # uses the configured server address
./gonext user add -reset-link -email bob@example.com bob
```
