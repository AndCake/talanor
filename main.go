// Command gonext is a small Nextcloud compatible server for the official
// Nextcloud apps: files, notes, contacts (CardDAV) and calendars (CalDAV).
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"gonext/internal/modules/campfire"
	"gonext/internal/server"
)

// version is set at build time (see build.sh).
var version = "dev"

func usage() {
	fmt.Fprintf(os.Stderr, `gonext - a minimal Nextcloud compatible server (files, notes, contacts, calendars)

Usage:
  gonext serve  [-listen :8080] [-data ./data] [-base-url https://cloud.example.com] [-tls-cert file -tls-key file]
                [-trusted-proxies 127.0.0.1,10.0.0.0/8,... | none] [-disk-reserve bytes] [-name "Workspace name"]
                [-smtp-host host -smtp-port 587 -smtp-user user -smtp-from "Cloud <cloud@example.com>"]
                [-mail-domain example.com -smtp-listen 127.0.0.1:2525 -smtp-proxy-protocol=true ...] (see serve -h)
  gonext user add    [-data dir] [-display "Name"] [-email addr] [-password pw | -reset-link] <username>
  gonext user reset-link [-data dir] [-base-url URL] <username>
  gonext user passwd [-data dir] [-password pw] <username>
  gonext user quota  [-data dir] <username> <bytes|-1>
  gonext user del    [-data dir] [-purge] <username>
  gonext user 2fa-off [-data dir] <username>      (turn off two-factor authentication)
  gonext user promote [-data dir] <username>      (turn a chat-only member into a full account)
  gonext user list   [-data dir]
  gonext module list|enable|disable [-data dir] [<module>]   (takes effect at the next start)
  gonext mail check [-data dir] [-mail-domain d] [-probe]   (DNS records for the mail domain)
  gonext mail alias add|del|list [-data dir] [<address> [<username>]]
  gonext import-nextcloud [-data dir] [-map ncuser=user,...] [-user ncuser,...] [-replace] [-dry-run] <export.json>
  gonext version

The data directory defaults to $GONEXT_DATA or ./data. The SMTP password is
read from $GONEXT_SMTP_PASSWORD.
`)
	os.Exit(2)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	var n int
	if _, err := fmt.Sscan(os.Getenv(key), &n); err == nil {
		return n
	}
	return def
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func defaultDataDir() string {
	if d := os.Getenv("GONEXT_DATA"); d != "" {
		return d
	}
	return "data"
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Println("gonext", version)
	case "import-nextcloud":
		importNextcloud(os.Args[2:])
	case "module", "modules":
		if len(os.Args) < 3 {
			usage()
		}
		moduleCmd(os.Args[2], os.Args[3:])
	case "user":
		if len(os.Args) < 3 {
			usage()
		}
		userCmd(os.Args[2], os.Args[3:])
	case "mail":
		if len(os.Args) < 3 {
			usage()
		}
		mailCmd(os.Args[2], os.Args[3:])
	default:
		usage()
	}
}

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", ":8080", "address to listen on")
	data := fs.String("data", defaultDataDir(), "data directory")
	baseURL := fs.String("base-url", os.Getenv("GONEXT_BASE_URL"), "external URL of the server (optional, derived from requests otherwise)")
	name := fs.String("name", envOr("GONEXT_NAME", "GoNext"), "name of this workspace, shown in the app bar, the apps, emails and 2FA entries")
	cert := fs.String("tls-cert", "", "TLS certificate file (enables HTTPS)")
	key := fs.String("tls-key", "", "TLS key file")
	rescan := fs.Duration("rescan", 15*time.Minute, "interval for rescanning the data folders for external changes (0 = off)")
	smtpHost := fs.String("smtp-host", os.Getenv("GONEXT_SMTP_HOST"), "SMTP server for password reset emails (optional)")
	smtpPort := fs.Int("smtp-port", 587, "SMTP port (465 = TLS, otherwise STARTTLS)")
	smtpUser := fs.String("smtp-user", os.Getenv("GONEXT_SMTP_USER"), "SMTP user name")
	smtpFrom := fs.String("smtp-from", os.Getenv("GONEXT_SMTP_FROM"), "sender address, e.g. \"Cloud <cloud@example.com>\"")
	proxies := fs.String("trusted-proxies", envOr("GONEXT_TRUSTED_PROXIES", server.DefaultTrustedProxies),
		"reverse proxies (addresses or networks, comma separated, or \"none\") whose X-Forwarded-* headers are trusted")
	diskReserve := fs.Int64("disk-reserve", 256<<20, "free disk space (bytes) uploads must leave on the data disk (-1 = no check)")
	huddlePort := fs.Int("huddle-port", envInt("GONEXT_HUDDLE_PORT", 7882), "UDP port (and TCP fallback) for chat voice huddles (0 = no huddles)")
	huddleIP := fs.String("huddle-ip", os.Getenv("GONEXT_HUDDLE_IP"), "public IP address(es) of the server for huddles, when it is behind NAT (comma separated)")
	mailOpts := mailFlags(fs)
	huddleSTUN := fs.String("huddle-stun", envOr("GONEXT_HUDDLE_STUN", "stun:stun.l.google.com:19302"), "STUN servers for huddles (comma separated, or \"none\")")
	fs.Parse(args)
	cf := campfire.Options{HuddleIPs: splitList(*huddleIP), STUN: splitList(*huddleSTUN)}
	if *huddlePort > 0 {
		cf.HuddleListen = fmt.Sprintf(":%d", *huddlePort)
	}
	if *huddleSTUN == "none" {
		cf.STUN = nil
	}
	trusted, err := server.ParseTrustedProxies(*proxies)
	if err != nil {
		log.Fatal(err)
	}
	if *baseURL == "" {
		log.Printf("note: -base-url is not set; the server address is taken from each request, and password reset emails are off")
	}

	srv, err := server.New(server.Config{DataDir: *data, BaseURL: *baseURL, Name: *name, RescanInterval: *rescan, TrustedProxies: trusted,
		Modules: extraModules(moduleOptions{campfire: cf, mail: mailOpts(*smtpHost)}), DiskReserve: *diskReserve,
		SMTP: server.SMTPConfig{Host: *smtpHost, Port: *smtpPort, User: *smtpUser, Password: os.Getenv("GONEXT_SMTP_PASSWORD"), From: *smtpFrom}})
	if err != nil {
		log.Fatal(err)
	}
	defer srv.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go srv.Run(ctx)

	hs := &http.Server{
		Addr:              *listen,
		Handler:           srv,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		hs.Shutdown(shutdownCtx)
	}()

	log.Printf("gonext %s listening on %s (data: %s)", version, *listen, *data)
	if *cert != "" {
		err = hs.ListenAndServeTLS(*cert, *key)
	} else {
		err = hs.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func readPassword(prompt string) string {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt)
		pw, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprint(os.Stderr, "Repeat password: ")
		pw2, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			log.Fatal(err)
		}
		if string(pw) != string(pw2) {
			log.Fatal("passwords do not match")
		}
		return string(pw)
	}
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimRight(line, "\r\n")
}

