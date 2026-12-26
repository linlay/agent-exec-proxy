package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

// Access is offline, including before login and after the last controller is
// revoked. Replacing the complete list makes previously granted powers visible.
func cmdAccess(args []string) int {
	if len(args) < 1 || (args[0] != "set" && args[0] != "show") {
		fmt.Fprintln(os.Stderr, "usage: agent-exec-proxy access show | access set -tools read,search,write,edit,exec|none")
		return 2
	}
	fs := flag.NewFlagSet("access "+args[0], flag.ContinueOnError)
	cfgFlag := fs.String("config", "", "config file path")
	systemScope := fs.Bool("system", false, "use system-wide config path")
	var list string
	if args[0] == "set" {
		fs.StringVar(&list, "tools", "", "complete comma-separated permission list (read,search,write,edit,exec), or none")
	}
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return 2
	}
	cfgPath, err := resolveConfigPath(*cfgFlag, *systemScope)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cfg, err := config.LoadForManagement(cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if args[0] == "set" {
		enabled := map[string]bool{}
		if list != "none" {
			for name := range strings.SplitSeq(list, ",") {
				name = strings.TrimSpace(name)
				switch name {
				case "read", "search", "write", "edit", "exec":
					enabled[name] = true
				default:
					fmt.Fprintln(os.Stderr, "-tools requires a list of read,search,write,edit,exec or none")
					return 2
				}
			}
		}
		read := enabled["read"]
		cfg.Workspace.Read.Enabled = &read
		cfg.Workspace.Search.Enabled = enabled["search"]
		cfg.Workspace.Edit.Enabled = enabled["edit"]
		cfg.Workspace.Write.Enabled = enabled["write"]
		cfg.Exec.Enabled = enabled["exec"]
		if err := config.Save(cfgPath, cfg); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintln(os.Stderr, restartNotice)
	}
	if cfg.ExecEnabled() {
		fmt.Fprintln(os.Stderr, execWarning)
	}
	return writeJSONStdout(map[string]any{
		"gatewayUrl": cfg.GatewayURL, "deviceName": cfg.DeviceName, "expectedSubject": cfg.ExpectedSubject,
		"allowedDevices": cfg.AllowedDevices, "workspace": cfg.Workspace, "exec": cfg.Exec,
		"otherRemoteCapabilitiesEnabled": cfg.WantsRemoteProtocol(),
		"searchAvailable":                workspace.NewSearcher(cfg.Workspace.Search, cfg.Workspace.Root) != nil,
	})
}

const restartNotice = "Saved configuration only. Stop the current proxy to revoke access immediately. Restart with this config to apply changes."
