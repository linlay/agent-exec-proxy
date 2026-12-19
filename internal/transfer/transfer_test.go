package transfer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
)

func TestBidirectionalDragAndDropTransfer(t *testing.T) {
	ws := t.TempDir()
	stateDir := t.TempDir()
	grants := consent.NewGrantStore(stateDir, nil)
	audit := consent.NewAuditLogger(stateDir, nil)
	ctrl := consent.NewController(grants, audit, consent.ControllerOptions{RequireExplicitGrant: true})

	uploadPayload := []byte("dragged-in-file-content-123456\n")
	uploadSum := sha256.Sum256(uploadPayload)
	uploadSHA := hex.EncodeToString(uploadSum[:])
	var downloaded []byte

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ticket/upload":
			_, _ = w.Write(uploadPayload)
		case "/ticket/download":
			downloaded, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := NewManager(srv.URL, config.FileTransferConfig{
		UploadEnabled:   true,
		DownloadEnabled: true,
		Scope:           config.TransferScopeWorkspaceOnly,
		MaxFileBytes:    1 << 20,
	}, ws, ctrl, srv.Client())
	actor := Actor{Subject: "sub-1", DeviceID: "1a"}

	// 1. Denied before local consent grant is issued.
	if _, err := mgr.Upload(t.Context(), actor, UploadRequest{
		TargetPath: "inbox/drop.txt", TicketURL: srv.URL + "/ticket/upload", CreateParents: true,
	}); err == nil {
		t.Fatal("expected upload denied without consent grant")
	}

	// Issue a grant for bidirectional transfer.
	if _, err := grants.Add(consent.Grant{Kind: consent.KindTransfer, DeviceID: "1a", Mode: "both"}, time.Hour); err != nil {
		t.Fatal(err)
	}

	// 2. Drag-in upload with SHA-256 check succeeds.
	up, err := mgr.Upload(t.Context(), actor, UploadRequest{
		TargetPath:     "inbox/drop.txt",
		TicketURL:      srv.URL + "/ticket/upload",
		ExpectedBytes:  int64(len(uploadPayload)),
		ExpectedSHA256: uploadSHA,
		CreateParents:  true,
	})
	if err != nil || up.Path != "inbox/drop.txt" || up.SHA256 != uploadSHA || up.Renamed {
		t.Fatalf("upload failed: %+v %v", up, err)
	}

	// 3. Duplicate upload defaults to rename (never silently overwrites).
	up2, err := mgr.Upload(t.Context(), actor, UploadRequest{
		TargetPath: "inbox/drop.txt",
		TicketURL:  srv.URL + "/ticket/upload",
	})
	if err != nil || !up2.Renamed || up2.Path != "inbox/drop (1).txt" {
		t.Fatalf("expected renamed conflict handling, got %+v %v", up2, err)
	}

	// 4. SHA-256 mismatch is rejected and leaves no corrupt file.
	if _, err := mgr.Upload(t.Context(), actor, UploadRequest{
		TargetPath:     "inbox/bad.txt",
		TicketURL:      srv.URL + "/ticket/upload",
		ExpectedSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
	}); err == nil {
		t.Fatal("expected sha256_mismatch error")
	}
	if _, err := os.Stat(filepath.Join(ws, "inbox", "bad.txt")); !os.IsNotExist(err) {
		t.Fatalf("corrupt upload should not have been committed: %v", err)
	}

	// 5. Browse remote directory for drag-out file drawer.
	listed, err := mgr.List(t.Context(), actor, ListRequest{Path: "inbox"})
	if err != nil || len(listed.Entries) != 2 {
		t.Fatalf("list failed: %+v %v", listed, err)
	}

	// 6. Drag-out download with resumable offset=8 verifies exact remaining slice.
	dl, err := mgr.Download(t.Context(), actor, DownloadRequest{
		Path:      "inbox/drop.txt",
		TicketURL: srv.URL + "/ticket/download",
		Offset:    8,
	})
	if err != nil || dl.BytesSent != int64(len(uploadPayload)-8) || !bytes.Equal(downloaded, uploadPayload[8:]) {
		t.Fatalf("download failed: %+v err=%v got=%q", dl, err, downloaded)
	}
}
