# talanor — detailed reference

The in-depth companion to the [README](../README.md): setup details, how
things work, and the full mail guide.

A small Nextcloud-compatible server written in Go. It speaks enough of the
Nextcloud API for the official apps to work with **files (including sharing),
notes, contacts and calendars**, and nothing else (no Talk, activity,
dashboard, etc.).

- Files are stored as normal files on disk: `data/users/<name>/files/…`
- Notes are Markdown files in the user's `Notes/` folder, like the Nextcloud
  Notes app stores them, so they also show up in the Files app.
- Metadata (file ids, ETags, favorites), users, app passwords, calendars and
  contacts are stored in SQLite (`data/talanor.db`) through the pure-Go
  `modernc.org/sqlite` driver, so no CGO is needed.

## Quick start

```sh
go build -o talanor .            # or ./build.sh for release binaries
./talanor serve -listen :8080 -data ./data
```

Open the server in a browser. On a new server you create the first account
there: it becomes the **administrator**. Everything else — the workspace
name, the server address, outgoing email, mail domain, chat huddles, users,
groups and apps — is set up in **Administration** (the gear in the app bar,
`/index.php/settings/admin`). Then enter the server address in the app and
log in with your browser.

### HTTPS

The mobile apps expect HTTPS, and iOS needs it. There are three ways.

**talanor gets its certificate from Let's Encrypt** (the server is reachable
directly on ports 443 and 80):

```sh
./talanor serve -listen :443 -http :80 -acme
```

`-acme` serves HTTPS with a certificate for the host of the server address
(Administration → General), which talanor gets from Let's Encrypt and renews
30 days before it expires. `-http :80` answers Let's Encrypt's checks and
redirects everything else to HTTPS (optional: the check also works over
port 443). `-acme` turns on Administration → Certificates, where you can
add a contact address, use the staging server for trying things out, and
see the certificates. They are kept in `data/certs`. On a new server the
setup page is reached under the name you open it with (up to three names
are accepted until the server address is set). To bind ports below 1024
without root: `sudo setcap cap_net_bind_service=+ep ./talanor` or
`AmbientCapabilities=CAP_NET_BIND_SERVICE` in the systemd unit.

**Certificate files** you manage yourself:

```sh
./talanor serve -listen :443 -tls-cert cert.pem -tls-key key.pem
```

**A reverse proxy** in front. Example `Caddyfile`:

```
cloud.example.com {
    request_body {
        max_size 10GB
    }
    reverse_proxy 127.0.0.1:8080
}
```

Set the public URL in Administration → General → Server address
(`https://cloud.example.com`; recommended, and required for emails with
links). A sub-path such as `https://example.com/cloud` also works when the
proxy forwards the full path. Without it, the server derives its URL from
each request.

`X-Forwarded-For` / `-Host` / `-Proto` are only believed from trusted proxies:
by default loopback and private networks (`127.0.0.0/8`, `10.0.0.0/8`,
`172.16.0.0/12`, `192.168.0.0/16`, `::1`, `fc00::/7`). Change the list in
Administration → General → Trusted reverse proxies, or enter `none` when the
server is reachable directly. The proxy must send `X-Forwarded-For`
(Caddy does by default; with nginx add
`proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`), otherwise
all clients look like the proxy to the login rate limit.

### Building for other platforms

`build.sh` cross-compiles static binaries. The SQLite driver is pure Go, so
no C toolchain is needed.

```sh
./build.sh                       # default set: x86_64 arm64 armhf armv6 i386 riscv64 darwin windows freebsd
./build.sh arm64 armhf           # only these targets
./build.sh --list                # all targets (also ppc64le, s390x, windows-arm64, freebsd-arm64, …)
ARCHIVE=1 VERSION=1.0.0 ./build.sh   # also create .tar.gz/.zip archives
VULNCHECK=0 ./build.sh           # skip the vulnerability scan (e.g. offline)
```

