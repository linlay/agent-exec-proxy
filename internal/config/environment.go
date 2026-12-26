package config

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
)

// Only public connection settings can be imported during initialization.
// Workspaces, device grants and credentials belong to the local installation.
type Environment struct {
	ID         string     `json:"environmentId,omitempty"`
	Brand      string     `json:"brand,omitempty"`
	GatewayURL string     `json:"gatewayUrl"`
	Auth       AuthConfig `json:"auth"`
}

const ControllerName = "执行控制器"

// Local development builds set this at link time, independently of imported profiles.
var localSuffix string

func (env Environment) ProductName() string {
	if env.Brand == "" {
		return ControllerName
	}
	return env.Brand + " " + ControllerName
}

func (env Environment) BundleID() string {
	id := "com.zenmind.exec-proxy.panel"
	if env.ID != "" && env.ID != "zenmind" {
		id += "." + env.ID
	}
	return id + localSuffix
}

//go:embed env.zenmind.json
var zenMindEnvironment []byte

// The release builder can inject a validated public profile using -ldflags.
var bundledOverride string

const maxProfileSize = 64 << 10

func validateBrand(brand string) error {
	if brand != "" && (!jsonutil.ValidText(brand, 64) || strings.IndexFunc(brand, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0) {
		return errors.New("brand must be a printable display name of up to 64 characters")
	}
	return nil
}

// Read exactly one public profile into memory. Do not extract ZIP entries.
func readEnvironment(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 2*maxProfileSize {
		return nil, errors.New("expected a small environment JSON or ZIP file")
	}
	var reader io.Reader = file
	if strings.EqualFold(filepath.Ext(path), ".zip") {
		z, err := zip.NewReader(file, info.Size())
		if err != nil || len(z.File) != 1 || z.File[0].Name != "env/exec-proxy.json" || !z.File[0].Mode().IsRegular() || z.File[0].UncompressedSize64 > maxProfileSize {
			return nil, errors.New("expected a ZIP containing only env/exec-proxy.json")
		}
		entry, err := z.File[0].Open()
		if err != nil {
			return nil, err
		}
		defer entry.Close()
		reader = entry
	}
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(reader, maxProfileSize+1)); err != nil {
		return nil, err
	}
	if buf.Len() > maxProfileSize {
		return nil, errors.New("environment exceeds 64 KiB")
	}
	return buf.Bytes(), nil
}

// LoadEnvironment uses the bundled profile unless the caller explicitly
// selects a trusted JSON or ZIP file. Never discover profiles in a working directory.
func LoadEnvironment(path string) (Environment, error) {
	data := zenMindEnvironment
	if path != "" {
		var err error
		data, err = readEnvironment(path)
		if err != nil {
			return Environment{}, err
		}
	} else if bundledOverride != "" {
		var err error
		data, err = base64.RawStdEncoding.DecodeString(bundledOverride)
		if err != nil || len(data) > maxProfileSize {
			return Environment{}, errors.New("invalid bundled environment")
		}
	}
	var env Environment
	if err := jsonutil.StrictDecode(data, &env); err != nil {
		return Environment{}, fmt.Errorf("invalid environment JSON: %w", err)
	}
	if err := env.Validate(); err != nil {
		return Environment{}, err
	}
	return env, nil
}

var environmentID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

func (env *Environment) Validate() error {
	if env.ID != "" && !environmentID.MatchString(env.ID) {
		return errors.New("invalid environmentId")
	}
	if err := validateBrand(env.Brand); err != nil {
		return err
	}
	if err := validateHTTPSOrigin(env.GatewayURL, "gatewayUrl"); err != nil {
		return err
	}
	return env.Auth.applyDefaultsAndValidate()
}
