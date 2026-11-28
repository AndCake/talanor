package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Import of calendars and address books exported from Nextcloud with
// scripts/nextcloud-dav-export.php. Collection and object URIs, ETags and the
// sync change log are kept, so devices that synced with the old server keep
// syncing incrementally: they find their collections under the same URLs,
// their sync tokens stay valid and nothing looks changed or deleted.

const ncExportFormat = "talanor-nextcloud-dav-1"

// legacyNCExportFormat is written by export scripts from before the rename.
const legacyNCExportFormat = "gonext-nextcloud-dav-1"

type ncExport struct {
	Format string                  `json:"format"`
	Users  map[string]ncExportUser `json:"users"`
}

type ncExportUser struct {
	Calendars    []ncCollection `json:"calendars"`
	Addressbooks []ncCollection `json:"addressbooks"`
}

type ncCollection struct {
	URI         string     `json:"uri"`
	DisplayName string     `json:"displayname"`
	Description string     `json:"description"`
	Color       string     `json:"color"`
	Order       int        `json:"order"`
	Timezone    string     `json:"timezone"`
	Components  string     `json:"components"`
	SyncToken   int64      `json:"synctoken"`
	Objects     []ncObject `json:"objects"`
	Changes     []ncChange `json:"changes"`
}

type ncObject struct {
	URI          string `json:"uri"`
	Data         string `json:"data"` // base64
	Etag         string `json:"etag"`
	LastModified int64  `json:"lastmodified"`
}

type ncChange struct {
	URI       string `json:"uri"`
	SyncToken int64  `json:"synctoken"`
	Operation int    `json:"operation"`
}

// NCImportOptions controls ImportNextcloud.
type NCImportOptions struct {
	// UserMap maps Nextcloud user names to talanor user names; unmapped
	// users keep their name.
	UserMap map[string]string
	// Users limits the import to these Nextcloud users (all when empty).
	Users []string
	// Replace overwrites collections that already contain objects.
	Replace bool
	// DryRun only reports what would be imported.
	DryRun bool
	// Log receives one line per collection.
	Log func(format string, args ...any)
}

// ImportNextcloud imports an export created by nextcloud-dav-export.php.
func (s *Server) ImportNextcloud(r io.Reader, opt NCImportOptions) error {
	if opt.Log == nil {
		opt.Log = func(string, ...any) {}
	}
	var ex ncExport
	if err := json.NewDecoder(r).Decode(&ex); err != nil {
		return fmt.Errorf("reading export: %w", err)
	}
	if ex.Format != ncExportFormat && ex.Format != legacyNCExportFormat {
		return fmt.Errorf("unknown export format %q (expected %s)", ex.Format, ncExportFormat)
	}
	var failed []string
	for ncUser, data := range ex.Users {
		if len(opt.Users) > 0 && !containsFold(opt.Users, ncUser) {
			continue
		}
		name := ncUser
		if m, ok := opt.UserMap[ncUser]; ok {
			name = m
		}
		u, err := s.UserByName(name)
		if err != nil {
			opt.Log("skipped Nextcloud user %s: no talanor user %q (create it first, or map it with -map %s=<user>)", ncUser, name, ncUser)
			failed = append(failed, ncUser)
			continue
		}
		for kind, cols := range map[pimKind][]ncCollection{kindCal: data.Calendars, kindCard: data.Addressbooks} {
			for i := range cols {
				msg, err := s.importNCCollection(u, kind, &cols[i], opt)
				what := "calendar"
				if kind == kindCard {
					what = "address book"
				}
				if err != nil {
					opt.Log("%s: %s %q: %v", u.Username, what, cols[i].URI, err)
					failed = append(failed, u.Username+"/"+cols[i].URI)
					continue
				}
				opt.Log("%s: %s %q (%s): %s", u.Username, what, cols[i].URI, cols[i].DisplayName, msg)
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d item(s) were not imported", len(failed))
	}
	return nil
}

func containsFold(list []string, v string) bool {
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return true
		}
	}
	return false
}

