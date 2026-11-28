package mail

import (
	"bufio"
	"context"
	"net"
	"strings"
	"time"
)

// Check is one line of the DNS / setup check.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`           // ok, warn, fail, info
	Record string `json:"record,omitempty"` // what to publish ("example.com. MX 10 mx.example.com.")
	Found  string `json:"found,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

// CheckDNS checks the records the mail domain needs. probe also connects
// to port 25 of the MX host and looks for this server's greeting.
func (m *Module) CheckDNS(ctx context.Context, probe bool) []Check {
	d, host := m.opts.Domain, m.opts.Hostname
	if d == "" {
		return []Check{{Name: "Mail domain", Status: "fail", Hint: "Set the mail domain in Administration → Mail and restart."}}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var out []Check

	// MX
	c := Check{Name: "MX record", Record: d + ". MX 10 " + host + "."}
	if mxs, err := m.res.LookupMX(ctx, d); err != nil || len(mxs) == 0 {
		c.Status, c.Hint = "fail", "Other servers cannot find where to deliver mail for "+d+"."
	} else {
		var names []string
		ok := false
		for _, mx := range mxs {
			n := strings.ToLower(strings.TrimSuffix(mx.Host, "."))
			names = append(names, n)
			if n == host {
				ok = true
			}
		}
		c.Found = strings.Join(names, ", ")
		if ok {
			c.Status = "ok"
			if len(mxs) > 1 {
				c.Status, c.Hint = "warn", "There are other MX hosts; mail sent to them will not reach this server."
			}
		} else {
			c.Status, c.Hint = "fail", "The MX record does not point to "+host+"."
		}
	}
	out = append(out, c)

	// Address of the MX host
	c = Check{Name: "Address of " + host, Record: host + ". A <public IP of the relay (VPS)>"}
	if addrs, err := m.res.LookupIPAddr(ctx, host); err != nil || len(addrs) == 0 {
		c.Status, c.Hint = "fail", "The MX host has no address."
	} else {
		var ips []string
		for _, a := range addrs {
			ips = append(ips, a.IP.String())
		}
		c.Status, c.Found = "ok", strings.Join(ips, ", ")
	}
	out = append(out, c)

	// SPF
	want := "v=spf1 include:<SPF domain of your SMTP relay> -all"
	spfInclude := m.spfInclude()
	if spfInclude != "" {
		want = "v=spf1 include:" + spfInclude + " -all"
	}
	c = Check{Name: "SPF", Record: d + ". TXT \"" + want + "\""}
	txts, _ := m.res.LookupTXT(ctx, d)
	var spfs []string
	for _, t := range txts {
		if strings.HasPrefix(strings.ToLower(t), "v=spf1") {
			spfs = append(spfs, t)
		}
	}
	switch {
	case len(spfs) == 0:
		c.Status, c.Hint = "fail", "Without SPF, your mail is likely to end up as spam."
	case len(spfs) > 1:
		c.Status, c.Found, c.Hint = "fail", strings.Join(spfs, " | "), "There must be exactly one SPF record; merge them."
	default:
		c.Found, c.Status = spfs[0], "ok"
		if spfInclude != "" && !strings.Contains(strings.ToLower(spfs[0]), "include:"+strings.ToLower(spfInclude)) {
			c.Status, c.Hint = "warn", "The SPF record does not allow the SMTP relay ("+spfInclude+")."
		}
	}
	out = append(out, c)

	// DKIM is done by the smarthost.
	out = append(out, Check{Name: "DKIM", Status: "info",
		Hint: "Outgoing mail is signed by the SMTP relay: verify " + d + " as a sender domain there and publish the DKIM records it shows (for smtp2go: Sending → Verified Senders)."})

	// DMARC
	c = Check{Name: "DMARC", Record: "_dmarc." + d + ". TXT \"v=DMARC1; p=quarantine; adkim=r; aspf=r\""}
	txts, _ = m.res.LookupTXT(ctx, "_dmarc."+d)
	c.Status, c.Hint = "warn", "Without DMARC, others can easily send mail in your name; big providers also trust you less."
	for _, t := range txts {
		if strings.HasPrefix(strings.ToUpper(t), "V=DMARC1") {
			c.Found, c.Status, c.Hint = t, "ok", ""
			if strings.Contains(strings.ReplaceAll(strings.ToLower(t), " ", ""), "p=none") {
				c.Status, c.Hint = "warn", "p=none only monitors; switch to p=quarantine once mail flows."
			}
		}
	}
	out = append(out, c)

	// postmaster@ should exist (RFC 5321).
	c = Check{Name: "postmaster@" + d}
	if _, err := m.resolve("postmaster@" + d); err == nil {
		c.Status = "ok"
	} else {
		c.Status, c.Hint = "warn", "Other mail servers expect postmaster@ to work: talanor mail alias add postmaster@"+d+" <user>"
	}
	out = append(out, c)

	if probe {
		c = Check{Name: "Port 25 of " + host}
		conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(host, "25"))
		if err != nil {
			c.Status, c.Hint = "fail", "Cannot connect: "+err.Error()
		} else {
			conn.SetDeadline(time.Now().Add(15 * time.Second))
			line, _ := bufio.NewReader(conn).ReadString('\n')
			conn.Close()
			line = strings.TrimSpace(line)
			c.Found = line
			switch {
			case strings.HasPrefix(line, "220") && strings.Contains(strings.ToLower(line), host):
				c.Status = "ok"
			case line == "":
				c.Status, c.Hint = "fail", "Connected, but no greeting: is the tunnel to this server up?"
			default:
				c.Status, c.Hint = "warn", "Something answers, but it does not look like this server."
			}
		}
		out = append(out, c)
	}
	return out
}
