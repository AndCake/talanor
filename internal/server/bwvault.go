package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Authenticated part of the Bitwarden API (/bitwarden/api/…): sync,
// ciphers (vault items), folders, account and device settings.

// bwCipherKeys are the cipher fields stored as sent by the client. All of
// them are encrypted strings or objects made of encrypted strings.
var bwCipherKeys = []string{"key", "name", "notes", "fields", "passwordHistory", "login", "secureNote", "card",
	"identity", "sshKey", "bankAccount", "driversLicense", "passport", "data"}

var bwTypeKeys = map[int]string{1: "login", 2: "secureNote", 3: "card", 4: "identity", 5: "sshKey",
	6: "bankAccount", 7: "driversLicense", 8: "passport"}

type bwCipher struct {
	ID       string
	FolderID sql.NullString
	Type     int
	Data     string
	Favorite bool
	Reprompt int
	Created  int64
	Revision int64
	Deleted  sql.NullInt64
}

const bwCipherCols = `id, folder_id, type, data, favorite, reprompt, created, revision, deleted`

func scanBWCipher(row interface{ Scan(...any) error }) (*bwCipher, error) {
	c := &bwCipher{}
	err := row.Scan(&c.ID, &c.FolderID, &c.Type, &c.Data, &c.Favorite, &c.Reprompt, &c.Created, &c.Revision, &c.Deleted)
	return c, err
}

func (c *bwCipher) json() map[string]any {
	var deleted any
	if c.Deleted.Valid {
		deleted = bwDate(c.Deleted.Int64)
	}
	var folder any
	if c.FolderID.Valid {
		folder = c.FolderID.String
	}
	out := map[string]any{
		"object": "cipherDetails", "id": c.ID, "type": c.Type, "organizationId": nil, "folderId": folder,
		"favorite": c.Favorite, "reprompt": c.Reprompt, "edit": true, "viewPassword": true,
		"permissions": map[string]any{"delete": true, "restore": true}, "organizationUseTotp": true,
		"collectionIds": []any{}, "attachments": nil, "creationDate": bwDate(c.Created),
		"revisionDate": bwDate(c.Revision), "deletedDate": deleted, "archivedDate": nil,
		"key": nil, "name": nil, "notes": nil, "fields": nil, "passwordHistory": nil,
	}
	for _, k := range bwTypeKeys {
		out[k] = nil
	}
	var data map[string]any
	json.Unmarshal([]byte(c.Data), &data)
	for k, v := range data {
		out[k] = v
	}
	if login, ok := out["login"].(map[string]any); ok && c.Type == 1 {
		login["uri"] = nil
		if uris, ok := login["uris"].([]any); ok && len(uris) > 0 {
			if u, ok := uris[0].(map[string]any); ok {
				login["uri"] = u["uri"]
			}
		}
	}
	if c.Type == 2 {
		if note, ok := out["secureNote"].(map[string]any); !ok || note["type"] == nil {
			out["secureNote"] = map[string]any{"type": 0}
		}
	}
	return out
}

