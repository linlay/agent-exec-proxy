package state

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestAtomicAndPrivateWrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "secrets", "cred.json")
	if err := WritePrivateFile(target, []byte(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != `{"ok":true}` {
		t.Fatalf("read back: %q %v", got, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(target)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 file perm, got %v %v", info.Mode().Perm(), err)
		}
		dirInfo, err := os.Stat(filepath.Dir(target))
		if err != nil || dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("expected 0700 dir perm, got %v %v", dirInfo.Mode().Perm(), err)
		}
	}
	if err := WritePrivateFile(target, []byte(`{"ok":2}`)); err != nil {
		t.Fatal(err)
	}
	got, err = os.ReadFile(target)
	if err != nil || string(got) != `{"ok":2}` {
		t.Fatalf("overwrite read back: %q %v", got, err)
	}
}

func TestSingleInstanceLock(t *testing.T) {
	dir := t.TempDir()
	first, err := AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := AcquireLock(dir); !errors.Is(err, ErrAlreadyRunning) {
		if second != nil {
			_ = second.Close()
		}
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	reacquired, err := AcquireLock(dir)
	if err != nil {
		t.Fatalf("expected lock reacquire after close: %v", err)
	}
	_ = reacquired.Close()
}

func TestRegistrationStore(t *testing.T) {
	store := NewRegistrationStore(t.TempDir())
	gw := "https://gateway.example.com"
	r, err := store.LoadOrInit(gw, "user-1")
	if err != nil || r.RequestID == "" || r.DeviceID != "" {
		t.Fatalf("unexpected initial registration: %+v %v", r, err)
	}
	same, err := store.LoadOrInit(gw, "user-1")
	if err != nil || same != r {
		t.Fatalf("pending registration not preserved: %+v vs %+v (%v)", same, r, err)
	}
	r.DeviceID = "2b"
	if err := store.Save(gw, "user-1", r); err != nil {
		t.Fatal(err)
	}
	saved, err := store.LoadOrInit(gw, "user-1")
	if err != nil || saved != r {
		t.Fatalf("committed registration lost: %+v %v", saved, err)
	}
	other, err := store.LoadOrInit(gw, "user-2")
	if err != nil || other.DeviceID != "" || other.RequestID == r.RequestID {
		t.Fatalf("subject state leaked: %+v %v", other, err)
	}
	if err := os.WriteFile(store.FilePath(gw, "user-1"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadOrInit(gw, "user-1"); err == nil {
		t.Fatal("accepted corrupted registration file")
	}
}