func userCmd(sub string, args []string) {
	fs := flag.NewFlagSet("user "+sub, flag.ExitOnError)
	data := fs.String("data", defaultDataDir(), "data directory")
	display := fs.String("display", "", "display name")
	email := fs.String("email", "", "email address")
	password := fs.String("password", "", "password (prompted for when omitted)")
	purge := fs.Bool("purge", false, "also delete the user's files")
	resetLink := fs.Bool("reset-link", false, "create the user without a password and print a link to set one")
	baseURL := fs.String("base-url", os.Getenv("GONEXT_BASE_URL"), "public server URL used in reset links")
	fs.Parse(args)

	srv, err := server.New(server.Config{DataDir: *data, Logger: log.New(os.Stderr, "", 0)})
	if err != nil {
		log.Fatal(err)
	}
	defer srv.Close()

	need := func(n int) {
		if fs.NArg() != n {
			usage()
		}
	}
	switch sub {
	case "add":
		need(1)
		pw := *password
		if *resetLink {
			pw = randomPassword() // unusable until the user sets one via the link
		} else if pw == "" {
			pw = readPassword("Password: ")
		}
		u, err := srv.CreateUser(fs.Arg(0), pw, *display, *email)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("created user %s\n", u.Username)
		if *resetLink {
			printResetLink(srv, u.Username, *baseURL)
		}
	case "reset-link":
		need(1)
		printResetLink(srv, fs.Arg(0), *baseURL)
	case "passwd":
		need(1)
		pw := *password
		if pw == "" {
			pw = readPassword("New password: ")
		}
		if err := srv.SetPassword(fs.Arg(0), pw); err != nil {
			log.Fatal(err)
		}
		if *display != "" || *email != "" {
			srv.UpdateUser(fs.Arg(0), *display, *email, nil)
		}
		fmt.Println("password updated")
	case "quota":
		need(2)
		var q int64
		if _, err := fmt.Sscan(fs.Arg(1), &q); err != nil {
			log.Fatal("invalid quota")
		}
		if q < 0 {
			q = -3
		}
		if err := srv.UpdateUser(fs.Arg(0), "", "", &q); err != nil {
			log.Fatal(err)
		}
		fmt.Println("quota updated")
	case "2fa-off":
		need(1)
		if err := srv.DisableTOTP(fs.Arg(0)); err != nil {
			log.Fatal(err)
		}
		fmt.Println("two-factor authentication turned off")
	case "promote":
		need(1)
		if err := srv.PromoteUser(fs.Arg(0)); err != nil {
			log.Fatal(err)
		}
		fmt.Println("the account now has files, calendar and contacts")
	case "del":
		need(1)
		if err := srv.DeleteUser(fs.Arg(0), *purge); err != nil {
			log.Fatal(err)
		}
		fmt.Println("user deleted")
	case "list":
		users, err := srv.ListUsers()
		if err != nil {
			log.Fatal(err)
		}
		for _, u := range users {
			kind := ""
			if u.Limited {
				kind = "\t(chat-only member)"
			}
			fmt.Printf("%s\t%s\t%s%s\n", u.Username, u.DisplayName, u.Email, kind)
		}
	default:
		usage()
	}
}

