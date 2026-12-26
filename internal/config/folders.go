package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
)

// Folder.Name is a stable path component on the wire. Never disclose Root to a peer.
type Folder struct {
	Name string `json:"name"`
	Root string `json:"root"`
}

func (w *WorkspaceConfig) AddFolder(root string) error {
	real, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(real) {
		return errors.New("请选择可访问的本地文件夹")
	}
	base := filepath.Base(real)
	if !validFolderName(base) {
		base = "folder"
	}
	name := base
	for i := 2; ; i++ {
		duplicate := false
		for _, f := range w.Folders {
			if strings.EqualFold(f.Name, name) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			break
		}
		name = fmt.Sprintf("%.56s-%d", base, i)
	}
	w.Folders = append(w.Folders, Folder{Name: name, Root: real})
	w.Root = w.Folders[0].Root
	return nil
}

func validFolderName(s string) bool {
	if !jsonutil.ValidText(s, 64) || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "@") ||
		strings.ContainsAny(s, "/:\\*?[]{}") || strings.Contains(s, "..") || strings.HasSuffix(s, ".") || s == "~" {
		return false
	}
	lower := strings.ToLower(s)
	switch lower {
	case "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa":
		return false
	}
	switch filepath.Ext(lower) {
	case ".pem", ".key", ".p12", ".pfx":
		return false
	}
	return true
}

// Folder lists opt into a file-only boundary, including for legacy gateways.
// Whole-machine channels and general shells cannot guarantee this boundary.
func (c Config) CheckFolderScope() error {
	if c.ExecEnabled() || c.DesktopEnabled() || c.Remote.SSH.Enabled || c.Remote.Browser.Enabled || c.Remote.ComputerUse.Enabled || c.Remote.Telemetry.Enabled || (c.Remote.FileTransfer.Scope != "" && c.Remote.FileTransfer.Scope != TransferScopeWorkspaceOnly) {
		return errors.New("目录访问模式只允许工作区内的文件操作和传输，请关闭命令执行、整机访问及外部传输目录")
	}
	return nil
}

func (c *Config) validateFolders(configPath string, allowMissing bool) error {
	folders := c.Workspace.Folders
	if len(folders) == 0 {
		return errors.New("workspace.folders cannot be empty")
	}
	if len(folders) > 64 {
		return errors.New("最多可共享 64 个文件夹")
	}
	if c.Workspace.Root != "" && c.Workspace.Root != folders[0].Root {
		return errors.New("workspace.root cannot override workspace.folders")
	}
	if err := c.CheckFolderScope(); err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	for i, f := range folders {
		if !validFolderName(f.Name) {
			return errors.New("invalid workspace folder name")
		}
		if err := validateCleanLocalAbsolutePath(f.Root, "workspace.folders.root"); err != nil {
			return err
		}
		if isFilesystemRoot(f.Root) {
			return errors.New("不能共享整个磁盘")
		}
		for _, other := range folders[:i] {
			if strings.EqualFold(f.Name, other.Name) {
				return errors.New("工作区别名重复")
			}
		}
		real, err := filepath.EvalSymlinks(f.Root)
		if err != nil || real != f.Root {
			if allowMissing {
				continue
			}
			return fmt.Errorf("工作区 %s 不可访问或路径发生变化，请重新选择", f.Name)
		}
		info, err := os.Stat(real)
		if err != nil || !info.IsDir() {
			if allowMissing {
				continue
			}
			return errors.New("请选择文件夹")
		}
		if pathInside(real, c.StateDir) || pathInside(c.StateDir, real) || configPath != "" && pathInside(real, configPath) || home != "" && pathInside(real, home) {
			return errors.New("不能共享个人主目录、代理配置或本地凭据目录")
		}
		for _, other := range folders[:i] {
			if allowMissing {
				if r, e := filepath.EvalSymlinks(other.Root); e != nil || r != other.Root {
					continue
				}
			}
			if pathInside(real, other.Root) || pathInside(other.Root, real) {
				return errors.New("已共享此目录或其父子目录，请选择其他文件夹")
			}
		}
	}
	// Legacy diagnostics and disk statistics use the first directory, never its parent.
	c.Workspace.Root = folders[0].Root
	return nil
}
