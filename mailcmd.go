package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"talanor/internal/modules/mail"
	"talanor/internal/server"
)

func mailCmd(sub string, args []string) {
	fs := flag.NewFlagSet("mail "+sub, flag.ExitOnError)
	data := fs.String("data", defaultDataDir(), "data directory")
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
	mm := mail.New().(*mail.Module)
	// Background jobs (the SMTP listener) only run in serve.
	srv, err := server.New(server.Config{DataDir: *data, Modules: []server.Module{mm}, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		log.Fatal(err)
	}
	defer srv.Close()
	if !srv.ModuleEnabled("mail") {
		log.Fatal("the mail module is disabled (talanor module enable mail)")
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
