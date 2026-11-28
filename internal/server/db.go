package server

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS config (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
  id            INTEGER PRIMARY KEY,
  username      TEXT NOT NULL UNIQUE COLLATE NOCASE,
  display_name  TEXT NOT NULL DEFAULT '',
  email         TEXT NOT NULL DEFAULT '',
  password_hash TEXT NOT NULL,
  quota         INTEGER NOT NULL DEFAULT -3,
  created       INTEGER NOT NULL
);

-- Groups of users. Members of the group "admin" are administrators.
CREATE TABLE IF NOT EXISTS user_groups (
  id           INTEGER PRIMARY KEY,
  name         TEXT NOT NULL UNIQUE COLLATE NOCASE,
  display_name TEXT NOT NULL DEFAULT '',
  created      INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS user_group_members (
  group_id INTEGER NOT NULL REFERENCES user_groups(id) ON DELETE CASCADE,
  user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  PRIMARY KEY (group_id, user_id)
);
CREATE INDEX IF NOT EXISTS user_group_members_user ON user_group_members(user_id);

CREATE TABLE IF NOT EXISTS user_settings (
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  key     TEXT NOT NULL,
  value   TEXT NOT NULL,
  PRIMARY KEY (user_id, key)
);

CREATE TABLE IF NOT EXISTS app_passwords (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  token_hash TEXT NOT NULL UNIQUE,
  name       TEXT NOT NULL DEFAULT '',
  created    INTEGER NOT NULL,
  last_used  INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS login_flows (
  poll_token   TEXT PRIMARY KEY,
  login_token  TEXT NOT NULL UNIQUE,
  client_name  TEXT NOT NULL DEFAULT '',
  created      INTEGER NOT NULL,
  login_name   TEXT,
  app_password TEXT,
  server       TEXT
);

-- Metadata cache for the files stored on disk. AUTOINCREMENT keeps file ids
-- from ever being reused, which the mobile clients rely on.
CREATE TABLE IF NOT EXISTS files (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  path     TEXT NOT NULL,
  parent   TEXT NOT NULL,
  name     TEXT NOT NULL,
  is_dir   INTEGER NOT NULL,
  size     INTEGER NOT NULL DEFAULT 0,
  mtime    INTEGER NOT NULL DEFAULT 0,
  etag     TEXT NOT NULL,
  mimetype TEXT NOT NULL,
  favorite INTEGER NOT NULL DEFAULT 0,
  UNIQUE (user_id, path)
);
CREATE INDEX IF NOT EXISTS files_parent ON files(user_id, parent);
CREATE INDEX IF NOT EXISTS files_parent_mtime ON files(user_id, parent, mtime);
CREATE INDEX IF NOT EXISTS files_favorite ON files(user_id, favorite);

-- Deleted files and folders, kept in data/users/<name>/trash/<id> until they
-- are restored, purged or expire. location is the original parent folder.
CREATE TABLE IF NOT EXISTS trash (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name       TEXT NOT NULL,
  location   TEXT NOT NULL,
  is_dir     INTEGER NOT NULL,
  size       INTEGER NOT NULL,
  mtime      INTEGER NOT NULL,
  mimetype   TEXT NOT NULL,
  deleted    INTEGER NOT NULL,
  deleted_by INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS trash_user ON trash(user_id, deleted);
-- The file rows of a trashed item (rel '' is the item itself), so that a
-- restore brings back the same file ids and with them the versions.
CREATE TABLE IF NOT EXISTS trash_files (
  trash_id    INTEGER NOT NULL REFERENCES trash(id) ON DELETE CASCADE,
  rel         TEXT NOT NULL,
  file_id     INTEGER NOT NULL,
  is_dir      INTEGER NOT NULL,
  size        INTEGER NOT NULL,
  mtime       INTEGER NOT NULL,
  ctime       INTEGER NOT NULL,
  upload_time INTEGER NOT NULL,
  checksum    TEXT NOT NULL,
  PRIMARY KEY (trash_id, rel)
);
CREATE INDEX IF NOT EXISTS trash_files_file ON trash_files(file_id);
-- Earlier contents of files, in data/users/<name>/versions/<file id>/<id>.
-- file_id has no foreign key: versions stay while the file is in the trash.
CREATE TABLE IF NOT EXISTS file_versions (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  file_id INTEGER NOT NULL,
  mtime   INTEGER NOT NULL,
  size    INTEGER NOT NULL,
  created INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS file_versions_file ON file_versions(file_id, mtime);
CREATE INDEX IF NOT EXISTS file_versions_user ON file_versions(user_id, mtime);

-- Calendars (kind='cal') and address books (kind='card').
CREATE TABLE IF NOT EXISTS collections (
  id           INTEGER PRIMARY KEY,
  user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind         TEXT NOT NULL,
  uri          TEXT NOT NULL,
  displayname  TEXT NOT NULL DEFAULT '',
  description  TEXT NOT NULL DEFAULT '',
  color        TEXT NOT NULL DEFAULT '',
  components   TEXT NOT NULL DEFAULT '',
  sort_order   INTEGER NOT NULL DEFAULT 0,
  timezone     TEXT NOT NULL DEFAULT '',
  synctoken    INTEGER NOT NULL DEFAULT 1,
  UNIQUE (user_id, kind, uri)
);

CREATE TABLE IF NOT EXISTS objects (
  id             INTEGER PRIMARY KEY,
  collection_id  INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
  uri            TEXT NOT NULL,
  data           TEXT NOT NULL,
  etag           TEXT NOT NULL,
  size           INTEGER NOT NULL,
  lastmodified   INTEGER NOT NULL,
  componenttype  TEXT NOT NULL DEFAULT '',
  uid            TEXT NOT NULL DEFAULT '',
  firstoccurence INTEGER NOT NULL DEFAULT 0,
  lastoccurence  INTEGER NOT NULL DEFAULT 0,
  UNIQUE (collection_id, uri)
);

-- Calendars shared with other users. uri is the name of the calendar in the
-- recipient's calendar home; displayname / color / sort_order are the
-- recipient's own settings (empty = the owner's).
CREATE TABLE IF NOT EXISTS collection_shares (
  id            INTEGER PRIMARY KEY,
  collection_id INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
  sharee_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  uri           TEXT NOT NULL,
  access        INTEGER NOT NULL DEFAULT 1,
  displayname   TEXT NOT NULL DEFAULT '',
  color         TEXT NOT NULL DEFAULT '',
  sort_order    INTEGER NOT NULL DEFAULT 0,
  created       INTEGER NOT NULL,
  UNIQUE (collection_id, sharee_id),
  UNIQUE (sharee_id, uri)
);

CREATE TABLE IF NOT EXISTS changes (
  id            INTEGER PRIMARY KEY,
  collection_id INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
  uri           TEXT NOT NULL,
  synctoken     INTEGER NOT NULL,
  operation     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS changes_token ON changes(collection_id, synctoken);

-- Favorites are per viewer, so a recipient can favorite a shared file.
CREATE TABLE IF NOT EXISTS favorites (
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  file_id INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  PRIMARY KEY (user_id, file_id)
);
CREATE INDEX IF NOT EXISTS favorites_file ON favorites(file_id);

-- share_type: 0 = user share, 3 = public link.
CREATE TABLE IF NOT EXISTS shares (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  share_type    INTEGER NOT NULL,
  owner_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  file_id       INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  share_with    INTEGER REFERENCES users(id) ON DELETE CASCADE,
  file_target   TEXT NOT NULL DEFAULT '',
  permissions   INTEGER NOT NULL,
  token         TEXT UNIQUE,
  password_hash TEXT NOT NULL DEFAULT '',
  expiration    INTEGER NOT NULL DEFAULT 0,
  note          TEXT NOT NULL DEFAULT '',
  label         TEXT NOT NULL DEFAULT '',
  hide_download INTEGER NOT NULL DEFAULT 0,
  attributes    TEXT NOT NULL DEFAULT '',
  stime         INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS shares_file ON shares(file_id);
CREATE INDEX IF NOT EXISTS shares_with ON shares(share_with);
CREATE INDEX IF NOT EXISTS shares_owner ON shares(owner_id);

-- Photo albums (Nextcloud Photos API): albums reference existing files.
CREATE TABLE IF NOT EXISTS albums (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name     TEXT NOT NULL,
  location TEXT NOT NULL DEFAULT '',
  created  INTEGER NOT NULL,
  UNIQUE (user_id, name)
);
CREATE TABLE IF NOT EXISTS album_files (
  album_id INTEGER NOT NULL REFERENCES albums(id) ON DELETE CASCADE,
  file_id  INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  added    INTEGER NOT NULL,
  PRIMARY KEY (album_id, file_id)
);
CREATE INDEX IF NOT EXISTS album_files_file ON album_files(file_id);
-- type 0 = user (user_id set), 3 = public link (token set)
CREATE TABLE IF NOT EXISTS album_collaborators (
  id       INTEGER PRIMARY KEY,
  album_id INTEGER NOT NULL REFERENCES albums(id) ON DELETE CASCADE,
  type     INTEGER NOT NULL,
  user_id  INTEGER REFERENCES users(id) ON DELETE CASCADE,
  token    TEXT UNIQUE,
  label    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS album_collaborators_album ON album_collaborators(album_id);

-- Nextcloud Passwords app: end-to-end encryption setup (created by the web UI).
CREATE TABLE IF NOT EXISTS pw_challenge (
  user_id  INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  salts    TEXT NOT NULL,   -- JSON array with the 3 PWDv1 salts (hex)
  verifier TEXT NOT NULL,   -- sha256 of the solved challenge
  keychain TEXT NOT NULL,   -- CSEv1r1 keychain, encrypted with the master password (hex)
  created  INTEGER NOT NULL
);
-- Passwords, folders and tags. The fields are stored as the client sends
-- them (encrypted on the device when end-to-end encryption is on).
CREATE TABLE IF NOT EXISTS pw_objects (
  id       TEXT PRIMARY KEY,
  user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  type     TEXT NOT NULL,
  revision TEXT NOT NULL,
  data     TEXT NOT NULL,
  trashed  INTEGER NOT NULL DEFAULT 0,
  created  INTEGER NOT NULL,
  updated  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS pw_objects_user ON pw_objects(user_id, type);
-- Password reset links (by email or from the admin CLI).
CREATE TABLE IF NOT EXISTS password_resets (
  token_hash TEXT PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created    INTEGER NOT NULL,
  expires    INTEGER NOT NULL
);
-- Browser sessions for the web interface.
-- Files attached to cards of a task board (collection).
CREATE TABLE IF NOT EXISTS task_attachments (
  collection_id INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
  file_id       INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  PRIMARY KEY (collection_id, file_id)
);
-- Comments on cards of a task board, by card UID (newest first in the app).
CREATE TABLE IF NOT EXISTS task_comments (
  id            INTEGER PRIMARY KEY,
  collection_id INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
  card_uid      TEXT NOT NULL,
  user_id       INTEGER REFERENCES users(id) ON DELETE SET NULL,
  author        TEXT NOT NULL,
  author_name   TEXT NOT NULL,
  body          TEXT NOT NULL,
  created       INTEGER NOT NULL,
  edited        INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS task_comments_card ON task_comments(collection_id, card_uid, created);
CREATE TABLE IF NOT EXISTS web_sessions (
  token_hash TEXT PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  csrf       TEXT NOT NULL,
  expires    INTEGER NOT NULL
);

-- Short-lived unauthenticated download links (used by the Android media player).
CREATE TABLE IF NOT EXISTS direct_links (
  token   TEXT PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  file_id INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  expires INTEGER NOT NULL
);

-- Bitwarden-compatible password vault (separate from the Nextcloud
-- Passwords tables above). Everything secret is encrypted by the clients.
CREATE TABLE IF NOT EXISTS bw_users (
  user_id         INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  uuid            TEXT NOT NULL UNIQUE,
  email           TEXT NOT NULL UNIQUE, -- login name and KDF salt; never changes
  master_hash     TEXT NOT NULL,        -- bcrypt of the client's master password hash
  hint            TEXT NOT NULL DEFAULT '',
  kdf             INTEGER NOT NULL,
  kdf_iterations  INTEGER NOT NULL,
  kdf_memory      INTEGER,
  kdf_parallelism INTEGER,
  akey            TEXT NOT NULL,        -- user key wrapped with the master key
  key_id          TEXT NOT NULL DEFAULT '',
  account_keys    TEXT NOT NULL DEFAULT '{}', -- JSON: key pairs as sent by the client
  security_stamp  TEXT NOT NULL,
  revision        INTEGER NOT NULL,     -- unix ms of the last vault change
  created         INTEGER NOT NULL
);
-- Open registration windows ("Enable Bitwarden" on the Passwords page).
CREATE TABLE IF NOT EXISTS bw_signup (
  user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  email   TEXT NOT NULL,
  expires INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS bw_devices (
  user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  identifier   TEXT NOT NULL,
  type         INTEGER NOT NULL,
  name         TEXT NOT NULL,
  refresh_hash TEXT NOT NULL UNIQUE,
  created      INTEGER NOT NULL,
  last_seen    INTEGER NOT NULL,
  PRIMARY KEY (user_id, identifier)
);
CREATE TABLE IF NOT EXISTS bw_folders (
  id       TEXT PRIMARY KEY,
  user_id  INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name     TEXT NOT NULL,
  revision INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS bw_folders_user ON bw_folders(user_id);
CREATE TABLE IF NOT EXISTS bw_ciphers (
  id        TEXT PRIMARY KEY,
  user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  folder_id TEXT,
  type      INTEGER NOT NULL,
  data      TEXT NOT NULL,              -- JSON with the encrypted fields
  favorite  INTEGER NOT NULL DEFAULT 0,
  reprompt  INTEGER NOT NULL DEFAULT 0,
  created   INTEGER NOT NULL,
  revision  INTEGER NOT NULL,
  deleted   INTEGER                     -- unix ms when moved to the trash
);
CREATE INDEX IF NOT EXISTS bw_ciphers_user ON bw_ciphers(user_id);

-- Two-factor authentication (TOTP). enabled=0 while the setup is not
-- confirmed yet. last_step stops a code from being used twice.
CREATE TABLE IF NOT EXISTS totp (
  user_id   INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  secret    TEXT NOT NULL,
  enabled   INTEGER NOT NULL DEFAULT 0,
  last_step INTEGER NOT NULL DEFAULT 0,
  created   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS totp_backup (
  user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  code_hash TEXT NOT NULL,
  PRIMARY KEY (user_id, code_hash)
);
`

// addColumns adds the missing columns (given as SQL definitions) to table.
func addColumns(db *sql.DB, table string, defs ...string) error {
	cols := map[string]bool{}
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var (
			cid, notnull, pk int
			name, typ        string
			def              sql.NullString
		)
		rows.Scan(&cid, &name, &typ, &notnull, &def, &pk)
		cols[name] = true
	}
	rows.Close()
	for _, c := range defs {
		if name := c[:strings.IndexByte(c, ' ')]; !cols[name] {
			if _, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + c); err != nil {
				return err
			}
		}
	}
	return nil
}

// migrations run after the schema; each must be idempotent.
func migrate(db *sql.DB) error {
	if err := addColumns(db, "login_flows", "client_ip TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := addColumns(db, "users", "limited INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// added_by: the album member who added the file (0 = the owner).
	if err := addColumns(db, "album_files", "added_by INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := db.Exec(photosSchema); err != nil {
		return err
	}
	if _, err := db.Exec(notifySchema); err != nil {
		return err
	}
	if _, err := db.Exec(fulltextSchema); err != nil {
		return err
	}
	if _, err := db.Exec(passkeysSchema); err != nil {
		return err
	}
	cols := map[string]bool{}
	rows, err := db.Query(`PRAGMA table_info(files)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var (
			cid, notnull, pk int
			name, typ        string
			def              sql.NullString
		)
		rows.Scan(&cid, &name, &typ, &notnull, &def, &pk)
		cols[name] = true
	}
	rows.Close()
	for _, c := range []string{
		"ctime INTEGER NOT NULL DEFAULT 0",
		"upload_time INTEGER NOT NULL DEFAULT 0",
		"checksum TEXT NOT NULL DEFAULT ''",
	} {
		if name := c[:strings.IndexByte(c, ' ')]; !cols[name] {
			if _, err := db.Exec(`ALTER TABLE files ADD COLUMN ` + c); err != nil {
				return err
			}
		}
	}
	// Favorites used to be a column on files.
	if _, err := db.Exec(`INSERT OR IGNORE INTO favorites(user_id, file_id) SELECT user_id, id FROM files WHERE favorite=1`); err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE files SET favorite=0 WHERE favorite=1`)
	return err
}

// dbFile is the database in the data folder. Servers from before the
// rename to Talanor called it legacyDBFile; openDB renames it once.
const (
	dbFile       = "talanor.db"
	legacyDBFile = "gonext.db"
)

// adoptLegacyDB renames gonext.db (and its WAL files) to talanor.db when
// only the old one exists. The WAL files go first and the database last,
// so an interrupted run is finished by the next start without splitting
// the database from its log.
func adoptLegacyDB(dataDir string) error {
	if _, err := os.Stat(filepath.Join(dataDir, dbFile)); err == nil {
		return nil
	}
	old := filepath.Join(dataDir, legacyDBFile)
	if _, err := os.Stat(old); err != nil {
		return nil
	}
	for _, suffix := range []string{"-wal", "-shm", ""} {
		err := os.Rename(old+suffix, filepath.Join(dataDir, dbFile+suffix))
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("renaming %s to %s: %w", legacyDBFile+suffix, dbFile+suffix, err)
		}
	}
	return nil
}

func openDB(dataDir string) (*sql.DB, error) {
	if err := adoptLegacyDB(dataDir); err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.Join(dataDir, dbFile) +
		"?_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("creating schema: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrating database: %w", err)
	}
	// The database holds password hashes and tokens: keep it private.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Chmod(filepath.Join(dataDir, dbFile+suffix), 0o600)
	}
	return db, nil
}

func (s *Server) configValue(key string, gen func() string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM config WHERE key=?`, key).Scan(&v)
	if err == nil {
		return v, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	v = gen()
	_, err = s.db.Exec(`INSERT INTO config(key, value) VALUES(?, ?)`, key, v)
	return v, err
}

func (s *Server) userSetting(uid int64, key, def string) string {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM user_settings WHERE user_id=? AND key=?`, uid, key).Scan(&v); err != nil {
		return def
	}
	return v
}

func (s *Server) setUserSetting(uid int64, key, value string) error {
	_, err := s.db.Exec(`INSERT INTO user_settings(user_id, key, value) VALUES(?,?,?)
		ON CONFLICT(user_id, key) DO UPDATE SET value=excluded.value`, uid, key, value)
	return err
}

// --- small random / hashing helpers ---

const alnum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func randString(n int, alphabet string) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func randHex(nbytes int) string {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func md5Hex(b []byte) string {
	h := md5.Sum(b)
	return hex.EncodeToString(h[:])
}
