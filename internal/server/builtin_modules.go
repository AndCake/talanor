package server

import (
	"context"
	"net/http"
	"time"
)

// The apps that ship with the server, registered as modules. WebDAV,
// CalDAV and CardDAV stay in the core (the sync clients rely on them); a
// module adds the web interface and app specific APIs on top.

type builtinModule struct {
	info ModuleInfo
	init func(s *Server, h *Host)
}

func (m *builtinModule) Info() ModuleInfo { return m.info }
func (m *builtinModule) Init(h *Host) error {
	m.init(h.s, h)
	return nil
}

func builtinModules() []Module {
	return []Module{
		&builtinModule{ModuleInfo{ID: "dashboard", Name: "Dashboard", Description: "Start page after login and behind the logo: today's events and tasks, search, new mail and chat, recent files, notifications, storage"},
			func(s *Server, h *Host) { s.dashboardModule(h) }},
		&builtinModule{ModuleInfo{ID: "files", Name: "Files", Description: "File browser in the web interface", Required: true},
			func(s *Server, h *Host) {
				h.AddNav(NavItem{Title: "Files", Icon: iconFiles, Path: "/apps/files/", Order: 10})
				s.addFilesSearch(h)
				h.Handle("/apps/files", func(w http.ResponseWriter, r *http.Request) { s.handleWebFiles(w, r, "") })
				h.Handle("/apps/files/", func(w http.ResponseWriter, r *http.Request) { s.handleWebFiles(w, r, "") })
				h.Handle("/apps/files/share", s.handleWebShare)
				h.Handle("/apps/files/trash", s.handleWebTrash)
				h.Handle("/apps/files/versions", s.handleWebVersions)
				for _, sub := range []string{"upload", "zip", "view", "folders", "new"} {
					h.Handle("/apps/files/"+sub, func(w http.ResponseWriter, r *http.Request) { s.handleWebFiles(w, r, sub) })
				}
				h.HandlePrefix("/apps/files/js/", s.handleWebAsset)
			}},
		&builtinModule{ModuleInfo{ID: "calendar", Name: "Calendar", Description: "Calendar in the web interface (CalDAV sync is always available)"},
			func(s *Server, h *Host) {
				h.AddNav(NavItem{Title: "Calendar", Icon: iconCalendar, Path: "/apps/calendar/", Order: 20})
				s.addPIMSearch(h, "calendar")
				h.Handle("/apps/calendar", s.handleWebCalendar)
				h.Handle("/apps/calendar/", s.handleWebCalendar)
				h.Handle("/apps/calendar/event", s.handleWebEvent)
				h.Handle("/apps/calendar/settings", s.handleCalSettings)
				if err := h.Migrate(bookingMigrations...); err != nil {
					h.Logf("booking pages: %v", err)
				} else {
					h.HandlePrefix("/book/", s.handleBook)
				}
				for _, sub := range []string{"import", "export"} {
					h.Handle("/apps/calendar/"+sub, func(w http.ResponseWriter, r *http.Request) { s.handleCalendarFile(w, r, sub) })
				}
			}},
		&builtinModule{ModuleInfo{ID: "contacts", Name: "Contacts", Description: "Address book in the web interface (CardDAV sync is always available)"},
			func(s *Server, h *Host) {
				h.AddNav(NavItem{Title: "Contacts", Icon: iconContacts, Path: "/apps/contacts/", Order: 30})
				s.addPIMSearch(h, "contacts")
				h.Handle("/apps/contacts", s.handleWebContacts)
				h.Handle("/apps/contacts/", s.handleWebContacts)
				h.Handle("/apps/contacts/edit", s.handleWebContactEdit)
				h.Handle("/apps/contacts/duplicates", s.handleWebContactDupes)
				for _, sub := range []string{"import", "export", "photo"} {
					h.Handle("/apps/contacts/"+sub, func(w http.ResponseWriter, r *http.Request) { s.handleContactFile(w, r, sub) })
				}
			}},
		&builtinModule{ModuleInfo{ID: "tasks", Name: "Tasks", Description: "Task lists and boards"},
			func(s *Server, h *Host) {
				h.AddNav(NavItem{Title: "Tasks", Icon: iconTasks, Path: "/apps/tasks/", Order: 40, ID: "tasks"})
				s.addPIMSearch(h, "tasks")
				h.HandlePrefix("/apps/tasks/api/", s.handleTasksAPI)
				h.Handle("/apps/tasks", func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, s.prefix+tasksURL, http.StatusMovedPermanently)
				})
				h.HandlePrefix("/apps/tasks/", s.handleTasksApp)
			}},
		&builtinModule{ModuleInfo{ID: "notes", Name: "Notes", Description: "Notes API for the Nextcloud Notes apps"},
			func(s *Server, h *Host) {
				h.HandlePrefix("/apps/notes/api/", s.handleNotes)
			}},
		&builtinModule{ModuleInfo{ID: "passwords", Name: "Passwords", Description: "Nextcloud Passwords and Bitwarden compatible password manager"},
			func(s *Server, h *Host) {
				h.AddNav(NavItem{Title: "Passwords", Icon: iconPasswords, Path: "/apps/passwords/", Order: 80})
				h.Handle(bwPrefix, func(w http.ResponseWriter, r *http.Request) { s.handleBitwarden(w, r, "") })
				h.HandlePrefix(bwPrefix+"/", func(w http.ResponseWriter, r *http.Request, rest string) {
					s.handleBitwarden(w, r, "/"+rest)
				})
				h.HandlePrefix(pwAPIPrefix, s.handlePasswordsAPI)
				h.HandlePrefix("/apps/passwords/js/", s.handleWebAsset)
				h.Handle("/apps/passwords/setup", s.handlePasswordsSetup)
				h.Handle("/apps/passwords", s.handleWebPasswords)
				h.Handle("/apps/passwords/", s.handleWebPasswords)
			}},
		&builtinModule{ModuleInfo{ID: "vault", Name: "Vault", Description: "End-to-end encrypted folder: files are encrypted in the browser with your passphrase"},
			func(s *Server, h *Host) { s.vaultModule(h) }},
		&builtinModule{ModuleInfo{ID: "search", Name: "Search", Description: "Search across files (also their text), mail, contacts, events and tasks; text index of documents"},
			func(s *Server, h *Host) { s.searchModule(h) }},
		&builtinModule{ModuleInfo{ID: "notifications", Name: "Notifications", Description: "Notification list (bell in the app bar), calendar and task reminders, notifications in the mobile apps"},
			func(s *Server, h *Host) { s.notificationsModule(h) }},
		&builtinModule{ModuleInfo{ID: "photos", Name: "Photos", Description: "Timeline, albums (shared and public) and map of your pictures and videos"},
			func(s *Server, h *Host) {
				h.AddNav(NavItem{Title: "Photos", Icon: iconPhotos, Path: "/apps/photos/", Order: 15})
				h.Handle("/apps/photos", func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, s.prefix+"/index.php/apps/photos/", http.StatusMovedPermanently)
				})
				h.Handle("/apps/photos/", s.handlePhotosApp)
				h.HandlePrefix("/apps/photos/api/", s.handlePhotosAPI)
				h.HandlePrefix("/apps/photos/js/", s.handleWebAsset)
				h.HandlePrefix("/apps/photos/public/", s.handlePublicAlbum)
				h.HandlePrefix("/apps/photos/tiles/", s.handlePhotoTile)
				h.Every(time.Hour, func(context.Context) { s.pruneTiles() })
				s.photosSettings(h)
				h.Background("index", s.photoIndexLoop)
				h.Events().Subscribe(EventFileWritten, func(ev Event) {
					if !ev.IsDir {
						s.kickPhotoIndex()
					}
				})
			}},
	}
}
