package collab

import (
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"talanor/internal/server"
)

// EditorConfig describes a module that edits one kind of file together:
// Documents, Sheets, Slides. The module gets an index page listing the
// files, an editor page, the collaboration API and the Files integration
// ("open with" and the "New" menu). It has no app bar entry.
type EditorConfig struct {
	ID          string // module id and table prefix ("docs")
	Name        string // "Documents"
	Description string
	Noun        string                    // "document"
	Folder      string                    // where new files go ("/Documents")
	Exts        []string                  // file name endings, lower case (".md")
	Exclude     []string                  // endings that belong to another module (".slides.md")
	NewExt      string                    // extension of new files (".md")
	NewContent  func(title string) []byte // content of a new file
	Intro       string                    // shown on the index page
	Script      string                    // bundle in Assets ("docs.js")
	Style       string                    // stylesheet in Assets ("docs.css")
	Assets      fs.FS                     // contains Script and Style at the top level
	// EditorBody is the editor page below the common top bar. It is
	// executed as a template with the fields of editorData.
	EditorBody string
	// Decode / Encode convert between files and what the editor works
	// with (see Service). NewContent returns file content (already encoded).
	Decode func(name string, data []byte, media Media) (content, notice string, err error)
	Encode func(name string, content []byte, media Media) ([]byte, error)
	// Images enables the picture API (see Service.Images).
	Images bool
	// CSP of the editor page; the default allows only same-origin scripts.
	CSP string
}

const defaultCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; " +
	"connect-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'self'; form-action 'self'"

type editorModule struct {
	cfg  EditorConfig
	h    *server.Host
	svc  *Service
	edit *template.Template
}

// NewEditorModule returns a module for cfg.
func NewEditorModule(cfg EditorConfig) server.Module {
	if cfg.CSP == "" {
		cfg.CSP = defaultCSP
	}
	m := &editorModule{cfg: cfg}
	m.edit = template.Must(template.New("edit").Parse(editorTop + cfg.EditorBody + editorBottom))
	return m
}

func (m *editorModule) Info() server.ModuleInfo {
	return server.ModuleInfo{ID: m.cfg.ID, Name: m.cfg.Name, Description: m.cfg.Description}
}

func (m *editorModule) base() string { return "/apps/" + m.cfg.ID + "/" }

// EditURL is the editor address of a file (below /index.php).
func (m *editorModule) EditURL(vpath string) string {
	return m.base() + "edit?" + url.Values{"path": {vpath}}.Encode()
}

func (m *editorModule) Init(h *server.Host) error {
	m.h = h
	if err := h.Migrate(Schema(m.cfg.ID), MediaSchema(m.cfg.ID)); err != nil {
		return err
	}
	svc, err := NewService(h, m.cfg.ID, m.cfg.ID, m.cfg.Exts)
	if err != nil {
		return err
	}
	svc.Exclude = m.cfg.Exclude
	svc.Decode, svc.Encode, svc.EditURL, svc.Images = m.cfg.Decode, m.cfg.Encode, m.EditURL, m.cfg.Images
	m.svc = svc
	base := m.base()
	// No app bar entry: files are created and opened from the Files app.
	// The index page (base) still lists them for direct links.
	h.Handle(strings.TrimSuffix(base, "/"), func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, h.URL(base), http.StatusMovedPermanently)
	})
	h.Handle(base, m.handleIndex)
	h.Handle(base+"edit", m.handleEdit)
	h.HandlePrefix(base+"api/", svc.ServeAPI)
	h.HandlePrefix(base+"assets/", m.handleAsset)
	h.AddFileAction(server.FileAction{Label: "Edit in " + m.cfg.Name, Exts: m.cfg.Exts, Default: true, URL: m.EditURL})
	title := "Untitled " + m.cfg.Noun
	h.AddNewFileType(server.NewFileType{Label: m.cfg.Noun, Name: title, Ext: m.cfg.NewExt, Content: m.cfg.NewContent(title)})
	return nil
}

