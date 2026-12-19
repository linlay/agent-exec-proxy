package identity

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
)

const (
	maxOIDCResponseBytes = 64 << 10
	maxJWTBytes          = 16 << 10
	clockSkew            = 5 * time.Second
)

type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

type JWTClaims struct {
	Issuer    string
	Subject   string
	Audiences []string
	Azp       string
	Nonce     string
	IssuedAt  int64
	HasIAT    bool
	ExpiresAt int64
	HasExp    bool
	Name      string
	Email     string
}

func parseJWTParts(raw string) (headerPart, payloadPart, sigPart string, headerMap, payloadMap map[string]any, err error) {
	if len(raw) == 0 || len(raw) > maxJWTBytes {
		return "", "", "", nil, nil, errors.New("invalid JWT length")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", nil, nil, errors.New("invalid JWT structure")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", "", "", nil, nil, errors.New("invalid JWT header encoding")
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", "", "", nil, nil, errors.New("invalid JWT payload encoding")
	}
	if err := json.Unmarshal(hb, &headerMap); err != nil || headerMap == nil {
		return "", "", "", nil, nil, errors.New("invalid JWT header JSON")
	}
	dec := json.NewDecoder(strings.NewReader(string(pb)))
	dec.UseNumber()
	if err := dec.Decode(&payloadMap); err != nil || payloadMap == nil {
		return "", "", "", nil, nil, errors.New("invalid JWT payload JSON")
	}
	return parts[0], parts[1], parts[2], headerMap, payloadMap, nil
}

func ParseClaimsUnverified(raw string) (JWTClaims, error) {
	_, _, _, _, payload, err := parseJWTParts(raw)
	if err != nil {
		return JWTClaims{}, err
	}
	return extractClaims(payload)
}

func extractClaims(payload map[string]any) (JWTClaims, error) {
	var c JWTClaims
	c.Issuer, _ = payload["iss"].(string)
	c.Subject, _ = payload["sub"].(string)
	c.Azp, _ = payload["azp"].(string)
	c.Nonce, _ = payload["nonce"].(string)
	c.Name, _ = payload["name"].(string)
	c.Email, _ = payload["email"].(string)

	switch aud := payload["aud"].(type) {
	case string:
		if aud != "" {
			c.Audiences = []string{aud}
		}
	case []any:
		for _, item := range aud {
			s, ok := item.(string)
			if !ok || s == "" {
				return JWTClaims{}, errors.New("invalid aud claim")
			}
			c.Audiences = append(c.Audiences, s)
		}
	}
	if n, ok := numericClaim(payload["iat"]); ok {
		c.IssuedAt, c.HasIAT = n, true
	}
	if n, ok := numericClaim(payload["exp"]); ok {
		c.ExpiresAt, c.HasExp = n, true
	}
	return c, nil
}

func numericClaim(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, true
		}
		if f, err := x.Float64(); err == nil {
			return int64(f), true
		}
	case float64:
		return int64(x), true
	}
	return 0, false
}

func normalizedAudience(aud []string) string {
	cp := append([]string(nil), aud...)
	slices.Sort(cp)
	b, _ := json.Marshal(cp)
	return string(b)
}

