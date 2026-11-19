package mail

import (
	"errors"
	"html/template"
	"net"
	"net/http"
	"strings"

	"gonext/internal/server"
)

// The Mail page of the administration: settings, aliases and the DNS check.

func (m *Module) addSettings() {
	m.h.AddSettings(server.SettingsSection{
		Title: "Mail", Order: 110,
		Description: "Email addresses @your domain for every full account. Mail arrives over SMTP (usually through a relay on a VPS, see scripts/mail-relay) and goes out through the SMTP server of \"Outgoing email\".",
		Fields: []server.SettingField{
			{Key: "domain", Label: "Mail domain", Placeholder: "example.com", Restart: true,
				Help: "Every full account receives username@domain. Empty: Mail is off.",
				Validate: func(v string) error {
					if v != "" && (strings.ContainsAny(v, "@ /:") || !strings.Contains(v, ".")) {
						return errors.New("enter a domain like example.com")
					}
					return nil
				}},
			{Key: "hostname", Label: "MX host name", Placeholder: "mx.example.com", Restart: true,
				Help: "Name of the host the MX record points to (greeting, certificate). Empty: mx.<domain>."},
			{Key: "listen", Label: "SMTP listen address", Default: "127.0.0.1:2525", Restart: true,
				Help: "Where incoming SMTP connections arrive (the end of the relay tunnel). Empty: receive nothing.",
				Validate: func(v string) error {
					if v == "" {
						return nil
					}
					_, _, err := net.SplitHostPort(v)
					return err
				}},
			{Key: "proxy_protocol", Label: "Connections come with a PROXY protocol header", Type: server.SettingBool, Default: "1", Restart: true,
				Help: "On when HAProxy forwards with send-proxy-v2 from a trusted proxy (General → Trusted reverse proxies), so the checks see the real sender address."},
			{Key: "tls_cert", Label: "STARTTLS certificate file", Restart: true, Placeholder: "/etc/letsencrypt/live/mx.example.com/fullchain.pem",
				Help: "Optional; the file is re-read when it changes."},
			{Key: "tls_key", Label: "STARTTLS key file", Restart: true},
			{Key: "max_size", Label: "Largest message", Type: server.SettingSize, Default: "25 MB", Restart: true},
			{Key: "dnsbl", Label: "DNS block lists", Type: server.SettingList, Restart: true, Placeholder: "zen.spamhaus.org",
				Help: "Zones checked for every sending server; listed senders go to Junk."},
		},
		Extra:  m.adminExtra,
		Action: m.adminAction,
	})
}

func (m *Module) adminAction(r *http.Request, sess *server.Session, action string) (string, error) {
	switch action {
	case "alias-add":
		if err := m.AddAlias(r.FormValue("address"), r.FormValue("user")); err != nil {
			return "", err
		}
		return "The alias was added.", nil
	case "alias-del":
		if err := m.DeleteAlias(r.FormValue("address")); err != nil {
			return "", err
		}
		return "The alias was removed.", nil
	}
	return "", errors.New("unknown action")
}

var adminTmpl = template.Must(template.New("").Parse(`
<div class="card"><h2>Aliases</h2>
<p class="muted">More addresses that deliver to an account, like info@ or postmaster@.</p>
<table>{{range .Aliases}}<tr><td class="n"><b>{{index . 0}}</b> → {{index . 1}}</td>
<td class="r"><form method="post"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="action" value="alias-del"><input type="hidden" name="address" value="{{index . 0}}"><button class="btn small light">Remove</button></form></td></tr>
{{else}}<tr><td class="muted">No aliases.</td></tr>{{end}}</table>
<form method="post" class="row" style="margin-top:12px"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="alias-add">
<input type="text" name="address" placeholder="info{{if .Domain}} (@{{.Domain}}){{end}}" required style="flex:1;min-width:160px">
<select name="user">{{range .Users}}<option value="{{.Username}}">{{.DisplayName}} ({{.Username}})</option>{{end}}</select>
<button class="btn">Add alias</button></form></div>
<div class="card"><h2>DNS records</h2>
{{if not .Domain}}<p class="muted">Set the mail domain and restart to check the DNS records.</p>
{{else if .Checks}}<table>{{range .Checks}}<tr><td style="width:56px"><span class="flag" style="{{if eq .Status "ok"}}background:#2f7d32;color:#fff{{else if eq .Status "fail"}}background:#c62828;color:#fff{{else if eq .Status "warn"}}background:#b26a00;color:#fff{{end}}">{{.Status}}</span></td>
<td class="n"><b>{{.Name}}</b>{{if .Found}}<div class="muted">found: <code>{{.Found}}</code></div>{{end}}{{if and .Record (ne .Status "ok")}}<div class="muted">publish: <code>{{.Record}}</code></div>{{end}}{{if .Hint}}<div class="muted">{{.Hint}}</div>{{end}}</td></tr>{{end}}</table>
<p><a class="btn light" href="?check=1">Check again</a> <a class="btn light" href="?check=probe">Check with a test connection to port 25</a></p>
{{else}}<p class="muted">Checks MX, SPF, DMARC and the MX host for @{{.Domain}}.</p>
<p><a class="btn light" href="?check=1">Check DNS records</a> <a class="btn light" href="?check=probe">Check with a test connection to port 25</a></p>{{end}}
</div>`))

func (m *Module) adminExtra(r *http.Request, sess *server.Session) template.HTML {
	data := map[string]any{"CSRF": sess.CSRF, "Domain": m.opts.Domain}
	data["Aliases"], _ = m.Aliases()
	var users []*server.User
	all, _ := m.h.Users()
	for _, u := range all {
		if !u.Limited {
			users = append(users, u)
		}
	}
	data["Users"] = users
	if c := r.URL.Query().Get("check"); c != "" && m.opts.Domain != "" {
		data["Checks"] = m.CheckDNS(r.Context(), c == "probe")
	}
	var b strings.Builder
	if err := adminTmpl.Execute(&b, data); err != nil {
		m.h.Logf("admin page: %v", err)
	}
	return template.HTML(b.String())
}
