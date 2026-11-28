package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"talanor/internal/modules/boards"
	"talanor/internal/modules/campfire"
	"talanor/internal/modules/docs"
	"talanor/internal/modules/forms"
	"talanor/internal/modules/mail"
	"talanor/internal/modules/sheets"
	"talanor/internal/modules/slides"
	"talanor/internal/server"
)

// extraModules are the modules that are not part of the server package.
// Add new modules here. Their options come from the settings.
func extraModules() []server.Module {
	return []server.Module{docs.New(), sheets.New(), slides.New(), boards.New(), campfire.New(), mail.New(), forms.New()}
}

func moduleCmd(sub string, args []string) {
	fs := flag.NewFlagSet("module "+sub, flag.ExitOnError)
	data := fs.String("data", defaultDataDir(), "data directory")
	// Allow the module name before or after the flags.
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	fs.Parse(args)
	if name == "" && fs.NArg() > 0 {
		name = fs.Arg(0)
	}
	srv, err := server.New(server.Config{DataDir: *data, Modules: extraModules(), Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		log.Fatal(err)
	}
	defer srv.Close()
	switch sub {
	case "list":
		for _, m := range srv.Modules() {
			state := "disabled"
			if m.Enabled {
				state = "enabled"
			}
			if m.Required {
				state = "required"
			}
			fmt.Printf("%-10s %-9s %s – %s\n", m.ID, state, m.Name, m.Description)
		}
	case "enable", "disable":
		if name == "" {
			usage()
		}
		if err := srv.SetModuleEnabled(name, sub == "enable"); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		fmt.Printf("module %s %sd; restart the server to apply\n", name, sub)
	default:
		usage()
	}
}
