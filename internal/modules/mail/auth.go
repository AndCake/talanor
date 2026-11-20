package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"blitiri.com.ar/go/spf"
	gomail "github.com/emersion/go-message/mail"
	"github.com/emersion/go-msgauth/dkim"
	"github.com/emersion/go-msgauth/dmarc"
	"golang.org/x/net/publicsuffix"
)

// verdict is the result of checking an incoming message.
type verdict struct {
	SPF        spf.Result
	DKIM       []string // "pass example.com", "fail example.org"
	DKIMPass   []string // domains with a valid signature
	DMARC      string   // pass, fail, none, temperror
	Policy     string   // the sender domain's DMARC policy
	FromDomain string
	Listed     []string // DNS block lists the client is on
	Score      float64
	Reasons    []reason // what makes up Score
	Reject     bool     // refuse the message (DMARC p=reject)
	// Aligned: SPF or DKIM confirm the From domain (DMARC style, relaxed
	// alignment), whether or not the domain publishes a DMARC record. Only
	// then do the recipient's allowed senders and contacts count.
	Aligned bool
}

// reason is one line of "Why is this in Junk?": a finding and its points.
type reason struct {
	Text   string  `json:"text"`
	Points float64 `json:"points"`
}

func (v *verdict) add(points float64, text string) {
	v.Score += points
	v.Reasons = append(v.Reasons, reason{text, points})
}

const defaultJunkScore = 4

// header is the Authentication-Results header field (RFC 8601).
func (v *verdict) header(authserv, mailFrom string) string {
	var b strings.Builder
	b.WriteString("Authentication-Results: " + authserv)
	fmt.Fprintf(&b, ";\r\n\tspf=%s smtp.mailfrom=%s", v.SPF, orNone(mailFrom))
	if len(v.DKIM) == 0 {
		b.WriteString(";\r\n\tdkim=none")
	}
	for _, d := range v.DKIM {
		res, dom, _ := strings.Cut(d, " ")
		fmt.Fprintf(&b, ";\r\n\tdkim=%s header.d=%s", res, dom)
	}
	fmt.Fprintf(&b, ";\r\n\tdmarc=%s header.from=%s", v.DMARC, orNone(v.FromDomain))
	return b.String() + "\r\n"
}

