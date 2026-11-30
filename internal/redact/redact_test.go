package redact

import (
	"strings"
	"testing"
)

func TestRules(t *testing.T) {
	cases := []struct{ name, in, kind string }{
		{"pem", "x -----BEGIN PRIVATE KEY-----\nMIIabc\n-----END PRIVATE KEY----- y", "pem"},
		{"jwt", "token eyJhbGciOi.eyJzdWIiOiIx.SflKxwRJSMeKKF2QT4", "jwt"},
		{"github", "ghp_abcdefghijklmnopqrstuvwxyz0123456789", "github-token"},
		{"github-pat", "github_pat_11ABCDEFG0abcdefghijkl_mnopqrstuv", "github-token"},
		{"groq", "key gsk_abcdefghijklmnopqrstuvwxyz0123", "api-key"},
		{"aws", "AKIAIOSFODNN7EXAMPLE", "aws-key"},
		{"slack", "xoxb-1234567890-abcdefghij", "slack-token"},
		{"telegram", "bot 1234567890:AAEhBP0av28KZ7J0aBcDeFgHiJkLmNoPqRs", "telegram-token"},
		{"bearer", "Authorization: Bearer abcdef1234567890", "auth-header"},
		{"kv", `password="hunter2hunter2"`, "secret-value"},
		{"kv-token", "token: s3cr3t-value", "secret-value"},
		{"email", "mail me at someone@example.org now", "email"},
		{"query", "GET /api/info?user=bob&sid=123 500", "query"},
		{"ipv4-lan", "from 192.168.31.41 port 80", "ipv4"},
		{"ipv4-tailscale", "peer 100.90.142.25", "ipv4"},
		{"ipv4-public", "dial 1.1.1.1:443", "ipv4"},
		{"ipv6-compressed", "addr fe80::8c28:eeff:fe19:ad9d seen", "ipv6"},
		{"ipv6-full", "addr 2001:0db8:85a3:0000:0000:8a2e:0370:7334", "ipv6"},
		{"hostname", "calling hooks.ymnwri.com now", "hostname"},
		{"hex", "id 0123456789abcdef0123456789abcdef0123", "hex-run"},
		{"base64", "blob QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVowMTIzNDU2Nzg5", "base64-run"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, counts := Text(c.in)
			if counts[c.kind] == 0 {
				t.Fatalf("kind %s not redacted: %q -> %q (%v)", c.kind, c.in, out, counts)
			}
			if !strings.Contains(out, "[REDACTED:") {
				t.Fatalf("no marker in %q", out)
			}
			if Residue(out) {
				t.Fatalf("residue after redaction: %q", out)
			}
		})
	}
}

func TestKeepsEvidence(t *testing.T) {
	in := "image ghcr.io/aidantiu/podinfo:sha-a6b5a238@sha256:db9e70b717b4ad75874b4f6547a145d0452ddfec4b96eeae8c640990d8605e8c pod podinfo-staging-8576db94d-ff2nn at 10:15:30 ratio 0.667 https://podinfo.ymnwri.com/version"
	out, counts := Text(in)
	if out != in || len(counts) != 0 {
		t.Fatalf("evidence changed: %q %v", out, counts)
	}
}

func TestSecretNeverSurvives(t *testing.T) {
	secret := "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	out, _ := Text("log: calling api with " + secret + " from 10.42.0.5 user a@b.io")
	for _, bad := range []string{secret, "10.42.0.5", "a@b.io"} {
		if strings.Contains(out, bad) {
			t.Fatalf("%q survived in %q", bad, out)
		}
	}
}
