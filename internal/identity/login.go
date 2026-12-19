package identity

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

// DevicePrompt contains the user-facing verification details from RFC 8628.
type DevicePrompt struct {
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresIn               time.Duration
	Interval                time.Duration
}

// LoginOptions configures interactive or headless login.
type LoginOptions struct {
	HTTPClient      *http.Client
	ExpectedSubject string
	OnDevicePrompt  func(DevicePrompt)
	OnAuthorizeURL  func(string)
	ManualInput     io.Reader
	OpenBrowser     bool
	PollUnit        time.Duration
	Now             func() time.Time
}

// LoginDeviceCode performs standard headless OAuth 2.0 Device Authorization Grant (RFC 8628).
func LoginDeviceCode(ctx context.Context, cfg config.AuthConfig, store *CredentialStore, opts LoginOptions) (Credentials, error) {
	if cfg.DeviceAuthorizeURL == "" {
		return Credentials{}, errors.New("auth.deviceAuthorizeUrl is not configured")
	}
	client := noRedirectClient(opts.HTTPClient)
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	form := url.Values{
		"client_id": {cfg.ClientID},
		"scope":     {cfg.Scope},
	}
	body, status, err := doFormPost(ctx, client, cfg.DeviceAuthorizeURL, form)
	if err != nil || status != http.StatusOK {
		return Credentials{}, errors.New("device authorization initiation failed")
	}
	var resp struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}
	if json.Unmarshal(body, &resp) != nil || resp.DeviceCode == "" || resp.UserCode == "" || resp.VerificationURI == "" {
		return Credentials{}, errors.New("invalid device authorization response")
	}
	verifyURL, err := url.Parse(resp.VerificationURI)
	if err != nil || verifyURL.Scheme != "https" || verifyURL.Hostname() == "" {
		return Credentials{}, errors.New("device verification_uri must be HTTPS")
	}
	if resp.VerificationURIComplete != "" {
		fullURL, err := url.Parse(resp.VerificationURIComplete)
		if err != nil || fullURL.Scheme != "https" || fullURL.Hostname() == "" {
			resp.VerificationURIComplete = ""
		}
	}
	if resp.ExpiresIn <= 0 {
		resp.ExpiresIn = 600
	}
	if resp.Interval <= 0 {
		resp.Interval = 5
	}
	pollUnit := opts.PollUnit
	if pollUnit <= 0 {
		pollUnit = time.Second
	}
	interval := time.Duration(resp.Interval) * pollUnit
	expiresAt := nowFn().Add(time.Duration(resp.ExpiresIn) * time.Second)

	if opts.OnDevicePrompt != nil {
		opts.OnDevicePrompt(DevicePrompt{
			UserCode:                resp.UserCode,
			VerificationURI:         resp.VerificationURI,
			VerificationURIComplete: resp.VerificationURIComplete,
			ExpiresIn:               time.Duration(resp.ExpiresIn) * time.Second,
			Interval:                interval,
		})
	}

	for {
		if nowFn().After(expiresAt) {
			return Credentials{}, errors.New("device authorization expired")
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Credentials{}, ctx.Err()
		case <-timer.C:
		}

		pollForm := url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"device_code": {resp.DeviceCode},
			"client_id":   {cfg.ClientID},
		}
		tokenBody, tokenStatus, err := doFormPost(ctx, client, cfg.TokenURL, pollForm)
		if err != nil {
			return Credentials{}, ErrTemporarilyDown
		}
		if tokenStatus == http.StatusOK {
			return finalizeLogin(ctx, client, cfg, store, tokenBody, "", opts.ExpectedSubject, nowFn())
		}
		var errResp struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(tokenBody, &errResp)
		switch errResp.Error {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += 5 * pollUnit
			continue
		case "access_denied":
			return Credentials{}, errors.New("device authorization denied by user")
		case "expired_token":
			return Credentials{}, errors.New("device authorization expired")
		default:
			return Credentials{}, errors.New("device token exchange failed")
		}
	}
}