// summary is what the reader shows.
func (v *verdict) summary() string {
	s := "spf=" + string(v.SPF) + " dkim="
	if len(v.DKIMPass) > 0 {
		s += "pass"
	} else if len(v.DKIM) > 0 {
		s += "fail"
	} else {
		s += "none"
	}
	s += " dmarc=" + v.DMARC
	if len(v.Listed) > 0 {
		s += " listed=" + strings.Join(v.Listed, ",")
	}
	return s
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func domainOf(addr string) string {
	if i := strings.LastIndexByte(addr, '@'); i >= 0 {
		return strings.ToLower(strings.TrimSuffix(addr[i+1:], "."))
	}
	return ""
}

func orgDomain(d string) string {
	if o, err := publicsuffix.EffectiveTLDPlusOne(d); err == nil {
		return o
	}
	return d
}

func aligned(a, b string, mode dmarc.AlignmentMode) bool {
	if a == "" || b == "" {
		return false
	}
	if mode == dmarc.AlignmentStrict {
		return a == b
	}
	return orgDomain(a) == orgDomain(b)
}

// check runs SPF, DKIM, DMARC and the DNS block lists for a message from
// ip (HELO name helo, envelope sender mailFrom).
func (m *Module) check(ctx context.Context, ip net.IP, helo, mailFrom string, msg []byte) *verdict {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	v := &verdict{DMARC: "none"}
	lookupTXT := func(name string) ([]string, error) { return m.res.LookupTXT(ctx, name) }

	// SPF on the envelope sender (or the HELO name for bounces).
	sender := mailFrom
	if sender == "" {
		sender = "postmaster@" + helo
	}
	v.SPF, _ = spf.CheckHostWithSender(ip, helo, sender, spf.WithContext(ctx), spf.WithResolver(m.res))

	// DKIM.
	vers, err := dkim.VerifyWithOptions(bytes.NewReader(msg), &dkim.VerifyOptions{LookupTXT: lookupTXT, MaxVerifications: 5})
	if err == nil {
		for _, ver := range vers {
			d := strings.ToLower(ver.Domain)
			switch {
			case ver.Err == nil:
				v.DKIM = append(v.DKIM, "pass "+d)
				v.DKIMPass = append(v.DKIMPass, d)
			case dkim.IsTempFail(ver.Err):
				v.DKIM = append(v.DKIM, "temperror "+d)
			default:
				v.DKIM = append(v.DKIM, "fail "+d)
			}
		}
	}

	// DMARC on the header From domain.
	if e, err := readMessage(msg); err == nil {
		if from := addrList(gomail.Header{Header: e.Header}, "From"); len(from) > 0 {
			v.FromDomain = domainOf(from[0].Email)
		}
	}
	if v.FromDomain != "" {
		if v.SPF == spf.Pass && aligned(domainOf(sender), v.FromDomain, dmarc.AlignmentRelaxed) {
			v.Aligned = true
		}
		for _, d := range v.DKIMPass {
			if aligned(d, v.FromDomain, dmarc.AlignmentRelaxed) {
				v.Aligned = true
			}
		}
		rec, err := dmarc.LookupWithOptions(v.FromDomain, &dmarc.LookupOptions{LookupTXT: lookupTXT})
		policy := dmarc.Policy("")
		if errors.Is(err, dmarc.ErrNoPolicy) {
			if org := orgDomain(v.FromDomain); org != v.FromDomain {
				rec, err = dmarc.LookupWithOptions(org, &dmarc.LookupOptions{LookupTXT: lookupTXT})
				if err == nil {
					policy = rec.Policy
					if rec.SubdomainPolicy != "" {
						policy = rec.SubdomainPolicy
					}
				}
			}
		} else if err == nil {
			policy = rec.Policy
		}
		switch {
		case err == nil:
			v.Policy = string(policy)
			pass := false
			if v.SPF == spf.Pass && aligned(domainOf(sender), v.FromDomain, rec.SPFAlignment) {
				pass = true
			}
			for _, d := range v.DKIMPass {
				if aligned(d, v.FromDomain, rec.DKIMAlignment) {
					pass = true
				}
			}
			if pass {
				v.DMARC = "pass"
			} else {
				v.DMARC = "fail"
			}
		case dmarc.IsTempFail(err):
			v.DMARC = "temperror"
		}
	}

	// DNS block lists.
	if rev := reverseIP(ip); rev != "" {
		for _, zone := range m.opts.DNSBL {
			addrs, err := m.res.LookupIPAddr(ctx, rev+"."+zone)
			if err != nil {
				continue
			}
			for _, a := range addrs {
				// 127.0.0.0/8 answers mean listed; 127.255.255.x are error codes.
				if a4 := a.IP.To4(); a4 != nil && a4[0] == 127 && !(a4[1] == 255 && a4[2] == 255) {
					v.Listed = append(v.Listed, zone)
					break
				}
			}
		}
	}

	// Score.
	dom := orNone(domainOf(sender))
	switch v.SPF {
	case spf.Fail:
		v.add(3, "The sending server may not send mail for "+dom+" (SPF fail)")
	case spf.SoftFail:
		v.add(1, "The sending server is probably not allowed to send for "+dom+" (SPF soft fail)")
	}
	if v.SPF != spf.Pass && len(v.DKIMPass) == 0 {
		v.add(1, "Neither SPF nor a DKIM signature confirms the sender")
	}
	if v.DMARC == "fail" {
		switch v.Policy {
		case "reject":
			v.Reject = true
			v.add(10, "Fails the DMARC policy of "+v.FromDomain+" (reject)")
		case "quarantine":
			v.add(5, "Fails the DMARC policy of "+v.FromDomain+" (quarantine)")
		default:
			v.add(1, "Fails DMARC for "+v.FromDomain)
		}
	}
	for _, z := range v.Listed {
		v.add(5, "The sending server is on the block list "+z)
	}
	// Our own users never send through this listener; mail claiming to be
	// from our domain must at least pass DMARC (signed by the relay).
	if v.FromDomain != "" && v.FromDomain == m.opts.Domain && v.DMARC != "pass" {
		v.add(5, "Claims to come from @"+m.opts.Domain+" but was not sent through this server")
	}
	return v
}

// reverseIP is the DNS block list name of an address: 4.3.2.1 for
// 1.2.3.4, 32 reversed nibbles for IPv6. Empty for local addresses.
func reverseIP(ip net.IP) string {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
		return ""
	}
	if ip4 := ip.To4(); ip4 != nil {
		return fmt.Sprintf("%d.%d.%d.%d", ip4[3], ip4[2], ip4[1], ip4[0])
	}
	ip16 := ip.To16()
	if ip16 == nil {
		return ""
	}
	const hexd = "0123456789abcdef"
	b := make([]byte, 0, 63)
	for i := 15; i >= 0; i-- {
		if len(b) > 0 {
			b = append(b, '.')
		}
		b = append(b, hexd[ip16[i]&0xf], '.', hexd[ip16[i]>>4])
	}
	return string(b)
}
