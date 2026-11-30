package ghapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTokenFlowAndCache(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		parts := strings.Split(jwt, ".")
		if len(parts) != 3 {
			t.Errorf("not a jwt: %q", jwt)
			return
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, h[:], sig); err != nil {
			t.Errorf("bad signature: %v", err)
		}
		var claims map[string]any
		body, _ := base64.RawURLEncoding.DecodeString(parts[1])
		json.Unmarshal(body, &claims)
		if claims["iss"] != "123" || int64(claims["exp"].(float64))-int64(claims["iat"].(float64)) > 600 {
			t.Errorf("claims %v", claims)
		}
		switch {
		case r.URL.Path == "/repos/aidantiu/platform-gitops/installation":
			w.Write([]byte(`{"id":42}`))
		case r.URL.Path == "/app/installations/42/access_tokens" && r.Method == http.MethodPost:
			w.Write([]byte(`{"token":"ghs_test","expires_at":"2026-11-30T11:00:00Z"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	s := &Source{AppID: "123", KeyPEM: pemKey, Repo: "aidantiu/platform-gitops", BaseURL: srv.URL, Now: func() time.Time { return now }}
	for i := 0; i < 2; i++ {
		tok, err := s.Token(context.Background())
		if err != nil || tok != "ghs_test" {
			t.Fatalf("%q %v", tok, err)
		}
	}
	if calls != 2 {
		t.Fatalf("second call must come from the cache: %d HTTP calls", calls)
	}
	now = now.Add(56 * time.Minute) // inside the 5-minute refresh window
	if _, err := s.Token(context.Background()); err != nil || calls != 4 {
		t.Fatalf("refresh: %v %d", err, calls)
	}
	if _, err := (&Source{AppID: "1", KeyPEM: []byte("junk")}).Token(context.Background()); err == nil {
		t.Fatal("junk key")
	}
}