Before building, `build.sh` runs [govulncheck](https://go.dev/doc/security/vuln/)
(pinned as a tool in `go.mod`; run it by hand with `go tool govulncheck ./...`)
and stops if the code calls a function with a known vulnerability.

Binaries land in `dist/` together with a `SHA256SUMS` file. `armhf` means
ARMv7 (Raspberry Pi 2 and later on a 32-bit OS); `armv6` is for the Pi Zero
and Pi 1.

### Administration

Administrators (members of the group `admin`) see **Administration** in the
app bar:

- **Users**: create accounts (with a password, or a link that lets the
  person choose one — emailed when outgoing email is set up), edit name,
  email, quota and groups, set a password or create a reset link, turn off
  2FA after a lost phone, log out all devices, turn chat-only members into
  full accounts, delete accounts.
- **Groups**: create groups and manage members. Members of `admin` are
  administrators; the last administrator cannot be removed.
- **General**: workspace name, server address, trusted proxies, free disk
  space to keep, rescan interval.
- **Outgoing email**: the SMTP server (smarthost), with a test email.
- **Mail** and **Chat**: the mail domain and SMTP listener, aliases and the
  DNS check; voice huddle port, public IPs and STUN servers.
- **Apps**: switch modules on and off.

Settings are stored in the database. Settings marked *restart* are read at
startup: the page then offers **Restart now** (the process replaces itself,
so systemd and similar keep tracking it).

On a server from before the administration existed, the oldest full account
becomes the administrator at the first start. The old `serve` flags and
environment variables (`-base-url`, `-smtp-host`, `TALANOR_SMTP_PASSWORD`,
`-mail-domain`, `-huddle-port`, …) still work: a given one is stored and
shown read only in the administration. Once stored, remove it from the
service file and manage the setting in the browser.

### Commands

```
talanor serve  [-listen :8080] [-data ./data] [-tls-cert F -tls-key F | -acme] [-http :80]
talanor user add    [-display N] [-email E] [-password P | -reset-link] <user>
talanor user passwd [-password P] <user>
talanor user reset-link [-base-url URL] <user>
talanor user quota  <user> <bytes|-1>
talanor user del    [-purge] <user>
talanor user 2fa-off <user>         # turn off two-factor authentication (lost phone)
talanor user promote <user>         # give a chat-only member files, calendar and contacts
talanor user admin [-off] <user>    # make (or unmake) an administrator
talanor user list
talanor module list|enable|disable [<module>]
talanor mail check [-probe]         # DNS records (and port 25) for the mail domain
talanor mail alias add|del|list [<address> [<user>]]
talanor import-nextcloud [-map ncuser=user,…] [-user ncuser,…] [-replace] [-dry-run] <export.json>
talanor version
```

All commands accept `-data` (default `$TALANOR_DATA` or `./data`); `serve`
listens on `$TALANOR_LISTEN` or `:8080` by default. The user commands are
there for scripts and emergencies; everything they do is also in the
administration.

## Connecting the apps

| What | App | How |
|---|---|---|
| Files, photos, auto-upload | Nextcloud (Android / iOS) | Enter the server URL and log in via the browser (login flow v2 or v1) |
| Notes | Nextcloud Notes (Android / iOS) | On Android via the Files app account (SSO); on iOS log in with the server URL |
| Contacts & calendars on Android | DAVx⁵ (the Files app links to it) | "Login with URL and user name", URL `https://host/remote.php/dav` |
| Contacts & calendars on iOS / macOS | System settings → Calendar / Contacts → Add CalDAV / CardDAV account | Server `host`, auto-discovery via `/.well-known/caldav` and `/.well-known/carddav` |

For DAVx⁵ and the iOS accounts you can use either the account password or an
app password.

## Moving calendars and contacts from Nextcloud

Phones that synced with a Nextcloud server can switch to talanor without
losing anything, if the server gets the data **before** the phone syncs
with it. DAVx⁵-based apps (DAVx⁵, the Murena Account Manager on /e/OS) only
upload entries changed on the phone; entries they had already synced and
can't find on the server any more are **deleted on the phone**. So don't let
the phone sync against empty calendars: turn off contact/calendar sync on
the phone until the import is done (a 404 for a missing calendar is
harmless, the phone then simply keeps its data).

The import keeps the calendar and address book names, the entries' names
and ETags and the sync change log. The phone finds everything under the
same URLs, its sync position stays valid and nothing looks changed, so it
just carries on syncing.

1. On the old server (Nextcloud does not have to be running, only its
   database), export with the same user that runs `occ`:

   ```sh
   sudo -u www-data php nextcloud-dav-export.php /var/www/nextcloud > nextcloud-dav.json
   # only some users: … /var/www/nextcloud alice bob > nextcloud-dav.json
   ```

   The script is in `scripts/`. It reads the database through Nextcloud's
   configuration (MySQL/MariaDB, PostgreSQL or SQLite). Trashed items,
   subscriptions and calendars shared by other users are not exported.

2. On the talanor server (the users must exist, same names or mapped with
   `-map`):

   ```sh
   talanor import-nextcloud -dry-run nextcloud-dav.json   # shows what would happen
   talanor import-nextcloud nextcloud-dav.json
   talanor import-nextcloud -map robert=roq nextcloud-dav.json
   ```

   Calendars and address books that don't exist yet are created; the empty
   default ones (`personal`, `contacts`) are filled. Collections that
   already have entries on talanor are left alone unless you add `-replace`.
   It can run while the server is running.

3. Turn sync on again on the phone. Anything you changed on the phone in
   the meantime is uploaded as usual.

Nextcloud's generated birthday calendar (`contact_birthdays`) is imported
as a normal calendar; it is not updated from contacts anymore.

## Web interface

Open the server address in a browser and log in with your account password.

- **Files**: browse your files and the folders shared with you, see
  thumbnails, sort, filter by type and search (also in sub folders), preview
  images, videos, audio, PDFs and text files in the browser, download files
  (folders and selections as zip), upload files and folders (also by drag and
  drop), create folders, rename, move, copy, delete, and leave shares. Right
  click a file for its menu; select several to move, download or delete them
  together.
Documents, spreadsheets and presentations are created from the Files app
("New") and open from there.

- **Documents**: write Word documents (`.docx`, which Word, LibreOffice and
  Pages open too) together, with everyone's cursor visible and changes saved
  automatically: headings, fonts and sizes, bold/italic/underline, colours
  and highlighting, alignment, lists, quotes, links, tables (merged cells,
  header rows, column widths), page breaks and pictures. Pictures can be
  uploaded, pasted, dropped or picked from your files, resized by dragging and
  cropped. "PDF" prints the document or saves it as PDF with its page size
  and margins. Word files with things the editor cannot keep (tracked
  changes, comments, headers and footers, text boxes, footnotes, …) open read
  only, with a button to make an editable copy. Markdown files (`.md`) open too,
  with simple formatting, and can be converted to `.docx`.
- **Sheets**: spreadsheets edited together live, stored as `.xlsx` (opens in
  Excel, LibreOffice, Numbers): several sheets, formulas (SUM, AVERAGE, IF,
  VLOOKUP, SUMIF, references to other sheets, …), number and date formats,
  fonts, colours, borders, alignment, merged cells, frozen rows and columns,
  column widths and row heights. Excel files with things the editor cannot
  keep (charts, pivot tables, macros, …) open read only, with a button to make
  an editable copy. `.csv` files open too (values and formulas only) and can
  be converted to `.xlsx`.
- **Slides**: presentations edited together, stored as `.pptx` (opens in
  PowerPoint, LibreOffice Impress, Keynote, Google Slides). Text boxes and
  pictures go anywhere on the slide: drag to move, handles to resize, a round
  handle to rotate; double-click a text box to write in it (fonts, sizes,
  colours, bold/italic/underline, alignment, bullets, numbering, indent).
  Text boxes can have a fill and a border; pictures can be uploaded, pasted,
  dropped or picked from Files, and cropped. Slides get a colour or a picture
  as background, speaker notes, and can be added from simple layouts,
  duplicated, reordered by dragging and deleted. Present full screen (F5),
  with a presenter window (notes, next slide, timer), or print / save as PDF.
  PowerPoint files with things the editor cannot keep (animations,
  transitions, charts, tables, SmartArt, other shapes, master slide design
  elements, …) open read only, with a button to make an editable copy.

The calendar and contact editors change only the fields you edit: alarms,
attendees, custom labels (e.g. from an iPhone), photos and any other
properties written by other apps are kept. Importing a file again updates
the entries with the same UID instead of duplicating them. A calendar or
address book can be created with a given name in its URL, to match the one
a phone still expects from another server (see "Moving calendars and
contacts from Nextcloud").

The login cookie is only accepted for reading (downloads, thumbnails).
Changes go through forms or requests protected by a CSRF token. The
Passwords page uses a strict Content-Security-Policy.

### Password resets

"Forgot password?" on the login page sends a reset link by email when
outgoing email and the server address are set up in the administration (the
link always uses the configured address, never one taken from the request).
For the SMTP server, port 465 uses TLS directly; other ports use STARTTLS.

Without email, or when moving users from another server, an administrator
creates a link instead: Administration → Users → the user → "Create a link
to set a new password" (valid for 7 days). A new account created without a
password gets such a link (emailed to the person when possible), so the user
picks their own. From the command line:

```sh
./talanor user reset-link alice
./talanor user add -reset-link -email bob@example.com bob
```

Reset links work once. Using one logs out all of the user's browser
sessions. The reset page also offers (checked by default) to log out all
devices: app passwords and Bitwarden clients.

## Tasks (kanban boards)

`/index.php/apps/tasks/` is a kanban board for your task lists. It is an
installable web app (PWA) that also works offline.

**Boards are CalDAV task lists**, so the cards also show up in the task app
on your phone: with DAVx⁵ or the Murena Account Manager in OpenTasks, jtx
Board or Tasks.org, and in Reminders on iOS. Every task list on the server is a
board. The "+ New board" menu entry creates a task-only list with the columns
"To do", "In progress" and "Done". A list without columns (such as the
default "Personal" calendar) can get them with one tap.

How the board is stored (the same layout Nextcloud Deck uses for its boards
in CalDAV):

| Board | CalDAV |
|---|---|
| Board | a calendar collection that supports `VTODO` |
| Column | a `VTODO` with the summary `List : <column name>` |
| Card | a `VTODO` whose `RELATED-TO` is the UID of its column, so it is a subtask of the column |
| Checklist item | a `VTODO` whose `RELATED-TO` is the card's UID |
| Order of columns and cards | `X-APPLE-SORT-ORDER`, also used by Nextcloud Tasks and Apple Reminders |
| Done column | `X-GONEXT-DONE-COLUMN:TRUE` on the column (any column can be chosen in its menu) |
| Labels, due date, priority, description | `CATEGORIES`, `DUE`, `PRIORITY`, `DESCRIPTION` |
| Attachments | `ATTACH` with the file's WebDAV URL and `FILENAME`, `FMTTYPE`, `SIZE`, `X-GONEXT-FILEID` |

**Attachments:** attach files to a card in its editor (button, drag and drop
or pasting an image), or drop files on a card on the board. The first image
is shown as the card's cover. Attachments are normal files of the board owner
in `Tasks/<board name>/`, so they also count against the owner's quota; people
the board is shared with can open them through the board. Deleting an
attachment or its card deletes the file. Attaching needs a connection.

Moving a card into the done column completes the task (`STATUS:COMPLETED`,
`COMPLETED`, `PERCENT-COMPLETE:100`), and moving it out reopens it. It also
works the other way round: a task ticked off on the phone shows up in the done
column, and one reopened on the phone goes back to the first column. Tasks
created on the phone without a column appear in the first column. The server
edits tasks in place, so properties written by other apps are kept.

**Phones and tablets:** one column per screen, with tabs to jump between
columns. Swipe sideways to change columns, and long-press a card to drag it.
Hold a dragged card at the screen edge to move to the next column. Tap a card
to edit it, including moving it to another column. On larger screens all
columns are shown side by side and cards are dragged with the mouse.

**Install and offline use:** on Android open the menu → "Install app" (or
the browser's "Add to home screen"). On iOS use Safari → Share → "Add to Home
Screen". The app files are cached by a service worker, and the boards are kept
in the browser's IndexedDB:

- Changes made offline are queued on the device, shown with a dot on the
  card, and sent when the connection is back. The app syncs when it opens,
  regains the connection or comes back into view, and every 30 seconds while
  it is open.
- Only the changed fields of a task are sent, and the server applies them to
  its current version. Changes to different fields on the phone and on the
  board are both kept; for the same field, the later change wins.

iOS has no background sync for web apps, so changes are sent the next time
the app is opened. iOS may also clear web app data that has not been used for
weeks, and installing the app to the home screen makes that less likely.
Changes not sent yet are lost in that case; everything else is reloaded from
the server. Installing needs HTTPS (or `localhost`).

**Sharing:** boards are shared like calendars, from Calendar → Calendars
("Share…" in the board menu leads there). Read-only boards can't be edited on
the board either.

The app talks to a small JSON API under `/index.php/apps/tasks/api/`. It
accepts the web session (with the CSRF token in the `requesttoken` header) or
Basic auth with an app password:

| Request | Purpose |
|---|---|
| `GET session` | user and CSRF token |
| `GET boards` | task lists with their sync tokens |
| `POST boards` `{name, color}` | new board with default columns |
| `PATCH` / `DELETE boards/<id>` | rename, recolor, delete (or leave a shared board) |
| `GET boards/<id>/changes?since=<token>` | tasks changed since the token (all with `full: true` when the token is missing or unknown), deleted task names |
| `POST boards/<id>/ops` `{ops: [{id, type: create/update/delete, uri, uid, kind, fields}]}` | apply changes; `fields` holds only what changed (`title`, `description`, `status`, `priority`, `due`, `tags`, `parent`, `sort`, `done`) |

Due times are read and written in the time zone given as `?tz=`. The app sends
the browser's time zone.

## Chat (Campfire)

`/index.php/apps/campfire/` is a group chat, installable as an app (PWA) on
phones and desktops:

- **Rooms**: open rooms (everyone) and private rooms (the people you add),
  plus direct conversations with one or more people. Everyone also has a
  conversation with themselves for notes, links and files, always first among
  the direct conversations. Otherwise the sidebar shows the rooms with the
  latest activity first. History loads as you scroll up.
- **Messages**: Markdown (`**bold**`, `*italic*`, `` `code` ``, code blocks,
  quotes, lists, links), `@user` mentions with suggestions, editing and
  deleting your own messages, unread counts and a "New" line.
- **Presence**: green dot = the app is open and in use, yellow = open but
  idle or in the background; "… is typing" in the room.
- **Avatars**: everyone can upload a picture (Profile).
- **Files and pictures**: attach up to 10 files per message (25 MB each) with
  the paperclip, by pasting or by dropping them on the conversation. Pictures
  show inline (with a scaled preview), other files as downloads. People with a
  full account can also share a document from their Files; a copy goes into
  the chat, so chat-only members can open it too. Files are stored in the
  database and removed with their message.
- **Huddles**: drop-in voice calls, one per room (headphones button). The
  server forwards everyone's audio (an SFU built with Pion), so a huddle works
  with many people; speaking indicators, mute, and a bar to get back to the
  room. **Screen sharing** inside a huddle (screen button in the huddle bar,
  desktop browsers): everyone in the huddle sees it above the messages, with
  a full screen button. The room notes when a huddle started and ended (how
  long, who took part). Starting a huddle notifies the people whose
  notification level for the room is "Everything". Media uses **one port, UDP 7882** (TCP 7882 as a fallback):
  forward it to the server and, behind NAT, give the public address in
  Administration → Chat (port 0 there turns huddles off). Browsers allow the
  microphone only over HTTPS (or on localhost).
- **Notifications**: Web Push while you are away (Profile → Notifications on
  this device), per room as you choose with the bell in the room header:
  **All messages** (every message and huddle; the default), **Only
  @mentions** (muted, except when someone mentions you), **Muted**, or
  **Muted and hidden** (rooms only: also hidden from the sidebar). While the app is open it plays a sound instead, by the
  same setting (a chime for messages, a longer one when a huddle starts;
  Profile → Sounds on this device). On iPhone/iPad this needs the
  app on the Home Screen. Messages are end-to-end encrypted for the push
  service (RFC 8291); the server keeps its own VAPID key.
- **Invites**: people with a full account create one-time invite links (7
  days, also as a QR code), optionally for a private room. Whoever opens the
  link picks a name and password and gets a **chat-only account**: they can
  use the chat and their account page in the browser, nothing else (no files,
  WebDAV, CalDAV/CardDAV, app passwords). Administration → Users marks them
  "chat only" and turns one into a full account ("Make a full account").

Live updates use one Server-Sent Events stream per tab, so no WebSocket setup
is needed in a reverse proxy (it must not buffer responses; nginx honours
`X-Accel-Buffering: no`).

## Mail

`/index.php/apps/mail/` is email for **one domain** of your own
(Administration → Mail → Mail domain, then restart). Without a domain the
Mail app stays hidden.

- **Addresses**: every full account receives mail as `username@example.com`.
  `username+anything@` works too (handy for sign-ups). Aliases point other
  addresses at an account (Administration → Mail → Aliases). People can
  send from their own address and from their aliases. Chat-only members have
  no mailbox.
- **Web mail**: Inbox, Drafts, Sent, Archive, Junk, Trash and your own
  folders. Conversations are shown as threads. You get full-text search,
  stars, read/unread, move, spam/not spam, and undo for moves. Trash and
  Junk empty themselves after 30 days.
- **Writing**: reply, reply all, forward (with the attachments), Cc/Bcc, and
  drafts that save automatically. Attachments come from your computer
  (button or drag and drop) or from your Files (several at once, also from
  different folders). Address suggestions come from your **contacts** (all
  address books you can see) first, then from people you have exchanged
  mail with. Ctrl+Enter sends.
- **Contacts fill themselves**: everyone you write to (To, Cc, Bcc) or invite
  to an event who isn't in one of your address books yet is added to the
  address book **Collected contacts**, with the name from the address
  ("Jane Doe <jane@…>" becomes Jane Doe). It syncs to your phone like any
  other address book, and you can move or edit the entries in Contacts.
- **Reading safely**: HTML mail is shown in a sandbox without scripts or
  forms. Pictures from the web are blocked until you click "Show pictures",
  so senders cannot tell when you read their mail. Attachments download to
  your computer or go straight into Files (one by one, or "Save all to
  Files"). "Show original" shows the raw message.
- **Invitations** work between Mail and Calendar:
  - An invitation email puts the event into your calendar right away, marked
    as not answered yet (dashed, with "?"). The mail shows a card with the
    time in your time zone, place, organizer, guests and their answers, and
    other events at the same time. Yes / Maybe / No answer the organizer by
    email.
  - You can also answer in Calendar (the "Invitations" box above the month,
    or on the event) or in your phone's calendar app. All three send the same
    answer.
  - Declined invitations disappear from the month view. Updates from the
    organizer change the event; a new time asks you again. Cancellations
    strike the event through.
  - Only messages from the organizer's address (or, for answers, from the
    guest's address) change your calendar. Others are shown, but nothing
    happens automatically.
  - **Inviting people**: add guests to an event in Calendar (or in a phone
    calendar app that syncs with talanor). They get an invitation they can
    answer in Gmail, Outlook, Apple Mail and so on (or in talanor, if they
    are on this server). Their answers show up next to each guest.
  - Changing the time or place sends an update. Removing a guest, deleting
    the event or deleting one occurrence of a repeating event tells the
    people concerned.
- **Spam and forgery checks**: SPF, DKIM and DMARC are checked for every
  incoming message.
  - Mail that fails the sender domain's DMARC policy `p=reject` is refused.
  - Doubtful mail goes to Junk: DMARC `quarantine` failures, SPF failures
    without a valid signature, addresses on DNS block lists (optional,
    Administration → Mail), and mail claiming to come from your own domain that
    doesn't pass DMARC.
  - A warning sits above messages whose sender could not be verified.
- **Sending** goes through the SMTP server set in Administration → Outgoing
  email (a relay such as smtp2go). Mail to other people on your own server is
  delivered directly. When the relay is unreachable, messages wait and are
  retried for three days ("… waiting to be sent" in the sidebar). If a
  message cannot be delivered, a notice lands in your Inbox.
- **Storage**: messages are files in `data/users/<name>/mail/` (outside
  Files) and count towards the user's quota.
- Phone and desktop mail apps connect over **IMAP** and **SMTP submission**
  (Mail → "Use in other mail apps" shows the settings and creates an app
  password). With the relay setup below, HAProxy also forwards ports 993 and
  465.

### Going live

Mail needs two things: other mail servers must be able to **reach** your
server on port 25, and your outgoing mail must be **trusted**. This guide
uses the setup talanor was built for:

```
Incoming:  sender ──:25──▶ VPS (HAProxy) ──PROXY header──▶ ssh tunnel ──▶ talanor :2525 (at home)
Outgoing:  talanor ──▶ smtp2go (signs with DKIM) ──▶ recipient
```

Your talanor server can sit at home behind NAT, ngrok or similar. Only a
small VPS with a public address needs port 25 open (inbound; most providers
allow it). You never send from your home IP or the VPS, so you don't have
to deal with IP reputation or blocked outbound port 25.

Below, `example.com` is your domain, `mx.example.com` the VPS, and `robert`
your talanor user. Replace them.

#### 1. Outgoing mail: smtp2go

1. In smtp2go, **Sending → Verified Senders → Sender Domains**: add
   `example.com`. smtp2go shows a few CNAME records (DKIM and the return
   path). Publish them at your DNS provider (step 2) and let smtp2go verify
   them.
2. **Sending → SMTP Users**: create a user for talanor and note the password.
   smtp2go accepts it on `mail.smtp2go.com`, port 587 (STARTTLS) or 2525.

#### 2. DNS records

At your domain's DNS provider:

| Name | Type | Value | Why |
|---|---|---|---|
| `mx.example.com` | A | public IP of the VPS | where other servers connect |
| `example.com` | MX | `10 mx.example.com.` | "mail for example.com goes there" |
| `example.com` | TXT | `v=spf1 include:spf.smtp2go.com -all` | only smtp2go may send as example.com |
| `_dmarc.example.com` | TXT | `v=DMARC1; p=quarantine; adkim=r; aspf=r` | receivers junk forged mail in your name |
| *(from smtp2go)* | CNAME | as shown by smtp2go | DKIM signatures, bounce handling |

- There must be **only one** SPF record. If you already have one (for
  example from a previous mail provider), merge them instead of adding a
  second one.
- Remove MX records of a previous mail provider. Otherwise part of your mail
  keeps going there.
- You can start DMARC with `p=none` while testing and switch to
  `p=quarantine` once mail flows. `talanor mail check` reminds you.
- Optional: a PTR (reverse DNS) record for the VPS IP pointing to
  `mx.example.com`, set at your VPS provider. It's not required for
  receiving, but tidy.

#### 3. The VPS: HAProxy on port 25

On the VPS (Debian/Ubuntu shown):

```sh
sudo apt install haproxy
sudo ss -ltnp | grep ':25 '        # nothing may listen on 25 yet (remove a preinstalled Postfix/Exim)
```

Add the contents of [`scripts/mail-relay/haproxy.cfg`](../scripts/mail-relay/haproxy.cfg)
to `/etc/haproxy/haproxy.cfg`. It accepts port 25 and passes every
connection to `127.0.0.1:2525` on the VPS, which is the end of the tunnel
from step 4. A PROXY v2 header in front tells talanor who the real sender is.
Then:

```sh
sudo systemctl enable --now haproxy
sudo systemctl reload haproxy      # after later changes
```

Open TCP port 25 in the VPS firewall (`ufw allow 25/tcp`) and, if your
provider has one, in its cloud firewall. HAProxy updates come with the
normal system updates.

Create a user for the tunnel whose key may do nothing but open that one
port:

```sh
sudo useradd -m -s /usr/sbin/nologin tunnel
sudo mkdir -p ~tunnel/.ssh
# one line; the key is the public key of the talanor machine (step 4):
echo 'restrict,port-forwarding,permitlisten="127.0.0.1:2525" ssh-ed25519 AAAA… talanor-mail' | sudo tee ~tunnel/.ssh/authorized_keys
sudo chown -R tunnel: ~tunnel/.ssh && sudo chmod 600 ~tunnel/.ssh/authorized_keys
```

The tunnel only listens on the VPS's `127.0.0.1`, so nobody on the internet
can reach it directly. HAProxy is the only way in, which matters because
talanor believes the sender address in the PROXY header.

#### 4. The talanor machine: the tunnel

As the user that will run the tunnel (`talanor` below):

```sh
ssh-keygen -t ed25519 -f ~/.ssh/talanor-mail -N '' -C talanor-mail   # put the .pub into the VPS (step 3)
ssh -i ~/.ssh/talanor-mail tunnel@mx.example.com -N -R 127.0.0.1:2525:127.0.0.1:2525   # test once, accept the host key, Ctrl+C
```

Then install [`scripts/mail-relay/talanor-mail-tunnel.service`](../scripts/mail-relay/talanor-mail-tunnel.service)
as `/etc/systemd/system/talanor-mail-tunnel.service`. Adjust `User=`, the
VPS address and the key path if yours differ.
Then:

```sh
sudo systemctl enable --now talanor-mail-tunnel
systemctl status talanor-mail-tunnel
```

It reconnects by itself after network outages. While the tunnel or your
server is down, senders get "try again later". They keep the mail and retry
for several days, so short outages lose nothing.

#### 5. Turn mail on in talanor

In Administration:

1. **General → Server address**: `https://cloud.example.com`.
2. **Outgoing email**: SMTP server `mail.smtp2go.com`, port 587, the smtp2go
   user and password, sender `Cloud <cloud@example.com>`. "Send a test
   email" checks it.
3. **Mail → Mail domain**: `example.com`, then **Restart now**.

The other Mail settings:

- **SMTP listen address** defaults to `127.0.0.1:2525` (the tunnel's end),
  and **PROXY protocol header** is on. Connections without a PROXY header,
  or not from a trusted proxy (General; localhost is trusted by default),
  are dropped.
- **MX host name** defaults to `mx.<domain>`. Set it if your MX host has
  another name.
- **A certificate for the MX host name** enables STARTTLS for incoming mail
  (and IMAP/submission when talanor ends TLS itself). Simplest: turn on
  **Certificates → Get certificates from Let's Encrypt** and leave the
  certificate files in Mail empty. talanor then gets and renews the
  certificate for `mx.example.com` itself. Let's Encrypt checks the name by
  fetching `http://mx.example.com/.well-known/acme-challenge/…`, so port 80
  of the VPS has to reach talanor: see the `acme_in` part of
  [`haproxy.cfg`](../scripts/mail-relay/haproxy.cfg) and the fourth tunnel in
  the unit file. With this, the VPS needs no certbot: let HAProxy pass 993
  and 465 through and turn on "IMAP over TLS" and "Submission over TLS"
  (the alternative at the end of `haproxy.cfg`).
  Or set **TLS certificate / key file**, e.g. copied from certbot on the
  VPS; files are re-read when they change, and with Let's Encrypt on talanor
  falls back to its own certificate when they are missing or expired.
  Without any certificate, mail still arrives, just unencrypted between the
  sender and you.
- **Largest message** (default 25 MB) limits incoming and outgoing messages.
- **DNS block lists** (`zen.spamhaus.org`) turns on block lists. Spamhaus
  doesn't answer queries through big public resolvers (8.8.8.8, 1.1.1.1).
  Use your own resolver, or skip it.

Other mail servers expect `postmaster@` (and often `abuse@`) to reach a
person: add them under Administration → Mail → Aliases (or
`./talanor mail alias add postmaster robert`).

#### 6. Check and test

Administration → Mail → **Check DNS records** checks MX, the MX host's
address, SPF, DMARC and postmaster@. **Check with a test connection to port
25** also connects to port 25 of `mx.example.com` and expects talanor's
greeting, which tests HAProxy and the tunnel end to end. The same from the
command line: `./talanor mail check -probe`. DNS
changes can take a while to show up.

Then:

1. Send a mail from a Gmail (or other) account to `robert@example.com`. It
   should appear in the Inbox within seconds. The line below the message
   shows `spf=pass dkim=pass dmarc=pass` for Gmail.
2. Reply from talanor. In Gmail, open the reply → ⋮ → **Show original**. SPF,
   DKIM and DMARC should all say `PASS`. If DKIM is missing, the smtp2go
   sender domain isn't verified yet (step 1).
3. Optional: [mail-tester.com](https://www.mail-tester.com) scores a test
   message you send to it.

#### Troubleshooting

- **Nothing arrives.** Run `talanor mail check -probe`.
  - "Cannot connect": port 25 is closed on the VPS (firewall, provider) or
    HAProxy isn't running.
  - "Connected, but no greeting": the tunnel is down
    (`systemctl status talanor-mail-tunnel`), or talanor doesn't listen on
    the SMTP listen address.
- **talanor logs "not a trusted proxy" or "missing or invalid PROXY protocol
  header".** Something other than HAProxy-through-the-tunnel connects to
  the listener, or HAProxy lacks `send-proxy-v2`. For a quick local test
  without HAProxy, turn off the PROXY protocol setting (never with the
  listener reachable from outside).
- **Incoming mail lands in Junk.** Open it. The line below the message shows
  the sender checks, and "Not spam" moves it back.
- **Sent mail lands in the recipient's spam.** Check that the smtp2go domain
  verification is complete, that there is exactly one SPF record with
  `include:spf.smtp2go.com`, and that DMARC exists.
- **"Sending to other domains is not set up".** The SMTP server (and the
  sender) are missing in Administration → Outgoing email.

## Passwords app and Murena backups

The server implements the parts of the Nextcloud **Passwords** app API
(`/index.php/apps/passwords/api/1.0/…`) that the Murena / NextcloudPasswords
Android app uses: sessions with end-to-end encryption, the keychain,
passwords, folders, settings and the password generator. Everything is
encrypted on the phone; the server stores only encrypted data and what it
needs to check the master password.

Murena OS's system backup (Murena Backup, a Seedvault fork) needs both
WebDAV and the Passwords app: the backup encryption key is kept as an
encrypted entry ("Murena Device Backups") in Passwords. To set it up:

1. In the browser, log in and open **Passwords**, then choose a master
   password. If you forget it, the passwords and backups can't be recovered.
   The page encrypts everything in the browser, and the server only gets
   what it needs to check the password.
2. On the phone: Settings → Accounts → Add account → **Murena**. Expand the
   server option and enter your server URL, user name and password.
   Contacts, calendars and the account used by Passwords and Backup come
   from this account.
3. Open the Passwords app and unlock it with the master password.
4. Start the backup (Settings → System → Backup). It asks Passwords for the
   key, then uploads the encrypted backup to `.AndroidBackup` in your
   files. Restoring on a new phone works the same way: add the Murena
   account, unlock Passwords, then restore.

Two scripts check the encryption: `scripts/passwords_client_check.py` runs
the Android client's protocol with the real libsodium library, and
`scripts/passwords_web_check.mjs` runs the web page's crypto code under
Node.js. The test suite runs both (when Python/libsodium and Node are
available) and checks that each side can read data written by the other.

## Bitwarden

The server also speaks enough of the Bitwarden server API for the official
**Bitwarden** apps: Android, iOS, the browser extensions, the desktop apps
and the CLI. Use it as the password manager with autofill on all devices.
It is a separate vault from the Nextcloud Passwords one above (the
encryption schemes differ), so the Murena backup key stays where it is.

The server URL to enter in the apps is your base URL plus `/bitwarden`, for
example `https://cloud.example.com/bitwarden`. The apps need HTTPS.

1. Make sure your account has an email address (Account page). It becomes
   the Bitwarden login name and can't be changed for the vault later.
2. In the browser, open **Passwords** and click **Enable Bitwarden**. This
   opens a 15-minute window in which only your email can register.
3. In a Bitwarden app, choose **Self-hosted** on the login screen ("Logging
   in on"), enter the server URL, then **Create account** with that email
   and a master password. If you forget the master password, the vault can't
   be recovered (it can only be reset on the Passwords page).
4. Log in on your other devices with the same URL, email and master password.

Everything is encrypted by the apps. The server stores the encrypted items,
the wrapped user key and a bcrypt hash of the hash the apps derive from the
master password. Changing the master password in an app logs out the other
devices. The Passwords page lists the logged-in devices and can log them out
or delete the vault.

Importing works in the browser extension (Settings → Vault → Import items),
the desktop app (File → Import data) and the CLI (`bw import`). The mobile
apps import through the web vault, which this server doesn't provide:
their **Import** link opens a page at the server URL that explains this.

Supported: login, prelogin, registration, refresh tokens, sync, all item
types, folders, favorites, trash/restore, bulk move/delete, import, purge,
master password and KDF changes (PBKDF2 and Argon2id). Not supported:
organizations and sharing, attachments, Send, two-factor login, emergency
access, push notifications (apps sync when opened or on pull-to-refresh),
website icons and the web vault.

`scripts/bitwarden_cli_check.mjs` checks the server with the official
Bitwarden CLI: it enables Bitwarden for a user through the web page,
creates the vault like the apps do, then logs in with `bw` (via `npx`),
creates, edits, lists, reads and deletes items. For a local test server with
a self-signed certificate, pass it with `NODE_EXTRA_CA_CERTS=cert.pem`.

## How login works

The apps never store your real password:

1. The app checks `/status.php`, then opens the login page in a browser or
   web view (login flow v2: `POST /index.php/login/v2` returns a login URL
   and a poll token).
2. You enter your user name and password on that page. The server creates a
   random 72-character **app password** for this device and stores only its
   SHA-256 hash.
3. The app polls `/index.php/login/v2/poll` and receives the server URL,
   your user name and the app password. Polling only works once, and flows
   expire after 20 minutes.
4. From then on every request uses HTTP Basic auth with that app password.
   Logging out in the app deletes it on the server
   (`DELETE /ocs/v2.php/core/apppassword`).

Older clients use login flow v1 (`/index.php/login/flow`, which redirects to
`nc://login/…`). DAVx⁵, iOS accounts and scripts can also send the account
password directly over Basic auth. Account passwords are stored as bcrypt
hashes. Successful logins are cached for 5 minutes so bcrypt doesn't run on
every request.

For login flow v2 the user confirms the new device on a "Grant access" page
that shows where the login was started, so a login link sent by someone
else cannot silently connect their device. When SMTP is configured, users
with an email address get a notice for every newly connected device.

### Security

- **Brute force protection.** Failed password checks (logins, share
  passwords, Bitwarden, Passwords master password) are counted per client
  address (IPv6 per /64) and per account, decaying with a 15 minute
  half-life. After 5 failures an address waits 0.5 s, doubling up to 30 s,
  and gets `429 Too Many Requests` once it has too many; accounts are only
  slowed down (up to 10 s), never locked. App passwords are checked first and
  are not throttled, so devices keep syncing. Unknown user names cost the
  same time as wrong passwords.
- **Two-factor authentication** (TOTP, optional per user) is set up on the
  account page with any authenticator app, and comes with 10 single-use
  backup codes. With it on, the web login and the app login flows ask for a
  code, and HTTP Basic auth only accepts app passwords (as in Nextcloud).
  Apps that log in with the account password (DAVx⁵ "user name and
  password", the Murena account, iOS accounts) need an app password, which
  the account page can create; it warns when such an app was seen recently.
- **Logging out everywhere.** The account page can log out all apps,
  Bitwarden clients and browsers, optionally together with a password change.
- **User content cannot run as a page of this site.** Downloads are served
  as attachments with a sandbox CSP; unauthenticated direct links (media
  streaming) only show images, audio and video inline. The OCS API does not
  accept the browser session cookie, so a script can never fetch an app
  password with it.
- **Storage limits.** Uploads (WebDAV, chunks, public upload links, web
  uploads, notes, task attachments) stop at the user's quota, also without a
  `Content-Length`, and always leave the free disk space set in
  Administration → General (256 MiB) free on
  the data disk.
- **Headers.** Every response sends `X-Content-Type-Options: nosniff`,
  `X-Frame-Options: SAMEORIGIN`, `Referrer-Policy: same-origin` and a basic
  Content-Security-Policy; HSTS over HTTPS.
- The database (`talanor.db`, holding hashes and tokens) is made readable by
  its owner only.

## Sharing

Both share types the apps offer are supported:

- **Share with another user.** The recipient sees the item in their own
  root folder, with a ` (2)` suffix if the name is taken. They can rename
  or move it anywhere in their files, or delete it to leave the share. The
  permissions you set (read, edit, create, delete) are enforced. Changes on
  either side appear for both users.
- **Public links.** These support read-only, "allow upload and editing" and
  file drop (upload only), an optional password, an expiry date, a note, a
  label and hiding downloads. The link opens a web page at
  `/index.php/s/<token>` for browsing, previewing, downloading (folders as
  zip) and uploading. Links also work over WebDAV at
  `/public.php/webdav` (token as user name, link password as password) and
  `/public.php/dav/files/<token>`.

Resharing, group shares, sharing by email and federated sharing are not
supported. The server says so in its capabilities, so the apps hide those
options.

### Sharing calendars

Calendars can be shared with other users on the web calendar page
(Calendars → Manage → Sharing), with "Can view" or "Can edit" access:

- The calendar appears in the recipient's calendar list (and on their
  phones, via DAVx⁵, the Murena Account Manager or iOS) as
  `<calendar>_shared_by_<owner>`, named "Calendar (Owner)". Both see the
  same events; changes by either side sync to everyone.
- "Can view" calendars are read only: phones show them as read-only, and the
  server refuses changes.
- Recipients can give the calendar their own name and color (on the web page
  or in their calendar app) without affecting the owner, and remove it from
  their calendars, which ends the share.
- The owner can change the access or unshare at any time. Deleting the
  calendar removes it for everyone.

Calendars shared with you can't be shared further. Address books can't be
shared.

## What's implemented

| Area | Endpoints |
|---|---|
| Status | `/status.php` |
| Login | Login flow v2 (`/index.php/login/v2`, poll, browser page), login flow v1 (`/index.php/login/flow` → `nc://login/…`), `core/getapppassword`, `core/apppassword` (delete / rotate) |
| OCS | `cloud/capabilities`, `cloud/user`, `cloud/users/{id}`, unified search (files provider), empty answers for shares, notifications, navigation |
| WebDAV files | `/remote.php/dav/files/{user}` and `/remote.php/webdav`: PROPFIND (Nextcloud properties such as `oc:fileid`, `oc:id`, `oc:permissions`, `oc:size`, `oc:favorite`, `nc:has-preview`, quota), GET/HEAD with ranges, PUT with `X-OC-Mtime`, MKCOL, DELETE, MOVE, COPY, PROPPATCH (favorites, mtime), REPORT `oc:filter-files` (favorites), SEARCH (media / recent views) |
| Upload headers | `X-OC-Mtime` (answers `X-OC-MTime: accepted`), `X-OC-CTime`, `X-NC-WebDAV-Auto-Mkcol` (creates missing parent folders, used by auto-upload), `OC-Checksum` (SHA1/MD5/SHA256/Adler32: verified, stored, returned as `oc:checksums` and on download), `OC-Total-Length`, `If-Match` / `If-None-Match`. Responses carry `ETag`, `OC-ETag` and `OC-FileId` |
| Sharing | OCS Share API (`apps/files_sharing/api/v1/shares`: list, `shared_with_me`, create, get, update, delete; `sharees` search), received shares mounted in the recipient's WebDAV tree, public link pages, downloads, uploads and previews, public WebDAV |
| Chunked upload | `/remote.php/dav/uploads/{user}/{id}`: MKCOL, PUT chunks, MOVE `.file`, with chunk names from v1 and v2 |
| Previews | `/index.php/core/preview`, `/core/preview.png`, `/apps/files/api/v1/thumbnail/…`. JPEG (respects EXIF rotation), PNG, GIF, WebP, BMP, TIFF; videos and HEIC when `ffmpeg` is installed. Thumbnails are cached per file version |
| Photo albums | Nextcloud Photos API at `/remote.php/dav/photos/<user>/albums`: list albums (cover photo, item count, date range, location), create, rename, delete, add photos and videos (`COPY` from files, also whole folders), remove items, favorites, public album links (`/index.php/apps/photos/public/<token>` with gallery, download and zip). Albums only reference files, they never copy them |
| Media streaming | `POST /ocs/v2.php/apps/dav/api/v1/direct` creates a no-auth download link (`/remote.php/direct/<token>`, valid 8 hours, supports ranges). The Android app's video and audio player uses it |
| Avatars | `/index.php/avatar/{user}/{size}` (generated initials) |
| Notes | Notes API v1 (and v0.2): list (with `exclude`, `pruneBefore`, `chunkSize`/`chunkCursor`, ETag/304), get, create, update (`If-Match`, rename and move between categories), delete, settings |
| CalDAV | Principal discovery, calendar home, MKCALENDAR / extended MKCOL, PROPPATCH (name, color, description, order), GET/PUT/DELETE events and tasks with ETags and preconditions, `calendar-query` (component and time range), `calendar-multiget`, `sync-collection`, full-calendar `.ics` export via GET, calendars shared by other users (read-only ones announced via `current-user-privilege-set`) |
| Tasks | Kanban web app with offline support on top of CalDAV task lists, JSON API under `/index.php/apps/tasks/api/` (see [Tasks](#tasks-kanban-boards)) |
| Bitwarden | `/bitwarden/identity/…` (prelogin, `connect/token`, registration), `/bitwarden/api/…` (config, sync, accounts, ciphers, folders, devices), see [Bitwarden](#bitwarden) |
| CardDAV | Address book home, extended MKCOL, GET/PUT/DELETE vCards, `addressbook-multiget`, `addressbook-query`, `sync-collection` |

Every new user gets a "Personal" calendar and a "Contacts" address book.

Files added, changed or deleted directly on disk are picked up when their
folder is listed, by a full scan at startup, and by a rescan every 15
minutes (Administration → General → Rescan interval).

## Limitations

- No comments, tags, activities or file locking (no WebDAV LOCK, so
  Windows/macOS Finder mounts are read-mostly).
- Bitwarden: personal vaults only (no organizations, attachments, Send,
  two-factor login or push notifications), see [Bitwarden](#bitwarden).
- Passwords: no sharing of passwords, tags are stored but not used, no
  password security checks (every entry is reported as "good").
- Sharing covers users and public links only: no resharing, groups, email or
  federation.
- `calendar-query` evaluates component and time-range filters but ignores
  property filters, and treats open-ended recurring events as matching every
  range. This returns a superset, which CalDAV clients handle.
- No free/busy reports.
- The calendar web page edits whole series of repeating events (or deletes
  single occurrences); changing one occurrence needs a calendar app. Rules
  it can't expand (e.g. `BYSETPOS`) show only their first occurrence there.
- Mail serves one domain.

## Modules

Apart from the core (accounts, WebDAV, CalDAV/CardDAV and the sync apps),
the apps (Files, Calendar, Contacts, Tasks, Notes, Passwords, Documents,
Sheets, Slides, Whiteboards, Forms, Photos, Chat, Mail, …) are modules that can be switched off:

```sh
talanor module list
talanor module disable passwords   # applied at the next start
```

## Development

```sh
go test ./...
```

The editors' JavaScript lives in `web/` and is bundled into
`internal/modules/*/assets/` (committed) by a pure-Go tool, so Node.js is not
needed: `go -C tools/jsbuild run . build`. JavaScript tests run with Deno:
`cd web && deno test --no-check --allow-env`.

The tests in `internal/server/server_test.go` exercise the HTTP API end to
end: login flows, WebDAV, chunked uploads, search, previews, the Notes API,
CalDAV and CardDAV. `sharing_test.go` covers user shares, public links and the
upload headers. `tasks_test.go` covers the Tasks API together with CalDAV
clients, and runs the board rules (`scripts/tasks_board_check.mjs`) in Node
when it is installed.
