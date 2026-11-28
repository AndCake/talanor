// Command talanor is a small Nextcloud compatible server for the official
// Nextcloud apps: files, notes, contacts (CardDAV) and calendars (CalDAV).
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"talanor/internal/server"
)

// version is set at build time (see build.sh).
var version = "dev"

func usage() {
	fmt.Fprintf(os.Stderr, `talanor - a minimal Nextcloud compatible server (files, notes, contacts, calendars)

Usage:
  talanor serve  [-listen :8080] [-data ./data] [-tls-cert file -tls-key file | -acme] [-http :80]
                (everything else is set up in the web interface: Administration)
                -acme: HTTPS on -listen with a Let's Encrypt certificate for the
                server address (gotten and renewed automatically); -http: plain
                HTTP listener answering Let's Encrypt and redirecting to HTTPS
  talanor user add    [-data dir] [-display "Name"] [-email addr] [-password pw | -reset-link] <username>
  talanor user reset-link [-data dir] [-base-url URL] <username>
  talanor user passwd [-data dir] [-password pw] <username>
  talanor user quota  [-data dir] <username> <bytes|-1>
  talanor user del    [-data dir] [-purge] <username>
  talanor user 2fa-off [-data dir] <username>      (turn off two-factor authentication)
  talanor user promote [-data dir] <username>      (turn a chat-only member into a full account)
  talanor user admin  [-data dir] [-off] <username> (make or unmake an administrator)
  talanor user list   [-data dir]
  talanor module list|enable|disable [-data dir] [<module>]   (takes effect at the next start)
  talanor mail check [-data dir] [-probe]   (DNS records for the mail domain)
  talanor mail alias add|del|list [-data dir] [<address> [<username>]]
  talanor backup [-data dir] [-to dir] [-keep n]   (a backup now; default: the folder set in Administration → Backup)
  talanor backup list [-data dir] [<backup folder>]
  talanor backup verify <backup>                 (check one backup: database, files)
  talanor restore -from <backup> -data <new empty dir>
  talanor vault decrypt -key <.vault.json> [-out dir] <file.gnv>...   (open vault files without the server;
                passphrase asked, or $TALANOR_VAULT_PASSPHRASE)
  talanor import-nextcloud [-data dir] [-map ncuser=user,...] [-user ncuser,...] [-replace] [-dry-run] <export.json>
  talanor version

The data directory defaults to $TALANOR_DATA or ./data, the listen address to
$TALANOR_LISTEN or :8080. On a new server, open it in a browser to create the
first account (the administrator).
`)
	os.Exit(2)
}

// env reads the environment variable TALANOR_<name>, or GONEXT_<name> as it
// was called before the rename. It returns the value and the variable's name.
func env(name string) (string, string) {
	for _, p := range []string{"TALANOR_", "GONEXT_"} {
		if v := os.Getenv(p + name); v != "" {
			return v, p + name
		}
	}
	return "", ""
}

func getenv(name string) string { v, _ := env(name); return v }

func envOr(name, def string) string {
	if v := getenv(name); v != "" {
		return v
	}
	return def
}

func defaultDataDir() string { return envOr("DATA", "data") }

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Println("talanor", version)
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
	case "backup":
		backupCmd(os.Args[2:])
	case "restore":
		restoreCmd(os.Args[2:])
	case "vault":
		if len(os.Args) < 3 || os.Args[2] != "decrypt" {
			usage()
		}
		vaultDecryptCmd(os.Args[3:])
	default:
		usage()
	}
}

// legacyFlag is a setting that used to be a serve flag or environment
// variable. Given ones still work: they fix the setting (shown read only in
// the administration) and are stored, so they can be removed later.
type legacyFlag struct {
	flag, env, key, usage string // env: TALANOR_<env> (or TALANOR_<env>)
	conv                  func(string) string
}

var legacyFlags = []legacyFlag{
	{flag: "base-url", env: "BASE_URL", key: "general.base_url"},
	{flag: "name", env: "NAME", key: "general.name"},
	{flag: "rescan", key: "general.rescan"},
	{flag: "trusted-proxies", env: "TRUSTED_PROXIES", key: "general.trusted_proxies"},
	{flag: "disk-reserve", key: "general.disk_reserve"},
	{flag: "smtp-host", env: "SMTP_HOST", key: "email.smtp_host"},
	{flag: "smtp-port", key: "email.smtp_port"},
	{flag: "smtp-user", env: "SMTP_USER", key: "email.smtp_user"},
	{env: "SMTP_PASSWORD", key: "email.smtp_password"},
	{flag: "smtp-from", env: "SMTP_FROM", key: "email.smtp_from"},
	{flag: "huddle-port", env: "HUDDLE_PORT", key: "campfire.huddle_port"},
	{flag: "huddle-ip", env: "HUDDLE_IP", key: "campfire.huddle_ips"},
	{flag: "huddle-stun", env: "HUDDLE_STUN", key: "campfire.stun"},
	{flag: "mail-domain", env: "MAIL_DOMAIN", key: "mail.domain"},
	{flag: "mail-hostname", env: "MAIL_HOSTNAME", key: "mail.hostname"},
	{flag: "smtp-listen", env: "SMTP_LISTEN", key: "mail.listen"},
	{flag: "smtp-proxy-protocol", env: "SMTP_PROXY_PROTOCOL", key: "mail.proxy_protocol", conv: func(v string) string {
		if b, err := strconv.ParseBool(v); err == nil && !b {
			return "0"
		}
		return "1"
	}},
	{flag: "mail-tls-cert", env: "MAIL_TLS_CERT", key: "mail.tls_cert"},
	{flag: "mail-tls-key", env: "MAIL_TLS_KEY", key: "mail.tls_key"},
	{flag: "mail-max-size", key: "mail.max_size"},
	{flag: "mail-dnsbl", env: "MAIL_DNSBL", key: "mail.dnsbl"},
}