func randomPassword() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		log.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func printResetLink(srv *server.Server, username, baseURL string) {
	link, err := srv.ResetLink(username, baseURL)
	if err != nil {
		log.Fatal(err)
	}
	if !strings.HasPrefix(link, "http") {
		fmt.Println("Password link (put your server address in front, or use -base-url):")
	} else {
		fmt.Println("Password link (valid for 7 days, works once):")
	}
	fmt.Println(link)
}

// importNextcloud loads calendars and address books exported with
// scripts/nextcloud-dav-export.php.
func importNextcloud(args []string) {
	fs := flag.NewFlagSet("import-nextcloud", flag.ExitOnError)
	data := fs.String("data", defaultDataDir(), "data directory")
	mapping := fs.String("map", "", "map Nextcloud users to gonext users: ncuser=user,...")
	users := fs.String("user", "", "only import these Nextcloud users (comma separated)")
	replace := fs.Bool("replace", false, "overwrite calendars / address books that already have entries on this server")
	dryRun := fs.Bool("dry-run", false, "only show what would be imported")
	fs.Parse(args)
	if fs.NArg() != 1 {
		usage()
	}
	opt := server.NCImportOptions{UserMap: map[string]string{}, Replace: *replace, DryRun: *dryRun,
		Log: func(format string, a ...any) { fmt.Printf(format+"\n", a...) }}
	for _, m := range strings.Split(*mapping, ",") {
		if m = strings.TrimSpace(m); m == "" {
			continue
		}
		from, to, ok := strings.Cut(m, "=")
		if !ok {
			log.Fatalf("invalid -map entry %q (expected ncuser=user)", m)
		}
		opt.UserMap[strings.TrimSpace(from)] = strings.TrimSpace(to)
	}
	for _, u := range strings.Split(*users, ",") {
		if u = strings.TrimSpace(u); u != "" {
			opt.Users = append(opt.Users, u)
		}
	}
	f, err := os.Open(fs.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	srv, err := server.New(server.Config{DataDir: *data, Logger: log.New(os.Stderr, "", 0)})
	if err != nil {
		log.Fatal(err)
	}
	defer srv.Close()
	if err := srv.ImportNextcloud(f, opt); err != nil {
		log.Fatal(err)
	}
	if *dryRun {
		fmt.Println("Dry run: nothing was changed.")
	}
}
