package main

import (
	"fmt"
	"os"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printUsage(os.Stderr)
		return 2
	}
	switch args[0] {
	case "init":
		return cmdInit(args[1:])
	case "login":
		return cmdLogin(args[1:])
	case "logout":
		return cmdLogout(args[1:])
	case "whoami":
		return cmdWhoami(args[1:])
	case "access":
		return cmdAccess(args[1:])
	case "devices":
		return cmdDevices(args[1:])
	case "grant":
		return cmdGrant(args[1:])
	case "sessions":
		return cmdSessions(args[1:])
	case "kick":
		return cmdKick(args[1:])
	case "audit":
		return cmdAudit(args[1:])
	case "check":
		return cmdCheck(args[1:])
	case "doctor":
		return cmdDoctor(args[1:])
	case "service":
		return cmdService(args[1:])
	case "serve":
		return cmdServe(args[1:])
	case "status":
		return cmdStatus(args[1:])
	case "version", "-v", "--version":
		return cmdVersion(args[1:])
	case "help", "-h", "--help":
		printUsage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		printUsage(os.Stderr)
		return 2
	}
}

func printUsage(w *os.File) {
	fmt.Fprintln(w, `Usage: agent-exec-proxy <command> [flags]

Commands:
  init       Initialize a workspace and private state (optional -env profile.json)
  login      Sign in with the configured provider (browser by default, -manual or configured -device)
  logout     Revoke refresh token (if configured) and clear local credentials
  whoami     Display current authenticated account and token status
  devices    Manage authorized controller devices (list | allow | revoke)
  access     Show or replace workspace tool permissions (show | set -tools ...)
  grant      Manage time-bounded remote capability grants (list | add | revoke)
  sessions   List live remote sessions from the running local proxy daemon
  kick       Emergency kill-switch to immediately terminate active remote sessions
  audit      Inspect sanitized local remote access audit log
  check      Validate configuration and workspace boundaries offline
  doctor     Run full local diagnostics (config, auth, shell, sandbox, remote, service)
  service    Manage OS background service (install | uninstall | start | stop | restart | status)
  serve      Run the execution proxy (foreground or Windows Service)
  status     Show combined proxy configuration, identity, and service status
  version    Show version, build metadata, and supported Link protocols`)
}