// legacyOverrides defines the old flags on fs; the returned function
// collects the given flags and environment variables after parsing.
func legacyOverrides(fs *flag.FlagSet) func() map[string]string {
	vals := map[string]*string{}
	for _, l := range legacyFlags {
		if l.flag != "" {
			vals[l.flag] = fs.String(l.flag, "", "deprecated: set "+l.key+" in Administration")
		}
	}
	return func() map[string]string {
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		out := map[string]string{}
		for _, l := range legacyFlags {
			v, from := "", ""
			if l.env != "" {
				v, from = env(l.env)
			}
			if l.flag != "" && set[l.flag] {
				v, from = *vals[l.flag], "-"+l.flag
			}
			if from == "" {
				continue
			}
			if l.conv != nil {
				v = l.conv(v)
			}
			out[l.key] = v
			log.Printf("note: %s fixes the setting %s; it is stored now, so you can remove it and manage the setting in Administration", from, l.key)
		}
		return out
	}
}

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", envOr("LISTEN", ":8080"), "address to listen on (host:port)")
	data := fs.String("data", defaultDataDir(), "data directory")
	cert := fs.String("tls-cert", getenv("TLS_CERT"), "TLS certificate file (enables HTTPS; usually a reverse proxy does this)")
	key := fs.String("tls-key", getenv("TLS_KEY"), "TLS key file")
	acmeOn := fs.Bool("acme", false, "serve HTTPS on -listen with a Let's Encrypt certificate for the server address (Administration → General), gotten and renewed automatically")
	httpListen := fs.String("http", "", "also listen for plain HTTP here (e.g. :80): answers Let's Encrypt's checks and redirects to HTTPS")
	overrides := legacyOverrides(fs)
	fs.Parse(args)
	if *acmeOn && *cert != "" {
		log.Fatal("use either -tls-cert/-tls-key or -acme")
	}
	if *httpListen != "" && !*acmeOn && *cert == "" {
		log.Fatal("-http redirects to HTTPS: it needs -acme or -tls-cert")
	}

	srv, err := server.New(server.Config{DataDir: *data, Modules: extraModules(), Overrides: overrides(),
		CanRestart: true, Version: version, ACME: *acmeOn})
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runCtx, cancelRun := context.WithCancel(ctx)
	go srv.Run(runCtx)

	hs := &http.Server{
		Addr:              *listen,
		Handler:           srv,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	if *acmeOn {
		if hs.TLSConfig, err = srv.TLSConfig(); err != nil {
			log.Fatal(err)
		}
	}
	scheme := "http"
	if *acmeOn || *cert != "" {
		scheme = "https"
	}
	log.Printf("talanor %s listening on %s (%s, data: %s)", version, *listen, scheme, *data)
	errc := make(chan error, 2)
	go func() {
		if scheme == "https" {
			errc <- hs.ListenAndServeTLS(*cert, *key) // no files with -acme: TLSConfig has them
		} else {
			errc <- hs.ListenAndServe()
		}
	}()
	var hs80 *http.Server
	if *httpListen != "" {
		hs80 = &http.Server{Addr: *httpListen, Handler: srv.HTTPHandler(),
			ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
		log.Printf("plain HTTP on %s (Let's Encrypt checks, redirect to HTTPS)", *httpListen)
		go func() { errc <- hs80.ListenAndServe() }()
	}
	restart := false
	select {
	case err := <-errc:
		srv.Close()
		log.Fatal(err)
	case <-ctx.Done():
	case <-srv.RestartRequested():
		restart = true
	}
	cancelRun()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	hs.Shutdown(shutdownCtx)
	if hs80 != nil {
		hs80.Shutdown(shutdownCtx)
	}
	cancel()
	srv.Close()
	if restart {
		log.Printf("restarting")
		if err := restartSelf(); err != nil {
			log.Fatalf("restart failed: %v (start the server again)", err)
		}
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
	off := fs.Bool("off", false, "user admin: take the administrator rights away")
	resetLink := fs.Bool("reset-link", false, "create the user without a password and print a link to set one")
	baseURL := fs.String("base-url", getenv("BASE_URL"), "public server URL used in reset links")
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
	case "admin":
		need(1)
		if *off {
			err = srv.RemoveFromGroup(server.AdminGroup, fs.Arg(0))
		} else {
			err = srv.AddToGroup(server.AdminGroup, fs.Arg(0))
		}
		if err != nil {
			log.Fatal(err)
		}
		if *off {
			fmt.Println("no longer an administrator")
		} else {
			fmt.Println("now an administrator")
		}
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
	mapping := fs.String("map", "", "map Nextcloud users to talanor users: ncuser=user,...")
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

func backupCmd(args []string) {
	sub := ""
	if len(args) > 0 && (args[0] == "list" || args[0] == "verify") {
		sub, args = args[0], args[1:]
	}
	if sub == "verify" {
		if len(args) != 1 {
			usage()
		}
		info, err := server.VerifyBackup(args[0])
		if err != nil {
			log.Fatalf("%s: %v", args[0], err)
		}
		fmt.Printf("%s is fine: %d accounts, %d files (%d bytes), made %s\n", info.Name, info.Users, info.Files, info.Bytes,
			time.Unix(info.Created, 0).Format("2006-01-02 15:04"))
		return
	}
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	data := fs.String("data", defaultDataDir(), "data directory")
	to := fs.String("to", "", "backup folder (default: the one set in Administration → Backup)")
	keep := fs.Int("keep", 0, "backups to keep in the folder (default: as set in Administration, or all)")
	fs.Parse(args)
	srv, err := server.New(server.Config{DataDir: *data, Logger: log.New(os.Stderr, "", 0)})
	if err != nil {
		log.Fatal(err)
	}
	defer srv.Close()
	dir := *to
	if dir == "" {
		dir = srv.Setting("backup.dir")
	}
	if sub == "list" && fs.NArg() == 1 {
		dir = fs.Arg(0)
	}
	if dir == "" {
		log.Fatal("no backup folder: give -to or set one in Administration → Backup")
	}
	if sub == "list" {
		list, err := server.ListBackups(dir)
		if err != nil {
			log.Fatal(err)
		}
		for _, b := range list {
			fmt.Printf("%s  %6d files  %12d bytes  %12d new\n", b.Name, b.Files, b.Bytes, b.Copied)
		}
		return
	}
	n := *keep
	if n == 0 && *to == "" {
		n, _ = strconv.Atoi(srv.Setting("backup.keep"))
	}
	info, err := srv.BackupTo(context.Background(), dir, n)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s: %d files, %d bytes (%d new) in %s\n", filepath.Join(dir, info.Name), info.Files, info.Bytes, info.Copied, info.Duration)
}

func restoreCmd(args []string) {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	from := fs.String("from", "", "backup to restore (a talanor-YYYYMMDD-HHMMSS folder)")
	data := fs.String("data", "", "new, empty data directory")
	fs.Parse(args)
	if *from == "" || *data == "" || fs.NArg() != 0 {
		usage()
	}
	info, err := server.RestoreBackup(*from, *data)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("restored %s (%d accounts, %d files) into %s\nstart the server with: talanor serve -data %s\n", info.Name, info.Users, info.Files, *data, *data)
}

func vaultDecryptCmd(args []string) {
	fs := flag.NewFlagSet("vault decrypt", flag.ExitOnError)
	keyFile := fs.String("key", "", "the vault's key file (.vault.json in the Vault folder)")
	outDir := fs.String("out", ".", "folder for the decrypted files")
	fs.Parse(args)
	if *keyFile == "" || fs.NArg() == 0 {
		usage()
	}
	cfg, err := os.ReadFile(*keyFile)
	if err != nil {
		log.Fatal(err)
	}
	pass := getenv("VAULT_PASSPHRASE")
	if pass == "" {
		fmt.Fprint(os.Stderr, "Vault passphrase: ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			log.Fatal(err)
		}
		pass = string(b)
	}
	dk, err := server.UnlockVault(cfg, pass)
	if err != nil {
		log.Fatal(err)
	}
	failed := false
	for _, in := range fs.Args() {
		if err := decryptOne(dk, in, *outDir); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", in, err)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
}

func decryptOne(dk []byte, in, outDir string) error {
	f, err := os.Open(in)
	if err != nil {
		return err
	}
	defer f.Close()
	h, err := server.DecryptVaultFile(dk, f, nil)
	if err != nil {
		return err
	}
	name := filepath.Base(filepath.Clean("/" + strings.ReplaceAll(h.Name, "\\", "/")))
	if name == "/" || name == "." || name == "" {
		name = filepath.Base(in) + ".out"
	}
	target := filepath.Join(outDir, name)
	if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("%s exists already", target)
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := server.DecryptVaultFile(dk, f, out); err != nil {
		out.Close()
		os.Remove(target)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if h.Mtime > 0 {
		t := time.Unix(h.Mtime, 0)
		os.Chtimes(target, t, t)
	}
	fmt.Printf("%s -> %s\n", in, target)
	return nil
}