// LoginPKCE performs zenmind-desktop-compatible Native OIDC Authorization Code + PKCE (S256).
// When opts.ManualInput is provided, it runs headless without binding any local socket and reads
// the callback URL or authorization code from ManualInput. Otherwise it starts a temporary
// loopback listener on 127.0.0.1:0 that closes immediately on completion, cancellation, or timeout.
func LoginPKCE(ctx context.Context, cfg config.AuthConfig, store *CredentialStore, opts LoginOptions) (Credentials, error) {
	if cfg.AuthorizeURL == "" {
		return Credentials{}, errors.New("auth.authorizeUrl is not configured")
	}
	client := noRedirectClient(opts.HTTPClient)
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	stateToken, err := randomURLToken(32)
	if err != nil {
		return Credentials{}, err
	}
	nonce, err := randomURLToken(32)
	if err != nil {
		return Credentials{}, err
	}
	verifier, err := randomURLToken(32)
	if err != nil {
		return Credentials{}, err
	}
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])

	redirectURI := cfg.RedirectURI
	if redirectURI == "" {
		redirectURI = config.DefaultRedirectURI
	}

	var code string
	if opts.ManualInput != nil {
		authURL, err := buildAuthorizeURL(cfg, redirectURI, stateToken, nonce, challenge)
		if err != nil {
			return Credentials{}, err
		}
		if opts.OnAuthorizeURL != nil {
			opts.OnAuthorizeURL(authURL)
		}
		code, err = readManualCallback(opts.ManualInput, stateToken)
		if err != nil {
			return Credentials{}, err
		}
	} else {
		parsedRedirect, err := url.Parse(redirectURI)
		if err != nil {
			return Credentials{}, errors.New("invalid auth.redirectUri")
		}
		cbPath := parsedRedirect.Path
		if cbPath == "" {
			cbPath = "/api/auth/oidc/callback"
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return Credentials{}, fmt.Errorf("bind loopback callback: %w", err)
		}
		actualRedirect := fmt.Sprintf("http://%s%s", ln.Addr().String(), cbPath)
		redirectURI = actualRedirect
		authURL, err := buildAuthorizeURL(cfg, actualRedirect, stateToken, nonce, challenge)
		if err != nil {
			_ = ln.Close()
			return Credentials{}, err
		}

		type cbResult struct {
			code string
			err  error
		}
		done := make(chan cbResult, 1)
		mux := http.NewServeMux()
		mux.HandleFunc(cbPath, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			q := r.URL.Query()
			if q.Get("error") != "" {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte("Login failed or denied. You may close this tab.\n"))
				select {
				case done <- cbResult{err: errors.New("OIDC login denied or failed")}:
				default:
				}
				return
			}
			gotState := q.Get("state")
			gotCode := q.Get("code")
			if subtle.ConstantTimeCompare([]byte(gotState), []byte(stateToken)) != 1 || gotCode == "" || len(gotCode) > 512 {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte("Invalid login callback.\n"))
				select {
				case done <- cbResult{err: errors.New("invalid OIDC callback state or code")}:
				default:
				}
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("ZenMind Exec Proxy login received. You may close this tab.\n"))
			select {
			case done <- cbResult{code: gotCode}:
			default:
			}
		})

		srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
			_ = ln.Close()
		}()

		if opts.OnAuthorizeURL != nil {
			opts.OnAuthorizeURL(authURL)
		}
		if opts.OpenBrowser {
			_ = openSystemBrowser(authURL)
		}

		select {
		case <-ctx.Done():
			return Credentials{}, ctx.Err()
		case res := <-done:
			if res.err != nil {
				return Credentials{}, res.err
			}
			code = res.code
		}
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {cfg.ClientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	tokenBody, status, err := doFormPost(ctx, client, cfg.TokenURL, form)
	if err != nil {
		return Credentials{}, ErrTemporarilyDown
	}
	if status != http.StatusOK {
		return Credentials{}, classifyTokenError(status, tokenBody)
	}
	return finalizeLogin(ctx, client, cfg, store, tokenBody, nonce, opts.ExpectedSubject, nowFn())
}

func finalizeLogin(ctx context.Context, client *http.Client, cfg config.AuthConfig, store *CredentialStore, tokenBody []byte, expectedNonce, expectedSubject string, now time.Time) (Credentials, error) {
	creds, err := parseTokenResponse(ctx, client, cfg, tokenBody, nil, expectedNonce, now)
	if err != nil {
		return Credentials{}, err
	}
	if expectedSubject != "" && creds.Subject != expectedSubject {
		return Credentials{}, ErrSubjectMismatch
	}
	profile, err := fetchUserInfo(ctx, client, cfg, creds.AccessToken, creds.Subject)
	if err != nil {
		return Credentials{}, err
	}
	creds.AccountID = profile.Sub
	if profile.Name != "" {
		creds.Name = profile.Name
	}
	if profile.Email != "" {
		creds.Email = profile.Email
	}
	if store != nil {
		if err := store.Save(creds); err != nil {
			return Credentials{}, err
		}
	}
	return creds, nil
}

func buildAuthorizeURL(cfg config.AuthConfig, redirectURI, stateToken, nonce, challenge string) (string, error) {
	u, err := url.Parse(cfg.AuthorizeURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("client_id", cfg.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", cfg.Scope)
	q.Set("state", stateToken)
	q.Set("nonce", nonce)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func readManualCallback(r io.Reader, expectedState string) (string, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return "", err
		}
		return "", errors.New("no callback URL or code provided")
	}
	input := strings.TrimSpace(scanner.Text())
	if input == "" {
		return "", errors.New("empty callback input")
	}
	if strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://") {
		u, err := url.Parse(input)
		if err != nil {
			return "", errors.New("invalid callback URL")
		}
		q := u.Query()
		if q.Get("error") != "" {
			return "", errors.New("OIDC login returned an error")
		}
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(expectedState)) != 1 {
			return "", errors.New("OIDC callback state mismatch")
		}
		code := q.Get("code")
		if code == "" || len(code) > 512 {
			return "", errors.New("OIDC callback missing code")
		}
		return code, nil
	}
	if len(input) > 512 || strings.ContainsAny(input, " \t\r\n") {
		return "", errors.New("invalid authorization code")
	}
	return input, nil
}

func randomURLToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func openSystemBrowser(targetURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", targetURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	return cmd.Start()
}
