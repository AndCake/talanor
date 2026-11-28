package mail

import (
	"errors"
	"html/template"
	"net"
	"net/http"
	"strings"

	"talanor/internal/server"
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
			{Key: "imap_listen", Label: "IMAP listen address", Default: "127.0.0.1:1143", Restart: true,
				Help: "Where mail programs (Thunderbird, phone mail apps) connect with IMAP, usually the end of a relay tunnel. They log in with the user name (or username@domain) and the password, or an app password when 2FA is on. Empty: no IMAP.",
				Validate: func(v string) error {
					if v == "" {
						return nil
					}
					_, _, err := net.SplitHostPort(v)
					return err
				}},
			{Key: "imap_tls", Label: "IMAP over TLS (IMAPS, like port 993)", Type: server.SettingBool, Restart: true,
				Help: "On: the IMAP listener speaks TLS right away with the certificate below (the relay just forwards the connection). Off: plain IMAP with STARTTLS when there is a certificate; logins without TLS are only allowed through the relay or from this machine (the relay should then terminate TLS)."},
			{Key: "imap_public", Label: "IMAP address for mail programs", Placeholder: "mail.example.com:993",
				Help: "What people enter in their mail programs (shown in Mail → Mail programs): the relay's host name and port. Port 993 is shown as SSL/TLS, 143 as STARTTLS. Empty: the MX host name and port 993.",
				Validate: func(v string) error {
					if v == "" {
						return nil
					}
					if _, _, err := imapHostPort(v); err != nil {
						return errors.New("enter a host name, optionally with a port, like mail.example.com:993")
					}
					return nil
				}},
			{Key: "submit_listen", Label: "SMTP submission listen address", Default: "127.0.0.1:1587", Restart: true,
				Help: "Where mail programs connect to send mail (usually the end of a relay tunnel; port 465 on the public side). Same login as IMAP. Empty: mail programs cannot send.",
				Validate: func(v string) error {
					if v == "" {
						return nil
					}
					_, _, err := net.SplitHostPort(v)
					return err
				}},
			{Key: "submit_tls", Label: "Submission over TLS (like port 465)", Type: server.SettingBool, Restart: true,
				Help: "Like \"IMAP over TLS\": on when talanor itself should speak TLS; off when the relay terminates TLS."},
			{Key: "submit_public", Label: "Submission address for mail programs", Placeholder: "mail.example.com:465",
				Help: "Shown in Mail → Use in other mail apps. Port 465 is shown as SSL/TLS, 587 as STARTTLS. Empty: the MX host name and port 465.",
				Validate: func(v string) error {
					if v == "" {
						return nil
					}
					if _, _, err := imapHostPort(v); err != nil {
						return errors.New("enter a host name, optionally with a port, like mail.example.com:465")
					}
					return nil
				}},
			{Key: "proxy_protocol", Label: "Connections come with a PROXY protocol header", Type: server.SettingBool, Default: "1", Restart: true,
				Help: "On when HAProxy forwards with send-proxy-v2 from a trusted proxy (General → Trusted reverse proxies), so the checks see the real client address. Applies to the SMTP and IMAP listeners."},
			{Key: "tls_cert", Label: "TLS certificate file", Restart: true, Placeholder: "/etc/letsencrypt/live/mx.example.com/fullchain.pem",
				Help: "For STARTTLS on SMTP and IMAP, and for IMAPS and submission over TLS. Optional; the file is re-read when it changes. With Let's Encrypt on (Administration → Certificates) leave it empty: the server then gets and renews a certificate for the MX host name itself (also used when these files are missing or expired)."},
			{Key: "tls_key", Label: "TLS key file", Restart: true},
			{Key: "max_size", Label: "Largest message", Type: server.SettingSize, Default: "25 MB", Restart: true},
			{Key: "dnsbl", Label: "DNS block lists", Type: server.SettingList, Restart: true, Placeholder: "zen.spamhaus.org",
				Help: "Zones checked for every sending server (IPv4 and IPv6); each listing adds 5 points to the spam score."},
			{Key: "junk_score", Label: "Junk threshold", Type: server.SettingNumber, Default: "4",
				Help: "Incoming mail with this spam score or more goes to Junk. Points come from failed sender checks (SPF, DKIM, DMARC), block lists, the recipient's blocked senders (+10), allowed senders (−10) and contacts (−5), and the filter each person trains by moving mail into and out of Junk (−2 to +4). Mail shows its points under \"Why is this in Junk?\"."},
			{Key: "greylist", Label: "Greylisting", Type: server.SettingBool, Default: "1",
				Help: "The first message from an unknown server and sender is answered \"try again later\"; real mail servers retry after a few minutes, most spam bots never do. Senders a person knows (contacts, people they wrote to, allowed senders) and servers that passed a few times are not delayed."},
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
