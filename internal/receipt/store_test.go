package receipt

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

func sampleKey(callID string) Key {
	return Key{
		GatewayURL:   "https://gateway.example.com",
		Subject:      "user-1",
		SourceDevice: "1a",
		TargetDevice: "2b",
		WorkspaceID:  "demo",
		RunID:        "run-1",
		ToolCallID:   callID,
	}
}

func TestReceiptIdempotencyConflictRestartAndExpiry(t *testing.T) {
	dir := t.TempDir()
	now := time.Unix(1_700_000_000, 0)
	clock := func() time.Time { return now }

	store, err := NewFileStore(dir, time.Hour, clock)
	if err != nil {
		t.Fatal(err)
	}
	key := sampleKey("call-1")

	// 1. Begin -> concurrent duplicate waits and shares the single result.
	lease, existing, err := store.Begin(t.Context(), key, "file_write", "args-hash-a")
	if err != nil || lease == nil || existing != nil {
		t.Fatalf("expected fresh lease, got lease=%v existing=%v err=%v", lease, existing, err)
	}

	var wg sync.WaitGroup
	var joined *Record
	var joinErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		var l *Lease
		l, joined, joinErr = store.Begin(t.Context(), key, "file_write", "args-hash-a")
		if l != nil {
			t.Errorf("concurrent duplicate got second lease")
		}
	}()

	// Different args while running -> immediate ErrConflict.
	if _, _, err := store.Begin(t.Context(), key, "file_write", "args-hash-b"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for different args, got %v", err)
	}

	time.Sleep(20 * time.Millisecond)
	doneRec, err := lease.Finish(StatusCompleted, json.RawMessage(`{"ok":true}`), "")
	if err != nil || doneRec.Status != StatusCompleted {
		t.Fatalf("finish failed: %+v %v", doneRec, err)
	}
	wg.Wait()
	if joinErr != nil || joined == nil || string(joined.Payload) != `{"ok":true}` {
		t.Fatalf("concurrent waiter got bad result: %+v %v", joined, joinErr)
	}

	// 2. Subsequent duplicate call returns persisted record without re-executing.
	lease2, replay, err := store.Begin(t.Context(), key, "file_write", "args-hash-a")
	if err != nil || lease2 != nil || replay == nil || replay.Status != StatusCompleted {
		t.Fatalf("expected persisted replay, got lease=%v replay=%+v err=%v", lease2, replay, err)
	}

	// 3. Different args after completion -> ErrConflict.
	if _, _, err := store.Begin(t.Context(), key, "file_write", "args-hash-other"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict after completion, got %v", err)
	}

	// 4. Crash recovery: start a second call, never Finish(), reopen store -> must be marked unknown!
	key2 := sampleKey("call-crash")
	if l, _, err := store.Begin(t.Context(), key2, "bash", "args-hash-c"); err != nil || l == nil {
		t.Fatalf("begin crash call failed: %v", err)
	}
	restarted, err := NewFileStore(dir, time.Hour, clock)
	if err != nil {
		t.Fatal(err)
	}
	rec, found, err := restarted.Lookup(key2)
	if err != nil || !found || rec.Status != StatusUnknown {
		t.Fatalf("expected interrupted call to be unknown after restart, got found=%t rec=%+v err=%v", found, rec, err)
	}
	lCrash, replayCrash, err := restarted.Begin(t.Context(), key2, "bash", "args-hash-c")
	if err != nil || lCrash != nil || replayCrash == nil || replayCrash.Status != StatusUnknown {
		t.Fatalf("expected unknown replay without re-running: lease=%v rec=%+v err=%v", lCrash, replayCrash, err)
	}

	// 5. Expiry rejects replay.
	now = now.Add(2 * time.Hour)
	if _, _, err := restarted.Begin(t.Context(), key, "file_write", "args-hash-a"); !errors.Is(err, ErrExpired) {
		t.Fatalf("expected ErrExpired after TTL, got %v", err)
	}
	expiredRec, found, err := restarted.Lookup(key)
	if err != nil || !found || expiredRec.Status != StatusExpired {
		t.Fatalf("expected lookup expired, got found=%t rec=%+v err=%v", found, expiredRec, err)
	}
}
