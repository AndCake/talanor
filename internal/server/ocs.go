package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
)

// --- OCS response envelope ---

func wantsJSON(r *http.Request) bool {
	if f := r.URL.Query().Get("format"); f != "" {
		return f == "json"
	}
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

func (s *Server) ocsWrite(w http.ResponseWriter, r *http.Request, ver, httpStatus, code int, msg string, data any) {
	status := "ok"
	if code != 100 && code != 200 {
		status = "failure"
	}
	if ver == 1 {
		if httpStatus != http.StatusUnauthorized {
			httpStatus = http.StatusOK
		}
		if code == 200 {
			code = 100
		}
	}
	if data == nil {
		data = []any{}
	}
	meta := map[string]any{"status": status, "statuscode": code, "message": msg, "totalitems": "", "itemsperpage": ""}
	if wantsJSON(r) {
		writeJSON(w, httpStatus, map[string]any{"ocs": map[string]any{"meta": meta, "data": data}})
		return
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?>` + "\n<ocs>")
	b.WriteString("<meta>")
	xmlValue(&b, meta)
	b.WriteString("</meta><data>")
	xmlValue(&b, normalizeJSON(data))
	b.WriteString("</data></ocs>\n")
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(httpStatus)
	io.WriteString(w, b.String())
}

func (s *Server) ocsOK(w http.ResponseWriter, r *http.Request, ver int, data any) {
	s.ocsWrite(w, r, ver, http.StatusOK, 200, "OK", data)
}

func (s *Server) ocsError(w http.ResponseWriter, r *http.Request, ver, httpStatus, code int, msg string) {
	if httpStatus == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="Nextcloud", charset="UTF-8"`)
	}
	s.ocsWrite(w, r, ver, httpStatus, code, msg, nil)
}

// normalizeJSON converts arbitrary values into maps / slices / scalars.
func normalizeJSON(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out any
	dec.Decode(&out)
	return out
}