func (s *Server) importNCCollection(u *User, kind pimKind, nc *ncCollection, opt NCImportOptions) (string, error) {
	if nc.URI == "" || strings.ContainsAny(nc.URI, "/\\") || strings.HasPrefix(nc.URI, ".") {
		return "", errors.New("invalid collection name")
	}
	// Decode and index everything before touching the database.
	objs := make([]*pimObject, 0, len(nc.Objects))
	for _, o := range nc.Objects {
		raw, err := base64.StdEncoding.DecodeString(o.Data)
		if err != nil {
			return "", fmt.Errorf("object %s: invalid data", o.URI)
		}
		if o.URI == "" || strings.ContainsAny(o.URI, "/\\") {
			return "", fmt.Errorf("invalid object name %q", o.URI)
		}
		data := string(raw)
		po := &pimObject{URI: o.URI, Data: data, Etag: o.Etag, Size: int64(len(raw)), LastMod: o.LastModified}
		if po.Etag == "" {
			po.Etag = md5Hex(raw)
		}
		if kind == kindCal {
			po.CompType, po.UID, po.First, po.Last, err = calendarObjectInfo(data)
		} else {
			po.UID, err = vcardUID(data)
		}
		if err != nil {
			// Keep it anyway: the device has it and expects to find it.
			opt.Log("  warning: %s: %v (imported unchanged)", o.URI, err)
			po.First, po.Last = minOccurrence, maxOccurrence
		}
		objs = append(objs, po)
	}
	// The collection token must be above every logged change.
	token := max(nc.SyncToken, 1)
	for _, ch := range nc.Changes {
		token = max(token, ch.SyncToken+1)
	}

	existing, err := s.ownCollection(u, kind, nc.URI)
	if err != nil {
		return "", err
	}
	if existing == nil {
		if c, _ := s.getCollection(u, kind, nc.URI); c != nil {
			return "", errors.New("the name is used by a calendar shared with this user")
		}
	}
	action := "created"
	if existing != nil {
		var n int
		s.db.QueryRow(`SELECT COUNT(*) FROM objects WHERE collection_id=?`, existing.ID).Scan(&n)
		if n > 0 && !opt.Replace {
			return "", fmt.Errorf("already contains %d object(s) on this server; use -replace to overwrite it", n)
		}
		action = "filled existing empty collection"
		if n > 0 {
			action = fmt.Sprintf("replaced %d existing object(s)", n)
		}
	}
	summary := fmt.Sprintf("%s, %d object(s), %d change log entries", action, len(objs), len(nc.Changes))
	if opt.DryRun {
		return "would be " + summary, nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	color := nc.Color
	if kind == kindCal && color == "" {
		color = defaultCalColor
	}
	comps := nc.Components
	if kind == kindCal && comps == "" {
		comps = "VEVENT,VTODO"
	}
	var colID int64
	if existing != nil {
		colID = existing.ID
		if _, err := tx.Exec(`DELETE FROM objects WHERE collection_id=?`, colID); err != nil {
			return "", err
		}
		if _, err := tx.Exec(`DELETE FROM changes WHERE collection_id=?`, colID); err != nil {
			return "", err
		}
		if _, err := tx.Exec(`UPDATE collections SET displayname=?, description=?, color=?, components=?, sort_order=?, timezone=?, synctoken=? WHERE id=?`,
			nc.DisplayName, nc.Description, color, comps, nc.Order, nc.Timezone, token, colID); err != nil {
			return "", err
		}
	} else {
		res, err := tx.Exec(`INSERT INTO collections(user_id, kind, uri, displayname, description, color, components, sort_order, timezone, synctoken)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, u.ID, kind, nc.URI, nc.DisplayName, nc.Description, color, comps, nc.Order, nc.Timezone, token)
		if err != nil {
			return "", err
		}
		if colID, err = res.LastInsertId(); err != nil {
			return "", err
		}
	}
	for _, o := range objs {
		if _, err := tx.Exec(`INSERT INTO objects(collection_id, uri, data, etag, size, lastmodified, componenttype, uid, firstoccurence, lastoccurence)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, colID, o.URI, o.Data, o.Etag, o.Size, o.LastMod, o.CompType, o.UID, o.First, o.Last); err != nil {
			return "", fmt.Errorf("object %s: %w", o.URI, err)
		}
	}
	for _, ch := range nc.Changes {
		if _, err := tx.Exec(`INSERT INTO changes(collection_id, uri, synctoken, operation) VALUES(?,?,?,?)`,
			colID, ch.URI, ch.SyncToken, ch.Operation); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return summary, nil
}
