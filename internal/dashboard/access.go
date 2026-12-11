package dashboard

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Access verifies the Cloudflare Access login token (header Cf-Access-Jwt-Assertion) on every request. The page is
// behind a Cloudflare Access application; this check makes the server fail closed even if that application were
// missing or misconfigured: no valid token for an allowed e-mail, no data.
type Access struct {
	TeamDomain string   // https://<team>.cloudflareaccess.com
	AUD        string   // the Access application's audience tag
	Emails     []string // allowed identities
	HC         *http.Client
	Now        func() time.Time

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

var errNoToken = errors.New("no Access token")

func (a *Access) Configured() bool { return a.TeamDomain != "" && a.AUD != "" && len(a.Emails) > 0 }

func (a *Access) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

type jwk struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
}

func (a *Access) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if k, ok := a.keys[kid]; ok && a.now().Sub(a.fetched) < time.Hour {
		return k, nil
	}
	if !a.fetched.IsZero() && a.now().Sub(a.fetched) < 30*time.Second {
		if k, ok := a.keys[kid]; ok {
			return k, nil
		}
		return nil, errors.New("unknown signing key")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(a.TeamDomain, "/")+"/cdn-cgi/access/certs", nil)
	if err != nil {
		return nil, err
	}
	hc := a.HC
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, errors.New("Access keys unreachable")
	}
	defer resp.Body.Close()
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set) != nil {
		return nil, errors.New("bad Access key set")
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(e) > 4 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	a.keys, a.fetched = keys, a.now()
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, errors.New("unknown signing key")
}

// Verify returns the e-mail of a valid token for this application, or an error.
func (a *Access) Verify(ctx context.Context, token string) (string, error) {
	if token == "" {
		return "", errNoToken
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("malformed token")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodePart(parts[0], &hdr); err != nil || hdr.Alg != "RS256" {
		return "", errors.New("unsupported token")
	}
	key, err := a.key(ctx, hdr.Kid)
	if err != nil {
		return "", err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", errors.New("malformed signature")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return "", errors.New("bad signature")
	}
	var c struct {
		Aud   audience `json:"aud"`
		Iss   string   `json:"iss"`
		Exp   int64    `json:"exp"`
		Nbf   int64    `json:"nbf"`
		Email string   `json:"email"`
	}
	if err := decodePart(parts[1], &c); err != nil {
		return "", errors.New("malformed claims")
	}
	now := a.now().Unix()
	switch {
	case !c.Aud.has(a.AUD):
		return "", errors.New("wrong audience")
	case strings.TrimRight(c.Iss, "/") != strings.TrimRight(a.TeamDomain, "/"):
		return "", errors.New("wrong issuer")
	case c.Exp <= now:
		return "", errors.New("expired")
	case c.Nbf > now+60:
		return "", errors.New("not yet valid")
	}
	for _, e := range a.Emails {
		if strings.EqualFold(e, c.Email) {
			return c.Email, nil
		}
	}
	return "", fmt.Errorf("identity not allowed")
}

func decodePart(p string, out any) error {
	b, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// audience accepts the aud claim as a string or a list.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = []string{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

func (a audience) has(v string) bool {
	for _, x := range a {
		if x == v {
			return true
		}
	}
	return false
}
