# Talanor

**Your own private cloud in one file.** Talanor is a small, self-hosted
server for files, calendars, contacts, mail, chat and office documents. It
works with the official **Nextcloud apps** on your phone and computer, and
comes with a full web interface for everything else.

- **One program, no dependencies.** A single binary with a built-in
  database. No PHP, no separate database server, no Docker needed.
- **Your files stay normal files.** Everything you upload lives as ordinary
  files in a folder on your disk.
- **Set up in the browser.** Start it, open it, create your account — you
  are the administrator. All settings are in the web interface.
- **Runs almost anywhere.** Linux, macOS, Windows, FreeBSD; PCs, servers and
  Raspberry Pis.

---

## Contents

1. [What you get](#what-you-get)
2. [Install](#install)
3. [First start](#first-start)
4. [Put it on the internet (HTTPS)](#put-it-on-the-internet-https)
5. [Run it as a service](#run-it-as-a-service)
6. [Configure](#configure)
7. [Connect your phone and computer](#connect-your-phone-and-computer)
8. [Backups and updates](#backups-and-updates)
9. [Command line](#command-line)
10. [Moving from Nextcloud](#moving-from-nextcloud)
11. [Where your data lives](#where-your-data-lives)
12. [For developers](#for-developers)

---

## What you get

Everything below works right after installation. Each app can be switched
off in **Administration → Apps**.

| App | What it does |
|---|---|
| **Files** | Upload, browse, preview, search (also inside documents and PDFs), share with other users or with a public link (password, expiry, upload-only). Deleted files go to a **trash bin**, older versions are kept automatically. Sync with the Nextcloud desktop and mobile apps, including photo auto-upload. |
| **Vault** | An end-to-end encrypted folder inside Files. Encrypted in your browser; the server never sees the contents. |
| **Photos** | A timeline of your pictures and videos, albums (also shared albums others can add to), public album links and a map of where photos were taken. |
| **Documents** | Write Word documents (`.docx`) together in real time. Markdown (`.md`) works too. |
| **Sheets** | Spreadsheets (`.xlsx`, `.csv`) with formulas, edited together live. |
| **Slides** | Presentations (`.pptx`) with a presenter view. |
| **Whiteboards** | Draw together on an infinite board (`.excalidraw` files). |
| **Calendar** | Calendars synced with your phone (CalDAV), sharing, reminders, invitations, and **booking pages** where others can book a time with you (like Calendly). |
| **Contacts** | Address books synced with your phone (CardDAV). |
| **Tasks** | Kanban boards that also show up as to-do lists on your phone. Works offline. |
| **Notes** | Markdown notes, compatible with the Nextcloud Notes apps. |
| **Forms** | Surveys and sign-up forms with sections and conditional questions. Answers are collected into a spreadsheet in your Files. |
| **Chat** | Group chat with rooms, direct messages, file sharing, push notifications and **voice/video huddles** with screen sharing. Invite guests with a link — they get a chat-only account. |
| **Mail** | Email for your own domain: web mail, spam filter, and IMAP/SMTP for mail programs like Thunderbird or your phone's mail app. *(Needs some extra setup — see [Mail](#mail).)* |
| **Passwords** | A password manager compatible with the **Bitwarden** apps and browser extensions, plus the Nextcloud Passwords app. |
| **Search** | One search box for files, contacts, events, tasks and mail. |
| **Notifications** | A bell for shares and calendar reminders, also sent to the phone apps and optionally by email. |

Office files stay real office files: they open in Word, Excel, PowerPoint
or LibreOffice as usual. A file with features the editor can't keep (charts,
macros, tracked changes, …) opens read-only with a button to make an
editable copy, so nothing is ever lost.

**Security built in:** two-factor login (authenticator app), passkeys,
per-device app passwords, brute-force protection, storage quotas, automatic
HTTPS certificates and scheduled backups.

---

## Install

You need one file: the `talanor` program.

### The quick way: the installer

On Linux (with systemd), one line downloads the latest release for your
machine, checks its checksum, installs it to `/usr/local/bin`, asks for
your domain name and how to do HTTPS (Let's Encrypt, your own reverse proxy,
or none), and sets up a `talanor` service with its data in
`/var/lib/talanor`:

```sh
curl -fsSL https://<website>/install.sh | bash
```

Run the same line again to update. Without questions:
`… | bash -s -- --domain cloud.example.com --https acme --yes`
(`--help` lists all options). On macOS and FreeBSD it installs only the
program. The script is [`site/install.sh`](site/install.sh); releases are
built by `.github/workflows/release.yml` when a `v*` tag is pushed.

### Option A: build it yourself

You need [Go](https://go.dev/dl/) 1.27 or newer. Nothing else.

```sh
git clone <repository-url> talanor
cd talanor
go build -o talanor .
```

That's it — `./talanor` is the whole server.

### Option B: build for another machine

To build for a Raspberry Pi, a Windows PC, a Mac and so on, run:

```sh
./build.sh              # builds for the common platforms into dist/
./build.sh arm64        # only one platform (e.g. Raspberry Pi 4/5 with a 64-bit OS)
./build.sh --list       # show all platforms
```

Copy the matching file from `dist/` to the target machine.

### Optional extras

- **ffmpeg** — install it (`apt install ffmpeg`) if you want thumbnails for
  videos and HEIC photos (iPhone pictures). Everything else works without it.

---

## First start

```sh
./talanor serve -listen :8080 -data ./data
```

1. Open **http://localhost:8080** (or `http://<your-server-ip>:8080`) in a
   browser.
2. Create the first account. **This account becomes the administrator.**
3. Open **Administration** (the gear icon in the app bar) and set the
   **Server address** under *General*, e.g. `https://cloud.example.com`.

All your data goes into the `data` folder. You can choose any folder with
`-data`.

> **Tip:** The mobile apps need HTTPS. For a quick test on your own network
> plain HTTP is fine in the browser; to use the phone apps, continue with
> the next step.

---

## Put it on the internet (HTTPS)

Pick **one** of these three ways.

### 1. Let Talanor get its own certificate (easiest)

If the machine is reachable from the internet on ports 80 and 443, and your
domain (e.g. `cloud.example.com`) points to it:

```sh
./talanor serve -listen :443 -http :80 -acme -data ./data
```

Talanor gets a free certificate from Let's Encrypt and renews it
automatically. Status is shown in **Administration → Certificates**.

To use ports below 1024 without running as root:
`sudo setcap cap_net_bind_service=+ep ./talanor`

### 2. Behind a reverse proxy (Caddy, nginx, …)

Keep Talanor on port 8080 and let your proxy handle HTTPS. A complete
`Caddyfile`:

```
cloud.example.com {
    request_body {
        max_size 10GB
    }
    reverse_proxy 127.0.0.1:8080
}
```

With nginx, also send the client address
(`proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`), otherwise
every visitor looks like the proxy to the login protection. No WebSocket
setup is needed.

### 3. Your own certificate files

```sh
./talanor serve -listen :443 -tls-cert cert.pem -tls-key key.pem -data ./data
```

---

## Run it as a service

So Talanor starts automatically after a reboot (Linux with systemd):

```sh
sudo useradd --system --home /var/lib/talanor --create-home talanor
sudo cp talanor /usr/local/bin/
```

Create `/etc/systemd/system/talanor.service`:

```ini
[Unit]
Description=Talanor
After=network-online.target
Wants=network-online.target

[Service]
User=talanor
ExecStart=/usr/local/bin/talanor serve -listen :8080 -data /var/lib/talanor
Restart=on-failure
# Needed only for -listen :443 / -http :80 (option 1 above):
# AmbientCapabilities=CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
```

Then:

```sh
sudo systemctl enable --now talanor
journalctl -u talanor -f      # watch the log
```

---

## Configure

**Everything is configured in the browser** under **Administration** (only
visible to administrators). There are no config files to edit.

| Page | What you set there |
|---|---|
| **Overview** | A checklist of what's still missing, plus a live system monitor (CPU, memory, disk, network). |
| **Users** | Create accounts (with a password or an invitation link), set storage quotas, reset passwords, turn off 2FA for someone who lost their phone, make administrators. |
| **Groups** | Manage groups. Members of the group `admin` are administrators. |
| **General** | Workspace name, **server address**, trusted reverse proxies, free disk space to keep. |
| **Outgoing email** | An SMTP server (e.g. smtp2go, your email provider) for password resets, notifications and invitations. Has a "send test email" button. |
| **Files** | How long to keep deleted files (default 30 days) and old versions (default 365 days). |
| **Backup** | Backup folder, how often, how many to keep. |
| **Certificates** | Let's Encrypt status and options. |
| **Mail** | Your mail domain, aliases (e.g. `info@` → you), DNS check. |
| **Chat** | Port and public address for voice/video huddles. |
| **Apps** | Switch apps on or off. |

Some settings take effect only after a restart; the page then shows a
**Restart now** button.

### Mail

Receiving email for your own domain needs a few things outside Talanor: DNS
records, a way for other mail servers to reach you on port 25, and an
outgoing relay. The [step-by-step mail guide](docs/reference.md#going-live)
walks through a setup that works even with Talanor at home behind a normal
internet connection (a small VPS forwards the mail). Check your setup at any
time with:

```sh
./talanor mail check -probe
```

### Chat huddles (voice and video)

Huddles use **one port, UDP 7882**. Open or forward it to the server. If the
server is behind a router (NAT), enter your public IP address in
**Administration → Chat**.

---

## Connect your phone and computer

| What | App | How |
|---|---|---|
| Files, photo upload | **Nextcloud** app (Android, iOS, desktop) | Enter your server address, then log in in the browser window that opens. |
| Notes | **Nextcloud Notes** (Android, iOS) | Log in with your server address. |
| Calendars, contacts, tasks — Android | **DAVx⁵** | "Login with URL and user name", URL: `https://cloud.example.com/remote.php/dav` |
| Calendars, contacts — iPhone, Mac | Built in (Settings → Calendar / Contacts → Accounts → Add **CalDAV** / **CardDAV**) | Server: `cloud.example.com` |
| Passwords | **Bitwarden** apps and browser extensions | Choose "self-hosted", URL: `https://cloud.example.com/bitwarden` (enable it first under **Passwords** in the web interface) |
| Mail | Thunderbird, Apple Mail, phone mail apps | Mail → "Use in other mail apps" shows all settings. |
| Chat | Any browser | Open Chat and "install" it to the home screen to get push notifications. |

> **Using two-factor login?** Then apps that ask for a user name and
> password (DAVx⁵, iPhone accounts, mail programs) need an **app password**.
> Create one on your account page.

---

## Backups and updates

### Backups

Set a backup folder (e.g. a USB disk) in **Administration → Backup** and
Talanor makes backups on its own. Unchanged files are not copied again, so
frequent backups take little space. You can also run one by hand:

```sh
./talanor backup                                    # into the configured folder
./talanor backup -to /mnt/usb/talanor                # somewhere else
./talanor backup verify /mnt/usb/talanor/talanor-20260101-030000
```

To restore, stop the server and restore into a new, empty folder:

```sh
./talanor restore -from /mnt/usb/talanor/talanor-20260101-030000 -data ./data-restored
./talanor serve -listen :8080 -data ./data-restored
```

### Updating

1. Build or download the new `talanor` binary.
2. Replace the old file and restart (`sudo systemctl restart talanor`).

The database is upgraded automatically on start. Making a backup first is
always a good idea.

---

## Command line

Everything is available in the browser; the command line is handy for
scripts and emergencies. All commands accept `-data <folder>`.

```sh
./talanor user add -email alice@example.com alice   # new user (asks for a password)
./talanor user list
./talanor user quota alice 10737418240              # 10 GB quota
./talanor user reset-link alice                     # link to set a new password
./talanor user 2fa-off alice                        # lost the phone with the authenticator
./talanor user admin alice                          # make an administrator (-off to undo)
./talanor user del -purge alice                     # delete user and their files

./talanor module list                               # list apps
./talanor module disable notes                      # switch an app off (at next start)

./talanor mail alias add postmaster alice           # mail alias

./talanor version
```

Run `./talanor` without arguments to see all commands.

---

## Moving from Nextcloud

Calendars and contacts can be moved over so your phones keep syncing without
losing anything:

```sh
# on the Nextcloud server:
sudo -u www-data php scripts/nextcloud-dav-export.php /var/www/nextcloud > nextcloud-dav.json

# on the Talanor server (create the users first):
./talanor import-nextcloud -dry-run nextcloud-dav.json   # preview
./talanor import-nextcloud nextcloud-dav.json
```

**Important:** turn off calendar/contact sync on your phones until the
import is done. Details in the
[reference](docs/reference.md#moving-calendars-and-contacts-from-nextcloud).

Files can simply be copied into `data/users/<name>/files/`; Talanor picks
them up automatically.

---

## Where your data lives

Everything is inside the data folder (`-data`, default `./data`):

| Path | Contents |
|---|---|
| `talanor.db` | The database: users, settings, calendars, contacts, chat, … |
| `users/<name>/files/` | Each user's files, as normal files |
| `users/<name>/Notes/` | Notes as Markdown files (also visible in Files) |
| `users/<name>/trash/`, `versions/` | Deleted files and older versions |
| `users/<name>/mail/` | Email messages |

Files you add or change directly on disk are noticed automatically.

---

## For developers

```sh
go test ./...                          # all tests
go tool govulncheck ./...              # check for known vulnerabilities
go -C tools/jsbuild run . build        # rebuild the JavaScript bundles after changing web/
```

No Node.js is needed: JavaScript is bundled by a Go tool, and JavaScript
tests run with [Deno](https://deno.com) (`cd web && deno test --no-check --allow-env`).

- [`AGENTS.md`](AGENTS.md) — architecture and code overview
- [`docs/reference.md`](docs/reference.md) — detailed reference: how login
  and sharing work, supported APIs, Tasks/Chat/Mail/Bitwarden in depth,
  security details and limitations
