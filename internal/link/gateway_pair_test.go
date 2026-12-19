package link

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/execrunner"
	"github.com/linlay/agent-exec-proxy/internal/identity"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
)

// TestExecProxyGatewayPairFixture runs under bot-gateway's TLS pair test.
// The parent test supplies a config and credentials persisted in stateDir/secrets/sso-credentials.json.
func TestExecProxyGatewayPairFixture(t *testing.T) {
	path := os.Getenv("ZENMIND_EXEC_PROXY_PAIR_CONFIG")
	if path == "" {
		t.Skip("requires the bot-gateway pair test")
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(cfg.Workspace.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	ca, err := os.ReadFile(os.Getenv("ZENMIND_EXEC_PROXY_PAIR_CA"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("invalid test CA")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: transport}

	store := identity.NewCredentialStore(cfg.StateDir)
	mgr := identity.NewManager(cfg.Auth, store, identity.ManagerOptions{
		HTTPClient:      httpClient,
		ExpectedSubject: cfg.ExpectedSubject,
	})
	if err := mgr.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	rcpts, err := receipt.NewFileStore(cfg.StateDir, time.Duration(cfg.Receipts.TTLHours)*time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	runner := execrunner.New(cfg.Exec, cfg.Workspace.Root, cfg.StateDir, path)
	client := NewClient(cfg, root, mgr, rcpts, runner, ClientOptions{HTTPClient: httpClient})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	if err := client.Connect(ctx); ctx.Err() == nil {
		t.Fatalf("proxy disconnected early: %v", err)
	}
}