func (m *editorModule) handleAsset(w http.ResponseWriter, r *http.Request, name string) {
	if strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(m.cfg.Assets, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	m.h.ServeAsset(w, r, name, data)
}

func (m *editorModule) head() template.HTML {
	return template.HTML(`<link rel="stylesheet" href="` + template.HTMLEscapeString(m.h.URL(m.base()+"assets/"+m.cfg.Style)) + `">`)
}

// stripExt removes the module's extension (also double ones like ".slides.md").
func (m *editorModule) stripExt(name string) string {
	lower := strings.ToLower(name)
	for _, e := range m.cfg.Exts {
		if strings.HasSuffix(lower, e) && len(name) > len(e) {
			return name[:len(name)-len(e)]
		}
	}
	return strings.TrimSuffix(name, path.Ext(name))
}

var indexTmpl = template.Must(template.New("index").Parse(`
<div class="card ed-index">
<div class="row" style="justify-content:space-between;margin-bottom:10px">
<h1 style="margin:0">{{.Name}}</h1>
{{if .CanCreate}}<form method="post" class="row"><input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="text" name="name" placeholder="Untitled {{.Noun}}" aria-label="Name of the new {{.Noun}}">
<button class="btn" type="submit">New {{.Noun}}</button></form>{{end}}
</div>
<p class="muted">{{.Intro}} New ones go to <a href="{{.FolderURL}}">{{.Folder}}</a>. Everyone a file is shared with sees changes as they are made.</p>
{{if .Files}}<table><tbody>{{range .Files}}<tr><td class="n"><a href="{{.Href}}">{{.Name}}</a><div class="muted" style="font-size:12px">{{.Dir}}</div></td><td class="r">{{.When}}</td></tr>{{end}}</tbody></table>
{{else}}<p>No {{.Noun}}s yet.</p>{{end}}
</div>`))

type indexFile struct{ Name, Dir, Href, When string }

func (m *editorModule) handleIndex(w http.ResponseWriter, r *http.Request) {
	sess := m.h.RequireSession(w, r)
	if sess == nil {
		return
	}
	files := m.h.Files(sess.User)
	var page server.Page
	if r.Method == http.MethodPost {
		if !sess.CheckCSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			name = "Untitled " + m.cfg.Noun
		}
		if !m.svc.Handles(name) {
			name += m.cfg.NewExt
		}
		ref, err := files.Create(m.cfg.Folder, name, m.cfg.NewContent(m.stripExt(name)), true)
		if err != nil {
			page.Err = err.Error()
		} else {
			http.Redirect(w, r, m.h.URL(m.EditURL(ref.Path)), http.StatusSeeOther)
			return
		}
	}
	refs, err := files.Recent(m.cfg.Exts, 300)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	var list []indexFile
	for _, f := range refs {
		if !m.svc.Handles(f.Name) {
			continue // e.g. "x.slides.md" is not a document
		}
		list = append(list, indexFile{Name: m.stripExt(f.Name), Dir: path.Dir(f.Path),
			Href: m.h.URL(m.EditURL(f.Path)), When: time.Unix(f.Mtime, 0).Format("2006-01-02 15:04")})
	}
	var b strings.Builder
	indexTmpl.Execute(&b, map[string]any{"CSRF": sess.CSRF, "Files": list, "Name": m.cfg.Name, "Noun": m.cfg.Noun,
		"Intro": m.cfg.Intro, "Folder": strings.TrimPrefix(m.cfg.Folder, "/"), "FolderURL": m.h.FilesURL(m.cfg.Folder), "CanCreate": true})
	page.Title, page.Body, page.Head = m.cfg.Name, template.HTML(b.String()), m.head()
	m.h.RenderPage(w, sess, http.StatusOK, page)
}

const editorTop = `<div id="ed-app" class="cb-app" data-api="{{.API}}" data-file="{{.File}}" data-csrf="{{.CSRF}}" data-user="{{.User}}" data-prefix="{{.Prefix}}">
<div class="cb-top">
<a class="cb-back" href="{{.Back}}" title="Back to the folder" aria-label="Back to the folder"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 5l-7 7 7 7"/></svg></a>
<div class="cb-title"><b>{{.Name}}</b><span id="ed-status" class="cb-status">Connecting…</span></div>
<div id="ed-peers" class="cb-peers" aria-label="People here"></div>
{{block "actions" .}}{{end}}<a class="btn small light" href="{{.Download}}" download>Download</a>
</div>
<div id="ed-banner" class="err" hidden></div>
<noscript><div class="err">The editor needs JavaScript.</div></noscript>
`

const editorBottom = `
</div>
<script type="module" src="{{.Script}}"></script>`

func (m *editorModule) handleEdit(w http.ResponseWriter, r *http.Request) {
	sess := m.h.RequireSession(w, r)
	if sess == nil {
		return
	}
	files := m.h.Files(sess.User)
	var ref *server.FileRef
	var err error
	if fid := r.URL.Query().Get("file"); fid != "" {
		n, _ := strconv.ParseInt(fid, 10, 64)
		ref, err = files.ByID(n)
	} else {
		ref, err = files.Stat(r.URL.Query().Get("path"))
	}
	if err != nil || ref == nil || !m.svc.Handles(ref.Name) {
		m.h.RenderPage(w, sess, http.StatusNotFound, server.Page{Title: m.cfg.Name, Head: m.head(),
			Err: "The file does not exist (anymore)."})
		return
	}
	name := m.stripExt(ref.Name)
	var b strings.Builder
	if err := m.edit.Execute(&b, map[string]any{
		"API": m.h.URL(m.base() + "api/"), "File": ref.ID, "CSRF": sess.CSRF, "User": sess.User.DisplayName,
		"Name": name, "Back": m.h.FilesURL(path.Dir(ref.Path)), "Download": m.h.DownloadURL(ref.Path),
		"Script": m.h.URL(m.base() + "assets/" + m.cfg.Script), "CanWrite": ref.CanWrite,
		"Prefix": strings.TrimSuffix(m.h.URL(""), "/index.php"),
	}); err != nil {
		m.h.Logf("editor template: %v", err)
	}
	m.h.RenderPage(w, sess, http.StatusOK, server.Page{Title: name, Head: m.head(), Body: template.HTML(b.String()), Full: true, CSP: m.cfg.CSP})
}