func (s *Server) bwCiphers(uid int64) ([]*bwCipher, error) {
	rows, err := s.db.Query(`SELECT `+bwCipherCols+` FROM bw_ciphers WHERE user_id=? ORDER BY created`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*bwCipher
	for rows.Next() {
		c, err := scanBWCipher(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Server) bwCipher(uid int64, id string) (*bwCipher, error) {
	return scanBWCipher(s.db.QueryRow(`SELECT `+bwCipherCols+` FROM bw_ciphers WHERE user_id=? AND id=?`, uid, id))
}

func (s *Server) bwFolderExists(uid int64, id string) bool {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM bw_folders WHERE user_id=? AND id=?`, uid, id).Scan(&n)
	return n > 0
}

// cipherFromInput validates a cipher request and fills c (keeping its id
// and creation date).
func (s *Server) cipherFromInput(uid int64, in jmap, c *bwCipher) error {
	in = lcFirstKeys(map[string]any(in)).(map[string]any)
	if in.str("organizationId") != "" {
		return errors.New("Organizations are not supported by this server.")
	}
	t, _ := in.num("type")
	typeKey, ok := bwTypeKeys[int(t)]
	if !ok {
		return errors.New("Invalid type.")
	}
	blob := in.str("data") != ""
	if !blob && strings.TrimSpace(in.str("name")) == "" {
		return errors.New("The Name field is required.")
	}
	if !blob && in.get(typeKey) == nil {
		return errors.New("Data missing.")
	}
	folder := in.str("folderId")
	if folder != "" && !s.bwFolderExists(uid, folder) {
		return errors.New("Invalid folder.")
	}
	data := map[string]any{}
	for _, k := range bwCipherKeys {
		if v := in.get(k); v != nil {
			data[k] = v
		}
	}
	if login, ok := data["login"].(map[string]any); ok {
		delete(login, "uri") // derived from uris when rendering
	}
	b, _ := json.Marshal(data)
	c.Type, c.Data = int(t), string(b)
	c.FolderID = sql.NullString{String: folder, Valid: folder != ""}
	c.Favorite = in.boolean("favorite")
	r, _ := in.num("reprompt")
	c.Reprompt = 0
	if r == 1 {
		c.Reprompt = 1
	}
	return nil
}

func (s *Server) bwSaveCipher(uid int64, c *bwCipher, isNew bool) error {
	c.Revision = nowMS()
	var err error
	if isNew {
		c.ID, c.Created = newUUID(), c.Revision
		_, err = s.db.Exec(`INSERT INTO bw_ciphers(id, user_id, folder_id, type, data, favorite, reprompt, created, revision) VALUES(?,?,?,?,?,?,?,?,?)`,
			c.ID, uid, c.FolderID, c.Type, c.Data, c.Favorite, c.Reprompt, c.Created, c.Revision)
	} else {
		_, err = s.db.Exec(`UPDATE bw_ciphers SET folder_id=?, type=?, data=?, favorite=?, reprompt=?, revision=? WHERE user_id=? AND id=?`,
			c.FolderID, c.Type, c.Data, c.Favorite, c.Reprompt, c.Revision, uid, c.ID)
	}
	if err == nil {
		s.bwTouch(uid)
	}
	return err
}

type bwFolder struct {
	ID, Name string
	Revision int64
}

func (f bwFolder) json() map[string]any {
	return map[string]any{"id": f.ID, "name": f.Name, "revisionDate": bwDate(f.Revision), "object": "folder"}
}

func (s *Server) bwFolders(uid int64) ([]bwFolder, error) {
	rows, err := s.db.Query(`SELECT id, name, revision FROM bw_folders WHERE user_id=? ORDER BY revision`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []bwFolder
	for rows.Next() {
		var f bwFolder
		if err := rows.Scan(&f.ID, &f.Name, &f.Revision); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Server) bwProfile(u *bwUser) map[string]any {
	name := ""
	if gu, err := s.userByID(u.UserID); err == nil {
		name = gu.DisplayName
	}
	return map[string]any{
		"_status": 0, "accountKeys": u.accountKeysJSON(), "id": u.UUID, "name": name, "email": u.Email,
		"emailVerified": true, "premium": true, "premiumFromOrganization": false, "culture": "en-US",
		"twoFactorEnabled": false, "key": u.AKey, "privateKey": nullStr(u.AccountKeys.PrivateKey),
		"securityStamp": u.SecurityStamp, "organizations": []any{}, "organizationsNew": []any{},
		"providers": []any{}, "providerOrganizations": []any{}, "forcePasswordReset": false,
		"avatarColor": nil, "usesKeyConnector": false, "creationDate": bwDate(u.Created), "object": "profile",
	}
}

func (s *Server) bwSync(w http.ResponseWriter, r *http.Request, u *bwUser) {
	ciphers, err := s.bwCiphers(u.UserID)
	if err != nil {
		bwErr(w, 500, "Internal error.")
		return
	}
	folders, err := s.bwFolders(u.UserID)
	if err != nil {
		bwErr(w, 500, "Internal error.")
		return
	}
	cj := make([]any, 0, len(ciphers))
	for _, c := range ciphers {
		cj = append(cj, c.json())
	}
	fj := make([]any, 0, len(folders))
	for _, f := range folders {
		fj = append(fj, f.json())
	}
	var domains any
	if !strings.EqualFold(r.URL.Query().Get("excludeDomains"), "true") {
		domains = bwDomains()
	}
	mem, par := u.kdfFields()
	dec := map[string]any{"masterPasswordUnlock": map[string]any{
		"kdf":                       map[string]any{"kdfType": u.Kdf, "iterations": u.KdfIterations, "memory": mem, "parallelism": par},
		"masterKeyEncryptedUserKey": u.AKey,
		"masterKeyWrappedUserKey":   u.AKey,
		"salt":                      u.Email,
		"containedKeyId":            nullStr(u.KeyID),
	}}
	if u.KeyID != "" {
		dec["userKeyId"] = u.KeyID
	}
	writeJSON(w, 200, map[string]any{
		"profile": s.bwProfile(u), "folders": fj, "collections": []any{}, "policies": []any{},
		"policiesNew": []any{}, "ciphers": cj, "domains": domains, "sends": []any{},
		"userDecryption": dec, "object": "sync",
	})
}

func bwDomains() map[string]any {
	return map[string]any{"equivalentDomains": []any{}, "globalEquivalentDomains": []any{}, "object": "domains"}
}

func (s *Server) bwAPI(w http.ResponseWriter, r *http.Request, p string) {
	a := s.bwAuthenticate(r)
	if a == nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		bwErr(w, http.StatusUnauthorized, "Unauthorized.")
		return
	}
	u, uid := a.u, a.u.UserID
	parts := strings.Split(strings.Trim(p, "/"), "/")
	m := r.Method
	limit := int64(bwMaxBody)
	if p == "/ciphers/import" {
		limit = bwMaxImportBody
	}
	var in jmap
	if m == http.MethodPost || m == http.MethodPut || m == http.MethodDelete {
		var err error
		if in, err = readBWJSON(r, limit); err != nil {
			bwErr(w, 400, err.Error())
			return
		}
	}
	ok := func() { w.WriteHeader(http.StatusOK) }
	switch {
	case p == "/sync" && m == "GET":
		s.bwSync(w, r, u)

	// --- account ---
	case p == "/accounts/profile" && m == "GET",
		p == "/accounts/profile" && (m == "PUT" || m == "POST"): // the name comes from talanor
		writeJSON(w, 200, s.bwProfile(u))
	case p == "/accounts/revision-date" && m == "GET":
		writeJSON(w, 200, u.Revision)
	case p == "/accounts/keys" && m == "GET":
		writeJSON(w, 200, map[string]any{"privateKey": nullStr(u.AccountKeys.PrivateKey), "publicKey": nullStr(u.AccountKeys.PublicKey), "object": "keys"})
	case p == "/accounts/keys" && m == "POST":
		keys, err := parseAccountKeys(jmap{"keys": map[string]any(in), "accountKeys": in.get("accountKeys")})
		if err != nil || keys.PrivateKey == "" {
			bwErr(w, 400, "Invalid keys.")
			return
		}
		if u.AccountKeys.PrivateKey != "" {
			bwErr(w, 400, "The account keys are already set.")
			return
		}
		kj, _ := json.Marshal(keys)
		s.db.Exec(`UPDATE bw_users SET account_keys=? WHERE user_id=?`, string(kj), uid)
		s.bwTouch(uid)
		writeJSON(w, 200, map[string]any{"privateKey": keys.PrivateKey, "publicKey": keys.PublicKey, "object": "keys"})
	case p == "/accounts/verify-password" && m == "POST":
		if !u.checkPassword(in.str("masterPasswordHash")) {
			time.Sleep(time.Second)
			bwErr(w, 400, "Invalid password.")
			return
		}
		writeJSON(w, 200, map[string]any{"object": "masterPasswordPolicy"})
	case p == "/accounts/password" && m == "POST":
		s.bwChangePassword(w, a, in, false)
	case p == "/accounts/kdf" && m == "POST":
		s.bwChangePassword(w, a, in, true)
	case p == "/accounts/key-management/user-key-id" && m == "POST":
		// One-time backfill by newer clients for accounts without a key id.
		id := in.str("userKeyId")
		if id == "" || len(id) > 200 {
			bwErr(w, 400, "The UserKeyId field is required.")
			return
		}
		if u.KeyID != "" {
			bwErr(w, 400, "User key id is already set.")
			return
		}
		s.db.Exec(`UPDATE bw_users SET key_id=? WHERE user_id=?`, id, uid)
		s.bwTouch(uid)
		ok()
	case p == "/accounts/security-stamp" && m == "POST":
		if !u.checkPassword(in.str("masterPasswordHash")) {
			bwErr(w, 400, "Invalid password.")
			return
		}
		s.db.Exec(`UPDATE bw_users SET security_stamp=? WHERE user_id=?`, newUUID(), uid)
		s.db.Exec(`DELETE FROM bw_devices WHERE user_id=?`, uid)
		ok()
	case p == "/settings/domains" && m == "GET":
		writeJSON(w, 200, bwDomains())

	// --- folders ---
	case p == "/folders" && m == "GET":
		folders, _ := s.bwFolders(uid)
		items := make([]any, 0, len(folders))
		for _, f := range folders {
			items = append(items, f.json())
		}
		writeJSON(w, 200, bwList(items))
	case p == "/folders" && m == "POST":
		name := in.str("name")
		if name == "" {
			bwErr(w, 400, "The Name field is required.")
			return
		}
		f := bwFolder{ID: newUUID(), Name: name, Revision: nowMS()}
		if _, err := s.db.Exec(`INSERT INTO bw_folders(id, user_id, name, revision) VALUES(?,?,?,?)`, f.ID, uid, f.Name, f.Revision); err != nil {
			bwErr(w, 500, "Internal error.")
			return
		}
		s.bwTouch(uid)
		writeJSON(w, 200, f.json())
	case len(parts) >= 2 && parts[0] == "folders":
		s.bwFolderAPI(w, r, uid, parts[1:], in)

	// --- ciphers ---
	case p == "/ciphers" && m == "GET":
		ciphers, _ := s.bwCiphers(uid)
		items := make([]any, 0, len(ciphers))
		for _, c := range ciphers {
			items = append(items, c.json())
		}
		writeJSON(w, 200, bwList(items))
	case (p == "/ciphers" || p == "/ciphers/create") && m == "POST":
		if p == "/ciphers/create" {
			if c := in.obj("cipher"); c != nil {
				in = c
			}
		}
		c := &bwCipher{}
		if err := s.cipherFromInput(uid, in, c); err != nil {
			bwErr(w, 400, err.Error())
			return
		}
		if err := s.bwSaveCipher(uid, c, true); err != nil {
			bwErr(w, 500, "Internal error.")
			return
		}
		writeJSON(w, 200, c.json())
	case p == "/ciphers/import" && m == "POST":
		s.bwImport(w, uid, in)
	case p == "/ciphers/purge" && m == "POST":
		if !u.checkPassword(in.str("masterPasswordHash")) {
			bwErr(w, 400, "Invalid password.")
			return
		}
		s.db.Exec(`DELETE FROM bw_ciphers WHERE user_id=?`, uid)
		s.db.Exec(`DELETE FROM bw_folders WHERE user_id=?`, uid)
		s.bwTouch(uid)
		ok()
	case (p == "/ciphers/delete" && (m == "POST" || m == "PUT")) || (p == "/ciphers" && m == "DELETE"):
		soft := m == "PUT"
		for _, id := range bwIDs(in) {
			s.bwDeleteCipher(uid, id, soft)
		}
		ok()
	case p == "/ciphers/restore" && m == "PUT":
		items := []any{}
		for _, id := range bwIDs(in) {
			if c := s.bwRestoreCipher(uid, id); c != nil {
				items = append(items, c.json())
			}
		}
		writeJSON(w, 200, bwList(items))
	case p == "/ciphers/move" && (m == "POST" || m == "PUT"):
		folder := in.str("folderId")
		if folder != "" && !s.bwFolderExists(uid, folder) {
			bwErr(w, 400, "Invalid folder.")
			return
		}
		for _, id := range bwIDs(in) {
			s.db.Exec(`UPDATE bw_ciphers SET folder_id=?, revision=? WHERE user_id=? AND id=?`,
				sql.NullString{String: folder, Valid: folder != ""}, nowMS(), uid, id)
		}
		s.bwTouch(uid)
		ok()
	case len(parts) >= 2 && parts[0] == "ciphers":
		s.bwCipherAPI(w, r, uid, parts[1:], in)

	// --- devices ---
	case p == "/devices" && m == "GET":
		items := []any{}
		for _, d := range s.bwDevices(uid) {
			items = append(items, map[string]any{"id": d.Identifier, "identifier": d.Identifier, "name": d.Name,
				"type": d.Type, "creationDate": bwDate(d.Created * 1000), "isTrusted": false, "object": "device"})
		}
		writeJSON(w, 200, bwList(items))
	case len(parts) == 4 && parts[0] == "devices" && parts[1] == "identifier" && (parts[3] == "token" || parts[3] == "clear-token"):
		ok() // no push notifications
	case len(parts) == 3 && parts[0] == "devices" && parts[1] == "identifier" && m == "GET":
		for _, d := range s.bwDevices(uid) {
			if d.Identifier == parts[2] {
				writeJSON(w, 200, map[string]any{"id": d.Identifier, "identifier": d.Identifier, "name": d.Name,
					"type": d.Type, "creationDate": bwDate(d.Created * 1000), "isTrusted": false, "object": "device"})
				return
			}
		}
		bwErr(w, 404, "Device not found.")

	// --- features this server doesn't offer: empty lists ---
	case m == "GET" && (p == "/two-factor" || p == "/emergency-access/trusted" || p == "/emergency-access/granted" ||
		p == "/sends" || p == "/auth-requests" || p == "/auth-requests/pending" || p == "/webauthn" || p == "/tasks" ||
		p == "/collections" || p == "/organizations" || strings.HasPrefix(p, "/organizations/") && strings.Contains(p, "/policies")):
		writeJSON(w, 200, bwList(nil))
	default:
		bwErr(w, http.StatusNotFound, "This feature is not supported by this server.")
	}
}

func bwIDs(in jmap) []string {
	arr, _ := in.get("ids").([]any)
	var out []string
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (s *Server) bwDeleteCipher(uid int64, id string, soft bool) bool {
	var res sql.Result
	var err error
	if soft {
		now := nowMS()
		res, err = s.db.Exec(`UPDATE bw_ciphers SET deleted=?, revision=? WHERE user_id=? AND id=?`, now, now, uid, id)
	} else {
		res, err = s.db.Exec(`DELETE FROM bw_ciphers WHERE user_id=? AND id=?`, uid, id)
	}
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.bwTouch(uid)
	}
	return n > 0
}

func (s *Server) bwRestoreCipher(uid int64, id string) *bwCipher {
	if _, err := s.db.Exec(`UPDATE bw_ciphers SET deleted=NULL, revision=? WHERE user_id=? AND id=?`, nowMS(), uid, id); err != nil {
		return nil
	}
	c, err := s.bwCipher(uid, id)
	if err != nil {
		return nil
	}
	s.bwTouch(uid)
	return c
}

func (s *Server) bwCipherAPI(w http.ResponseWriter, r *http.Request, uid int64, parts []string, in jmap) {
	c, err := s.bwCipher(uid, parts[0])
	if err != nil {
		bwErr(w, 404, "Cipher doesn't exist.")
		return
	}
	action, m := "", r.Method
	if len(parts) > 1 {
		action = strings.Join(parts[1:], "/")
	}
	switch {
	case action == "" && m == "GET", action == "details" && m == "GET":
		writeJSON(w, 200, c.json())
	case action == "" && (m == "PUT" || m == "POST"):
		if lk := in.str("lastKnownRevisionDate"); lk != "" {
			if t, err := time.Parse(time.RFC3339Nano, lk); err == nil && c.Revision-t.UnixMilli() > 1000 {
				bwErr(w, 400, "The client copy of this cipher is out of date. Resync the client and try again.")
				return
			}
		}
		if err := s.cipherFromInput(uid, in, c); err != nil {
			bwErr(w, 400, err.Error())
			return
		}
		if err := s.bwSaveCipher(uid, c, false); err != nil {
			bwErr(w, 500, "Internal error.")
			return
		}
		writeJSON(w, 200, c.json())
	case action == "partial" && (m == "PUT" || m == "POST"):
		folder := in.str("folderId")
		if folder != "" && !s.bwFolderExists(uid, folder) {
			bwErr(w, 400, "Invalid folder.")
			return
		}
		c.FolderID = sql.NullString{String: folder, Valid: folder != ""}
		c.Favorite = in.boolean("favorite")
		c.Revision = nowMS()
		s.db.Exec(`UPDATE bw_ciphers SET folder_id=?, favorite=?, revision=? WHERE user_id=? AND id=?`, c.FolderID, c.Favorite, c.Revision, uid, c.ID)
		s.bwTouch(uid)
		writeJSON(w, 200, c.json())
	case action == "delete" && m == "PUT":
		s.bwDeleteCipher(uid, c.ID, true)
		w.WriteHeader(200)
	case (action == "delete" && m == "POST") || (action == "" && m == "DELETE"):
		s.bwDeleteCipher(uid, c.ID, false)
		w.WriteHeader(200)
	case action == "restore" && m == "PUT":
		if c = s.bwRestoreCipher(uid, c.ID); c == nil {
			bwErr(w, 500, "Internal error.")
			return
		}
		writeJSON(w, 200, c.json())
	case strings.HasPrefix(action, "attachment"):
		bwErr(w, 400, "Attachments are not supported by this server.")
	default:
		bwErr(w, 404, "This feature is not supported by this server.")
	}
}

func (s *Server) bwFolderAPI(w http.ResponseWriter, r *http.Request, uid int64, parts []string, in jmap) {
	var f bwFolder
	if err := s.db.QueryRow(`SELECT id, name, revision FROM bw_folders WHERE user_id=? AND id=?`, uid, parts[0]).Scan(&f.ID, &f.Name, &f.Revision); err != nil {
		bwErr(w, 404, "Invalid folder.")
		return
	}
	m := r.Method
	switch {
	case len(parts) == 1 && m == "GET":
		writeJSON(w, 200, f.json())
	case len(parts) == 1 && (m == "PUT" || m == "POST"):
		if in.str("name") == "" {
			bwErr(w, 400, "The Name field is required.")
			return
		}
		f.Name, f.Revision = in.str("name"), nowMS()
		s.db.Exec(`UPDATE bw_folders SET name=?, revision=? WHERE user_id=? AND id=?`, f.Name, f.Revision, uid, f.ID)
		s.bwTouch(uid)
		writeJSON(w, 200, f.json())
	case (len(parts) == 1 && m == "DELETE") || (len(parts) == 2 && parts[1] == "delete" && m == "POST"):
		s.db.Exec(`UPDATE bw_ciphers SET folder_id=NULL, revision=? WHERE user_id=? AND folder_id=?`, nowMS(), uid, f.ID)
		s.db.Exec(`DELETE FROM bw_folders WHERE user_id=? AND id=?`, uid, f.ID)
		s.bwTouch(uid)
		w.WriteHeader(200)
	default:
		bwErr(w, 404, "This feature is not supported by this server.")
	}
}

func (s *Server) bwImport(w http.ResponseWriter, uid int64, in jmap) {
	folders, _ := in.get("folders").([]any)
	ciphers, _ := in.get("ciphers").([]any)
	rels, _ := in.get("folderRelationships").([]any)
	if len(ciphers) > 50000 || len(folders) > 5000 {
		bwErr(w, 400, "Too many items.")
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		bwErr(w, 500, "Internal error.")
		return
	}
	defer tx.Rollback()
	now := nowMS()
	folderIDs := make([]string, len(folders))
	for i, f := range folders {
		fm, _ := f.(map[string]any)
		name := jmap(fm).str("name")
		if name == "" {
			bwErr(w, 400, "Every folder needs a name.")
			return
		}
		folderIDs[i] = newUUID()
		if _, err := tx.Exec(`INSERT INTO bw_folders(id, user_id, name, revision) VALUES(?,?,?,?)`, folderIDs[i], uid, name, now); err != nil {
			bwErr(w, 500, "Internal error.")
			return
		}
	}
	cipherFolder := map[int]string{}
	for _, rel := range rels {
		rm, _ := rel.(map[string]any)
		k, ok1 := jmap(rm).num("key")
		v, ok2 := jmap(rm).num("value")
		if ok1 && ok2 && v >= 0 && int(v) < len(folderIDs) {
			cipherFolder[int(k)] = folderIDs[v]
		}
	}
	for i, ci := range ciphers {
		cm, _ := ci.(map[string]any)
		in := jmap(cm)
		delete(in, "folderId")
		for k := range in {
			if strings.EqualFold(k, "folderId") {
				delete(in, k)
			}
		}
		c := &bwCipher{}
		if err := s.cipherFromInput(uid, in, c); err != nil {
			bwErr(w, 400, "Item "+strconv.Itoa(i+1)+": "+err.Error())
			return
		}
		if f, ok := cipherFolder[i]; ok {
			c.FolderID = sql.NullString{String: f, Valid: true}
		}
		if _, err := tx.Exec(`INSERT INTO bw_ciphers(id, user_id, folder_id, type, data, favorite, reprompt, created, revision) VALUES(?,?,?,?,?,?,?,?,?)`,
			newUUID(), uid, c.FolderID, c.Type, c.Data, c.Favorite, c.Reprompt, now, now); err != nil {
			bwErr(w, 500, "Internal error.")
			return
		}
	}
	if _, err := tx.Exec(`UPDATE bw_users SET revision=? WHERE user_id=?`, now, uid); err != nil {
		bwErr(w, 500, "Internal error.")
		return
	}
	if err := tx.Commit(); err != nil {
		bwErr(w, 500, "Internal error.")
		return
	}
	w.WriteHeader(200)
}

// bwChangePassword handles /accounts/password and /accounts/kdf. Both keep
// the user key and replace the master password hash, the wrapped user key
// and (for kdf) the KDF settings. All other sessions are logged out.
func (s *Server) bwChangePassword(w http.ResponseWriter, a *bwAuth, in jmap, kdfChange bool) {
	u := a.u
	if !u.checkPassword(in.str("masterPasswordHash")) {
		time.Sleep(time.Second)
		bwErr(w, 400, "Invalid password.")
		return
	}
	kdf := bwKdf{Type: u.Kdf, Iterations: u.KdfIterations, Memory: u.KdfMemory, Parallel: u.KdfParallelism}
	var hash, akey string
	auth, unlock := in.obj("authenticationData"), in.obj("unlockData")
	switch {
	case auth != nil && unlock != nil:
		if normEmail(auth.str("salt")) != u.Email || normEmail(unlock.str("salt")) != u.Email {
			bwErr(w, 400, "Invalid master password salt.")
			return
		}
		k1, err := parseKdf(auth.obj("kdf"))
		if err == nil {
			var k2 bwKdf
			if k2, err = parseKdf(unlock.obj("kdf")); err == nil && k1 != k2 {
				err = errors.New("KDF settings must be equal for authentication and unlock.")
			}
		}
		if err != nil {
			bwErr(w, 400, err.Error())
			return
		}
		if !kdfChange && k1 != kdf {
			bwErr(w, 400, "Changing the KDF settings is not allowed here.")
			return
		}
		if id := unlock.str("containedKeyId"); id != "" && u.KeyID != "" && id != u.KeyID {
			bwErr(w, 400, "The user key cannot be changed here.")
			return
		}
		kdf = k1
		hash, akey = auth.str("masterPasswordAuthenticationHash"), unlock.str("masterKeyWrappedUserKey")
	case !kdfChange:
		hash, akey = in.str("newMasterPasswordHash"), in.str("key")
	}
	if hash == "" || akey == "" {
		bwErr(w, 400, "Invalid request.")
		return
	}
	mh, err := bcrypt.GenerateFromPassword([]byte(hash), bcrypt.DefaultCost)
	if err != nil {
		bwErr(w, 500, "Internal error.")
		return
	}
	hint := u.Hint
	if v, ok := in.get("masterPasswordHint").(string); ok && !kdfChange {
		hint = v
		if len(hint) > 50 {
			hint = hint[:50]
		}
	}
	if _, err := s.db.Exec(`UPDATE bw_users SET master_hash=?, akey=?, hint=?, kdf=?, kdf_iterations=?, kdf_memory=?, kdf_parallelism=?,
		security_stamp=?, revision=? WHERE user_id=?`, string(mh), akey, hint, kdf.Type, kdf.Iterations, kdf.Memory, kdf.Parallel,
		newUUID(), nowMS(), u.UserID); err != nil {
		bwErr(w, 500, "Internal error.")
		return
	}
	s.db.Exec(`DELETE FROM bw_devices WHERE user_id=? AND identifier<>?`, u.UserID, a.device)
	w.WriteHeader(200)
}
