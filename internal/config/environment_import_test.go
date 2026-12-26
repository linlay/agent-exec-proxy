package config

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestImportPublicEnvironment(t *testing.T) {
	env, err := LoadEnvironment("")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "profile.zip")
	for _, tc := range []struct {
		name         string
		payload      []byte
		extra, valid bool
	}{
		{"env/exec-proxy.json", zenMindEnvironment, false, true},
		{"env/exec-proxy.json", zenMindEnvironment, true, false},
		{"../env/exec-proxy.json", zenMindEnvironment, false, false},
		{"env/exec-proxy.json", bytes.Repeat([]byte(" "), maxProfileSize+1), false, false},
		{"env/exec-proxy.json", bytes.Replace(zenMindEnvironment, []byte(`"auth": {`), []byte(`"auth": {"clientSecret":"forbidden",`), 1), false, false},
		{"env/exec-proxy.json", bytes.Replace(zenMindEnvironment, []byte(`"ZenMind"`), []byte(`"unsafe\nname"`), 1), false, false},
	} {
		var buf bytes.Buffer
		wr := zip.NewWriter(&buf)
		f, err := wr.Create(tc.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(tc.payload); err != nil {
			t.Fatal(err)
		}
		if tc.extra {
			if _, err := wr.Create("extra"); err != nil {
				t.Fatal(err)
			}
		}
		if err := wr.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := LoadEnvironment(path)
		if (err == nil) != tc.valid || tc.valid && got != env {
			t.Fatalf("%s: valid=%t, err=%v", tc.name, tc.valid, err)
		}
	}
}
