// Package service manages platform-native background services:
// launchd on macOS, systemd on Linux, and Windows Service Control Manager on Windows.
package service

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

const (
	DarwinLabel        = "com.zenmind.exec-proxy"
	LinuxUnitName      = "agent-exec-proxy.service"
	WindowsServiceName = "ZenMindExecProxy"
	WindowsDescription = "通过设备网关连接已授权的工作区。"
)

func displayName() string {
	env, err := config.LoadEnvironment("")
	if err != nil {
		return config.ControllerName
	}
	return env.ProductName()
}

type Spec struct {
	BinaryPath  string
	ConfigPath  string
	LogDir      string
	SystemScope bool
}

type StatusInfo struct {
	Backend   string `json:"backend"`
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	UnitPath  string `json:"unitPath,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// RenderLaunchdPlist renders a macOS launchd plist for LaunchAgent or LaunchDaemon.
func RenderLaunchdPlist(spec Spec) (string, error) {
	if spec.BinaryPath == "" || spec.ConfigPath == "" {
		return "", fmt.Errorf("binaryPath and configPath are required")
	}
	stdoutLog := filepath.Join(spec.LogDir, "stdout.log")
	stderrLog := filepath.Join(spec.LogDir, "stderr.log")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	writePlistKeyString(&b, "Label", DarwinLabel)
	b.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	writePlistArrayString(&b, spec.BinaryPath)
	writePlistArrayString(&b, "serve")
	writePlistArrayString(&b, "-config")
	writePlistArrayString(&b, spec.ConfigPath)
	b.WriteString("  </array>\n")
	b.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
	b.WriteString("  <key>KeepAlive</key>\n  <true/>\n")
	if spec.LogDir != "" {
		writePlistKeyString(&b, "StandardOutPath", stdoutLog)
		writePlistKeyString(&b, "StandardErrorPath", stderrLog)
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.String(), nil
}

func writePlistKeyString(b *strings.Builder, key, val string) {
	b.WriteString("  <key>")
	b.WriteString(xmlEscape(key))
	b.WriteString("</key>\n  <string>")
	b.WriteString(xmlEscape(val))
	b.WriteString("</string>\n")
}

func writePlistArrayString(b *strings.Builder, val string) {
	b.WriteString("    <string>")
	b.WriteString(xmlEscape(val))
	b.WriteString("</string>\n")
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// RenderSystemdUnit renders a Linux systemd unit for system or user scope.
func RenderSystemdUnit(spec Spec) (string, error) {
	if spec.BinaryPath == "" || spec.ConfigPath == "" {
		return "", fmt.Errorf("binaryPath and configPath are required")
	}
	wantedBy := "default.target"
	after := "network-online.target"
	if spec.SystemScope {
		wantedBy = "multi-user.target"
	}
	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=%s\n", strings.ReplaceAll(displayName(), "%", "%%"))
	fmt.Fprintf(&b, "After=%s\n", after)
	if spec.SystemScope {
		b.WriteString("Wants=network-online.target\n")
	}
	b.WriteString("\n[Service]\n")
	b.WriteString("Type=simple\n")
	if spec.SystemScope {
		b.WriteString("User=agent-exec-proxy\nStateDirectory=agent-exec-proxy\nStateDirectoryMode=0700\n")
	}
	fmt.Fprintf(&b, "ExecStart=%s serve -config %s\n", systemdQuote(spec.BinaryPath), systemdQuote(spec.ConfigPath))
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=5\n")
	b.WriteString("NoNewPrivileges=yes\n")
	b.WriteString("PrivateTmp=yes\n")
	b.WriteString("\n[Install]\n")
	fmt.Fprintf(&b, "WantedBy=%s\n", wantedBy)
	return b.String(), nil
}

func systemdQuote(s string) string {
	repl := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`)
	return `"` + repl.Replace(s) + `"`
}

// RunIfWindowsService delegates execution to Windows SCM when launched as a Windows Service.
func RunIfWindowsService(run func(context.Context) error) (bool, error) {
	return runIfWindowsService(run)
}
