// Package streamrelay provides same-origin outbound HTTPS and WSS one-time ticket
// data channels isolated from the /link/v1 JSON control plane.
package streamrelay

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const DefaultReadLimit = 64 << 20

// ValidateTicketURL verifies that ticketURL matches gatewayOrigin exactly (HTTPS/WSS,
// identical host:port, no credentials, no fragment) and returns both HTTP and WS forms.
func ValidateTicketURL(gatewayOrigin, ticketURL string) (httpsURL, wssURL string, err error) {
	gw, err := url.Parse(gatewayOrigin)
	if err != nil || gw.Scheme != "https" || gw.Hostname() == "" || gatewayOrigin != "https://"+gw.Host {
		return "", "", errors.New("invalid gateway origin")
	}
	u, err := url.Parse(ticketURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "wss") || u.Host != gw.Host || u.User != nil || u.Fragment != "" || u.Path == "" {
		return "", "", errors.New("ticketUrl must be a same-origin HTTPS/WSS URL without credentials or fragment")
	}
	uHTTPS := *u
	uHTTPS.Scheme = "https"
	uWSS := *u
	uWSS.Scheme = "wss"
	return uHTTPS.String(), uWSS.String(), nil
}

func noRedirectClient(base *http.Client) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	cp := *base
	cp.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &cp
}

// DialWSS connects an outbound binary WSS stream to a validated same-origin ticket URL.
// One-time ticket URLs never carry device Bearer credentials.
func DialWSS(ctx context.Context, gatewayOrigin, ticketURL string, httpClient *http.Client) (*websocket.Conn, error) {
	_, wssURL, err := ValidateTicketURL(gatewayOrigin, ticketURL)
	if err != nil {
		return nil, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, wssURL, &websocket.DialOptions{
		HTTPClient: noRedirectClient(httpClient),
	})
	if err != nil {
		return nil, errors.New("ticket stream dial failed")
	}
	conn.SetReadLimit(DefaultReadLimit)
	return conn, nil
}

// GetHTTP opens a streaming GET to a validated same-origin ticket URL.
func GetHTTP(ctx context.Context, gatewayOrigin, ticketURL string, httpClient *http.Client) (*http.Response, error) {
	httpsURL, _, err := ValidateTicketURL(gatewayOrigin, ticketURL)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, httpsURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := noRedirectClient(httpClient).Do(req)
	if err != nil {
		return nil, errors.New("ticket fetch failed")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		_ = res.Body.Close()
		return nil, errors.New("ticket fetch rejected")
	}
	return res, nil
}

// PostHTTP streams body bytes to a validated same-origin ticket URL.
func PostHTTP(ctx context.Context, gatewayOrigin, ticketURL, contentType string, contentLength int64, body io.Reader, httpClient *http.Client) error {
	httpsURL, _, err := ValidateTicketURL(gatewayOrigin, ticketURL)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, httpsURL, body)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if contentLength >= 0 {
		req.ContentLength = contentLength
	}
	res, err := noRedirectClient(httpClient).Do(req)
	if err != nil {
		return errors.New("ticket push failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errors.New("ticket push rejected")
	}
	return nil
}

// BridgeConn proxies raw bytes bidirectionally between an outbound WSS ticket stream
// and a local net.Conn (e.g., loopback VNC or loopback sshd) until either side closes or ctx cancels.
func BridgeConn(ctx context.Context, wsConn *websocket.Conn, local net.Conn) error {
	return BridgeReadWriteCloser(ctx, wsConn, local)
}

// BridgeReadWriteCloser proxies raw binary bytes between wsConn and rw (such as a net.Conn or PTY).
func BridgeReadWriteCloser(ctx context.Context, wsConn *websocket.Conn, rw io.ReadWriteCloser) error {
	bCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	netWS := websocket.NetConn(bCtx, wsConn, websocket.MessageBinary)
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			cancel()
			_ = netWS.Close()
			_ = rw.Close()
		})
	}
	defer closeBoth()

	go func() {
		<-bCtx.Done()
		closeBoth()
	}()

	errCh := make(chan error, 2)
	go func() {
		_, err := io.Copy(rw, netWS)
		closeBoth()
		errCh <- err
	}()
	go func() {
		_, err := io.Copy(netWS, rw)
		closeBoth()
		errCh <- err
	}()

	err1 := <-errCh
	err2 := <-errCh
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err1 != nil && !isExpectedClose(err1) {
		return err1
	}
	if err2 != nil && !isExpectedClose(err2) {
		return err2
	}
	return nil
}

func isExpectedClose(err error) bool {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "closed") || strings.Contains(msg, "eof")
}