func validateIDToken(ctx context.Context, httpClient *http.Client, cfg config.AuthConfig, rawToken, expectedNonce string, now time.Time) (JWTClaims, error) {
	hp, pp, sp, headerMap, payloadMap, err := parseJWTParts(rawToken)
	if err != nil {
		return JWTClaims{}, err
	}
	for _, forbidden := range []string{"jwk", "jku", "x5c", "x5u", "crit"} {
		if _, present := headerMap[forbidden]; present {
			return JWTClaims{}, errors.New("unsupported JWT header parameter")
		}
	}
	alg, _ := headerMap["alg"].(string)
	if alg != "RS256" {
		return JWTClaims{}, errors.New("ID token must use RS256")
	}
	kid, _ := headerMap["kid"].(string)

	claims, err := extractClaims(payloadMap)
	if err != nil {
		return JWTClaims{}, err
	}
	if claims.Issuer != cfg.Issuer {
		return JWTClaims{}, errors.New("ID token issuer mismatch")
	}
	if !jsonutil.ValidText(claims.Subject, 256) {
		return JWTClaims{}, errors.New("ID token subject invalid")
	}
	if !slices.Contains(claims.Audiences, cfg.ClientID) {
		return JWTClaims{}, errors.New("ID token audience mismatch")
	}
	if claims.Azp != "" && claims.Azp != cfg.ClientID {
		return JWTClaims{}, errors.New("ID token azp mismatch")
	}
	if len(claims.Audiences) > 1 && claims.Azp != cfg.ClientID {
		return JWTClaims{}, errors.New("ID token requires matching azp for multiple audiences")
	}
	if !claims.HasIAT || !claims.HasExp || claims.ExpiresAt <= now.Add(-clockSkew).Unix() {
		return JWTClaims{}, errors.New("ID token expired or missing timestamps")
	}
	if expectedNonce != "" && claims.Nonce != expectedNonce {
		return JWTClaims{}, errors.New("ID token nonce mismatch")
	}

	jwksURL := cfg.JWKSURL
	if jwksURL == "" && cfg.WellKnownURL != "" {
		resolved, err := fetchJWKSURI(ctx, httpClient, cfg.WellKnownURL, cfg.Issuer)
		if err != nil {
			return JWTClaims{}, err
		}
		jwksURL = resolved
	}
	keys, err := fetchJWKS(ctx, httpClient, jwksURL)
	if err != nil {
		return JWTClaims{}, err
	}
	pub, err := selectRSAKey(keys, kid)
	if err != nil {
		return JWTClaims{}, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(sp)
	if err != nil {
		return JWTClaims{}, errors.New("invalid JWT signature encoding")
	}
	digest := sha256.Sum256([]byte(hp + "." + pp))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return JWTClaims{}, errors.New("ID token signature verification failed")
	}
	return claims, nil
}

type jwkEntry struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func fetchJWKSURI(ctx context.Context, client *http.Client, wellKnownURL, expectedIssuer string) (string, error) {
	body, status, err := doJSONGet(ctx, client, wellKnownURL, "")
	if err != nil || status != http.StatusOK {
		return "", errors.New("OIDC discovery failed")
	}
	var doc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Issuer != expectedIssuer || doc.JWKSURI == "" {
		return "", errors.New("OIDC discovery issuer or jwks_uri invalid")
	}
	u, err := url.Parse(doc.JWKSURI)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", errors.New("OIDC jwks_uri must be HTTPS")
	}
	return doc.JWKSURI, nil
}

func fetchJWKS(ctx context.Context, client *http.Client, jwksURL string) ([]jwkEntry, error) {
	body, status, err := doJSONGet(ctx, client, jwksURL, "")
	if err != nil || status != http.StatusOK {
		return nil, errors.New("JWKS fetch failed")
	}
	var set struct {
		Keys []jwkEntry `json:"keys"`
	}
	if json.Unmarshal(body, &set) != nil || len(set.Keys) == 0 {
		return nil, errors.New("invalid JWKS payload")
	}
	return set.Keys, nil
}

func selectRSAKey(keys []jwkEntry, kid string) (*rsa.PublicKey, error) {
	for _, k := range keys {
		if k.Kty != "RSA" {
			continue
		}
		if kid != "" && k.Kid != kid {
			continue
		}
		nb, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil || len(nb) == 0 {
			continue
		}
		eb, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil || len(eb) == 0 || len(eb) > 8 {
			continue
		}
		n := new(big.Int).SetBytes(nb)
		e := int(new(big.Int).SetBytes(eb).Int64())
		if n.BitLen() < 2048 || e < 3 {
			continue
		}
		return &rsa.PublicKey{N: n, E: e}, nil
	}
	return nil, errors.New("no matching RSA JWK found")
}

func noRedirectClient(base *http.Client) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	cp := *base
	if cp.Timeout == 0 {
		cp.Timeout = 15 * time.Second
	}
	cp.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &cp
}

func doJSONGet(ctx context.Context, client *http.Client, endpoint, bearer string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := noRedirectClient(client).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxOIDCResponseBytes+1))
	if err != nil || len(data) > maxOIDCResponseBytes {
		return nil, res.StatusCode, errors.New("OIDC response unreadable or oversized")
	}
	return data, res.StatusCode, nil
}

func doFormPost(ctx context.Context, client *http.Client, endpoint string, form url.Values) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := noRedirectClient(client).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxOIDCResponseBytes+1))
	if err != nil || len(data) > maxOIDCResponseBytes {
		return nil, res.StatusCode, errors.New("OIDC response unreadable or oversized")
	}
	return data, res.StatusCode, nil
}
