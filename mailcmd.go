package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"gonext/internal/modules/mail"
	"gonext/internal/server"
)

// mailFlags adds the mail options to a flag set; the returned function
// builds the options after parsing (smtpHost: the smarthost, for the SPF
// check).
func mailFlags(fs *flag.FlagSet) func(smtpHost string) mail.Options {
	domain := fs.String("mail-domain", os.Getenv("GONEXT_MAIL_DOMAIN"), "domain to receive and send mail for (enables Mail)")
	hostname := fs.String("mail-hostname", os.Getenv("GONEXT_MAIL_HOSTNAME"), "name of the MX host (default mx.<mail-domain>)")
	listen := fs.String("smtp-listen", envOr("GONEXT_SMTP_LISTEN", "127.0.0.1:2525"), "address for incoming SMTP (empty = do not receive)")
	proxy := fs.Bool("smtp-proxy-protocol", os.Getenv("GONEXT_SMTP_PROXY_PROTOCOL") != "false",
		"incoming SMTP connections come from a trusted proxy (-trusted-proxies) that sends a PROXY protocol header (HAProxy send-proxy-v2)")
	cert := fs.String("mail-tls-cert", os.Getenv("GONEXT_MAIL_TLS_CERT"), "certificate for STARTTLS on incoming SMTP (optional)")
	key := fs.String("mail-tls-key", os.Getenv("GONEXT_MAIL_TLS_KEY"), "key for -mail-tls-cert")
	maxSize := fs.Int64("mail-max-size", 25<<20, "largest message accepted or sent (bytes)")
	dnsbl := fs.String("mail-dnsbl", os.Getenv("GONEXT_MAIL_DNSBL"), "DNS block lists checked for incoming mail (comma separated zones)")
	return func(smtpHost string) mail.Options {
		o := mail.Options{Domain: *domain, Hostname: *hostname, Listen: *listen, ProxyProtocol: *proxy,
			TLSCert: *cert, TLSKey: *key, MaxSize: *maxSize, DNSBL: splitList(*dnsbl)}
		if strings.Contains(strings.ToLower(smtpHost), "smtp2go") {
			o.SPFInclude = "spf.smtp2go.com"
		}
		return o
	}
}

func mailCmd(sub string, args []string) {
	fs := flag.NewFlagSet("mail "+sub, flag.ExitOnError)
	data := fs.String("data", defaultDataDir(), "data directory")
	opts := mailFlags(fs)
	smtpHost := fs.String("smtp-host", os.Getenv("GONEXT_SMTP_HOST"), "SMTP smarthost (for the SPF check)")
	probe := fs.Bool("probe", false, "also connect to port 25 of the MX host")
	var pos []string
	// Allow positional arguments before and between flags.
	for len(args) > 0 {
		fs.Parse(args)
		args = fs.Args()
		if len(args) > 0 {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	o := opts(*smtpHost)
	o.Listen = "" // never receive from the CLI
	mm := mail.New(o).(*mail.Module)
	srv, err := server.New(server.Config{DataDir: *data, Modules: []server.Module{mm}, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		log.Fatal(err)
	}
	defer srv.Close()
	if !srv.ModuleEnabled("mail") {
		log.Fatal("the mail module is disabled (gonext module enable mail)")
	}
	switch sub {
	case "check":
		fails := 0
		for _, c := range mm.CheckDNS(context.Background(), *probe) {
			mark := map[string]string{"ok": "ok  ", "warn": "WARN", "fail": "FAIL", "info": "info"}[c.Status]
			fmt.Printf("[%s] %s\n", mark, c.Name)
			if c.Found != "" {
				fmt.Printf("       found:   %s\n", c.Found)
			}
			if c.Record != "" && c.Status != "ok" {
				fmt.Printf("       publish: %s\n", c.Record)
			}
			if c.Hint != "" {
				fmt.Printf("       %s\n", c.Hint)
			}
			if c.Status == "fail" {
				fails++
			}
		}
		if fails > 0 {
			os.Exit(1)
		}
	case "alias":
		if len(pos) == 0 {
			usage()
		}
		switch pos[0] {
		case "list":
			list, err := mm.Aliases()
			if err != nil {
				log.Fatal(err)
			}
			for _, a := range list {
				fmt.Printf("%-40s -> %s\n", a[0], a[1])
			}
		case "add":
			if len(pos) != 3 {
				usage()
			}
			if err := mm.AddAlias(pos[1], pos[2]); err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
		case "del", "delete", "rm":
			if len(pos) != 2 {
				usage()
			}
			if err := mm.DeleteAlias(pos[1]); err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
		default:
			usage()
		}
	default:
		usage()
	}
}