func validXMLTag(k string) bool {
	if k == "" || (k[0] >= '0' && k[0] <= '9') || k[0] == '-' || k[0] == '.' {
		return false
	}
	for _, c := range k {
		if !(c == '_' || c == '-' || c == '.' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func xmlValue(b *strings.Builder, v any) {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			tag := k
			if !validXMLTag(tag) {
				tag = "element"
			}
			b.WriteString("<" + tag + ">")
			xmlValue(b, t[k])
			b.WriteString("</" + tag + ">")
		}
	case []any:
		for _, e := range t {
			b.WriteString("<element>")
			xmlValue(b, e)
			b.WriteString("</element>")
		}
	case bool:
		if t {
			b.WriteString("1")
		}
	case nil:
	case string:
		b.WriteString(xmlEsc(t))
	case json.Number:
		b.WriteString(t.String())
	default:
		b.WriteString(xmlEsc(fmt.Sprint(t)))
	}
}

// --- routes ---

func (s *Server) handleOCS(w http.ResponseWriter, r *http.Request, ver int, p string) {
	p = strings.TrimSuffix(p, "/")
	if p == "/cloud/capabilities" {
		var u *User
		if _, _, ok := r.BasicAuth(); ok {
			if ai := s.authenticate(r); ai != nil {
				u = ai.user
			}
		}
		s.ocsOK(w, r, ver, s.capabilities(r, u))
		return
	}
	ai, err := s.authenticateErr(r)
	if err == errThrottled {
		tooManyAttempts(w)
		return
	}
	// The OCS API is for the apps (HTTP basic auth). The web UI's session
	// cookie is not accepted, so a script running in the browser can never
	// get an app password or change shares through it.
	if ai == nil || ai.viaCookie {
		s.ocsError(w, r, ver, http.StatusUnauthorized, 997, "Current user is not logged in")
		return
	}
	u := ai.user
	switch {
	case p == "/cloud/user":
		s.ocsOK(w, r, ver, s.userData(u))
	case strings.HasPrefix(p, "/cloud/users/"):
		id := strings.TrimPrefix(p, "/cloud/users/")
		switch {
		case strings.EqualFold(id, u.Username):
			s.ocsOK(w, r, ver, s.userData(u))
		case strings.Contains(id, "/"):
			s.ocsError(w, r, ver, http.StatusForbidden, 997, "Not allowed")
		default:
			s.ocsError(w, r, ver, http.StatusNotFound, 404, "User does not exist")
		}
	case p == "/cloud/groups" || p == "/cloud/users":
		s.ocsOK(w, r, ver, map[string]any{"users": []any{}, "groups": []any{}})
	case p == "/core/getapppassword":
		if ai.appPasswordID != 0 {
			s.ocsError(w, r, ver, http.StatusForbidden, 403, "You are already using an app password")
			return
		}
		tok, err := s.createAppPassword(u, clientName(r))
		if err != nil {
			s.ocsError(w, r, ver, http.StatusInternalServerError, 996, "Could not create app password")
			return
		}
		s.notifyNewDevice(u, clientName(r), s.clientIP(r).String())
		s.ocsOK(w, r, ver, map[string]any{"apppassword": tok})
	case p == "/core/apppassword/rotate" && r.Method == http.MethodPost:
		if ai.appPasswordID == 0 {
			s.ocsError(w, r, ver, http.StatusForbidden, 403, "Password confirmation is required")
			return
		}
		tok, err := s.createAppPassword(u, r.UserAgent())
		if err == nil {
			err = s.deleteAppPassword(ai.appPasswordID)
		}
		if err != nil {
			s.ocsError(w, r, ver, http.StatusInternalServerError, 996, "Could not rotate app password")
			return
		}
		s.ocsOK(w, r, ver, map[string]any{"apppassword": tok})
	case p == "/core/apppassword" && r.Method == http.MethodDelete:
		if ai.appPasswordID == 0 {
			s.ocsError(w, r, ver, http.StatusForbidden, 403, "Password confirmation is required")
			return
		}
		s.deleteAppPassword(ai.appPasswordID)
		s.ocsOK(w, r, ver, []any{})
	case p == "/core/navigation/apps" || p == "/core/navigation/settings" || p == "/apps/external/api/v1":
		s.ocsOK(w, r, ver, []any{})
	case strings.HasPrefix(p, "/apps/files_sharing/api/v1/"):
		s.handleSharingOCS(w, r, ver, u, strings.TrimPrefix(p, "/apps/files_sharing/api/v1/"))
	case p == "/core/autocomplete/get":
		s.ocsOK(w, r, ver, map[string]any{
			"exact": map[string]any{"users": []any{}, "groups": []any{}, "remotes": []any{}},
			"users": []any{}, "groups": []any{}, "remotes": []any{},
		})
	case strings.HasPrefix(p, "/apps/notifications/api/v1/notifications"), strings.HasPrefix(p, "/apps/notifications/api/v2/notifications"):
		s.ocsNotifications(w, r, ver, u, strings.TrimPrefix(p[len("/apps/notifications/api/v1/notifications"):], "/"))
	case strings.HasPrefix(p, "/apps/notifications/api/") && r.Method == http.MethodGet:
		s.ocsOK(w, r, ver, []any{})
	case strings.HasPrefix(p, "/hovercard/v1/"):
		hu, err := s.UserByName(strings.TrimPrefix(p, "/hovercard/v1/"))
		if err != nil {
			s.ocsError(w, r, ver, http.StatusNotFound, 404, "User not found")
			return
		}
		s.ocsOK(w, r, ver, map[string]any{"userId": hu.Username, "displayName": hu.DisplayName, "actions": []any{}})
	case p == "/apps/dav/api/v1/direct":
		s.ocsDirectLink(w, r, ver, u)
	case p == "/search/providers":
		s.ocsOK(w, r, ver, []any{map[string]any{"id": "files", "appId": "files", "name": "Files", "icon": "", "order": 5, "triggers": []string{"files"}, "filters": map[string]any{"term": "string"}}})
	case strings.HasPrefix(p, "/search/providers/"):
		s.ocsUnifiedSearch(w, r, ver, u, strings.TrimPrefix(p, "/search/providers/"))
	default:
		s.ocsError(w, r, ver, http.StatusNotFound, 998, "Invalid query, please check the syntax. API specifications are here: http://www.freedesktop.org/wiki/Specifications/open-collaboration-services.")
	}
}

func (s *Server) capabilities(r *http.Request, u *User) map[string]any {
	notesPath := "Notes"
	if u != nil {
		notesPath = s.getNotesSettings(u).NotesPath
	}
	disabled := map[string]any{"enabled": false}
	base := s.baseURL(r)
	color := "#0082c9"
	return map[string]any{
		"version": map[string]any{
			"major": ncVersionMajor, "minor": ncVersionMinor, "micro": ncVersionMicro,
			"string": ncVersionString, "edition": "", "extendedSupport": false,
		},
		"capabilities": map[string]any{
			"core": map[string]any{
				"pollinterval":        60,
				"webdav-root":         "remote.php/webdav",
				"reference-api":       false,
				"reference-regex":     "",
				"mod-rewrite-working": false,
			},
			"bruteforce": map[string]any{"delay": 0, "allow-listed": false},
			"files": map[string]any{
				"bigfilechunking":               true,
				"blacklisted_files":             []string{".htaccess"},
				"forbidden_filenames":           []string{".htaccess"},
				"forbidden_filename_basenames":  []string{},
				"forbidden_filename_characters": []string{"\\", "/"},
				"forbidden_filename_extensions": []string{".part", ".filepart"},
				"undelete":                      s.trashDays() > 0,
				"versioning":                    s.versionDays() > 0,
				"version_labeling":              false,
				"version_deletion":              s.versionDays() > 0,
				"comments":                      false,
				"chunked_upload":                map[string]any{"max_size": 100 << 20, "max_parallel_count": 5},
				"file_conversions":              []any{},
				"windows_compatible_filenames":  false,
			},
			"dav": map[string]any{"chunking": "1.0", "bulkupload": ""},
			"files_sharing": map[string]any{
				"api_enabled":         true,
				"default_permissions": permAll,
				"public": map[string]any{
					"enabled":              true,
					"password":             map[string]any{"enforced": false, "askForOptionalPassword": false},
					"expire_date":          disabled,
					"expire_date_internal": disabled,
					"expire_date_remote":   disabled,
					"multiple_links":       true,
					"send_mail":            false,
					"upload":               true,
					"upload_files_drop":    true,
					"custom_tokens":        false,
				},
				"user":          map[string]any{"send_mail": false, "expire_date": map[string]any{"enabled": true}},
				"resharing":     false,
				"group_sharing": false,
				"group":         map[string]any{"enabled": false, "expire_date": map[string]any{"enabled": false}},
				"federation": map[string]any{
					"outgoing": false, "incoming": false,
					"expire_date": disabled, "expire_date_supported": disabled,
				},
				"sharee":      map[string]any{"query_lookup_default": false, "always_show_unique": true},
				"sharebymail": disabled,
			},
			"notes": map[string]any{"api_version": []string{"0.2", "1.3"}, "version": "4.11.0", "notes_path": notesPath},
			"theming": map[string]any{
				"name":                 s.name(),
				"url":                  base,
				"slogan":               "Your files, notes, contacts and calendars",
				"color":                color,
				"color-text":           "#ffffff",
				"color-element":        color,
				"color-element-bright": color,
				"color-element-dark":   color,
				"logo":                 base + "/core/img/logo/logo.svg",
				"background":           color,
				"background-text":      "#ffffff",
				"background-plain":     true,
				"background-default":   true,
				"logoheader":           base + "/core/img/logo/logo.svg",
				"favicon":              base + "/core/img/logo/logo.svg",
			},
			"notifications":  s.notifyCapability(),
			"user_status":    map[string]any{"enabled": false, "restore": false, "supports_emoji": false},
			"weather_status": map[string]any{"enabled": false},
		},
	}
}

func (s *Server) quotaInfo(u *User) map[string]any {
	used := s.usedBytes(u.ID)
	var free, total int64
	if u.Quota < 0 {
		free = diskFree(s.cfg.DataDir)
	} else {
		free = max(u.Quota-used, 0)
	}
	total = used + free
	relative := 0.0
	if total > 0 {
		relative = float64(int(float64(used)/float64(total)*10000)) / 100
	}
	return map[string]any{"free": free, "used": used, "total": total, "relative": relative, "quota": u.Quota}
}

func (s *Server) userData(u *User) map[string]any {
	return map[string]any{
		"enabled":             true,
		"id":                  u.Username,
		"storageLocation":     s.filesRoot(u),
		"lastLogin":           0,
		"backend":             "Database",
		"subadmin":            []any{},
		"quota":               s.quotaInfo(u),
		"email":               u.Email,
		"displayname":         u.DisplayName,
		"display-name":        u.DisplayName,
		"phone":               "",
		"address":             "",
		"website":             "",
		"twitter":             "",
		"fediverse":           "",
		"organisation":        "",
		"role":                "",
		"headline":            "",
		"biography":           "",
		"profile_enabled":     "0",
		"groups":              s.UserGroups(u),
		"language":            "en",
		"locale":              "",
		"notify_email":        nil,
		"backendCapabilities": map[string]any{"setDisplayName": false, "setPassword": false},
	}
}

// ocsUnifiedSearch implements the "files" provider of the unified search.
func (s *Server) ocsUnifiedSearch(w http.ResponseWriter, r *http.Request, ver int, u *User, rest string) {
	provider := strings.TrimSuffix(rest, "/search")
	if provider != "files" || !strings.HasSuffix(rest, "/search") {
		s.ocsOK(w, r, ver, map[string]any{"name": provider, "isPaginated": false, "entries": []any{}, "cursor": nil})
		return
	}
	q := r.URL.Query()
	term := strings.TrimSpace(q.Get("term"))
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 || limit > 200 {
		limit = 25
	}
	offset, _ := strconv.Atoi(q.Get("cursor"))
	entries := []any{}
	if term != "" {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(term)
		files, err := collectFiles(s.db.Query(`SELECT `+fileCols+` FROM files WHERE user_id=? AND path != '' AND name LIKE ? ESCAPE '\'
			ORDER BY mtime DESC LIMIT ? OFFSET ?`, u.ID, "%"+esc+"%", limit, offset))
		if err != nil {
			s.ocsError(w, r, ver, http.StatusInternalServerError, 996, "Search failed")
			return
		}
		base := s.baseURL(r)
		for _, fi := range files {
			dir := path.Dir("/" + fi.Path)
			icon := "icon-filetype-file"
			if fi.IsDir {
				icon = "icon-folder"
			}
			thumb := ""
			if s.canPreview(fi) {
				thumb = base + "/index.php/core/preview?x=32&y=32&fileId=" + strconv.FormatInt(fi.ID, 10)
			}
			entries = append(entries, map[string]any{
				"thumbnailUrl": thumb,
				"title":        fi.Name,
				"subline":      "in " + strings.TrimPrefix(dir, "/"),
				"resourceUrl":  base + "/index.php/f/" + strconv.FormatInt(fi.ID, 10),
				"icon":         icon,
				"rounded":      false,
				"attributes":   map[string]any{"fileId": strconv.FormatInt(fi.ID, 10), "path": "/" + fi.Path},
			})
		}
	}
	var cursor any
	if len(entries) == limit {
		cursor = offset + limit
	}
	s.ocsOK(w, r, ver, map[string]any{"name": "Files", "isPaginated": true, "entries": entries, "cursor": cursor})
}
