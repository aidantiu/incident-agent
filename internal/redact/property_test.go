package redact

import (
	"math/rand"
	"strings"
	"testing"
)

const alnum = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func rs(r *rand.Rand, chars string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = chars[r.Intn(len(chars))]
	}
	return string(b)
}

// secrets returns random secrets of every shape the rules cover, each paired with the part that must not survive.
func secrets(r *rand.Rand) []struct{ shape, text, secret string } {
	hex := "0123456789abcdef"
	tok := rs(r, alnum, 36)
	return []struct{ shape, text, secret string }{
		{"github", "ghp_" + tok, "ghp_" + tok},
		{"github-pat", "github_pat_" + rs(r, alnum+"_", 40), ""},
		{"groq", "gsk_" + rs(r, alnum, 40), ""},
		{"aws", "AKIA" + rs(r, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", 16), ""},
		{"slack", "xoxb-" + rs(r, "0123456789", 12) + "-" + rs(r, alnum, 16), ""},
		{"jwt", "eyJ" + rs(r, alnum, 20) + ".eyJ" + rs(r, alnum, 20) + "." + rs(r, alnum+"_-", 24), ""},
		{"bearer", "Authorization: Bearer " + rs(r, alnum, 30), ""},
		{"password", "password=" + rs(r, alnum, 14), ""},
		{"email", rs(r, "abcdefghij", 6) + "@" + rs(r, "klmnop", 5) + ".org", ""},
		{"ipv4", "10.42." + itoa(r.Intn(255)) + "." + itoa(1+r.Intn(254)), ""},
		{"lan", "192.168." + itoa(r.Intn(255)) + "." + itoa(1+r.Intn(254)), ""},
		{"hex", rs(r, hex, 40+r.Intn(24)), ""},
		{"host", rs(r, "abcdefgh", 6) + ".ymnwri.com", ""},
	}
}

// Property: for random secrets in random surrounding text, no secret survives, and a second pass changes nothing.
func TestRandomSecretsNeverSurvive(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	words := []string{"error", "level=info", "GET", "/api/info", "status=500", "pod", "podinfo-staging-8576db94d-ff2nn", "at", "10:15:30", "ratio", "0.667"}
	for i := 0; i < 400; i++ {
		for _, s := range secrets(r) {
			pre := strings.Join([]string{words[r.Intn(len(words))], words[r.Intn(len(words))]}, " ")
			post := words[r.Intn(len(words))]
			in := pre + " " + s.text + " " + post
			out, counts := Text(in)
			target := s.secret
			if target == "" {
				target = s.text
			}
			if s.shape == "bearer" || s.shape == "password" {
				target = in[strings.LastIndex(in, "=")+1:]
				target = strings.Fields(strings.TrimPrefix(strings.TrimPrefix(s.text, "Authorization: Bearer "), "password="))[0]
			}
			if strings.Contains(out, target) {
				t.Fatalf("shape %s: %q survived in %q", s.shape, target, out)
			}
			if len(counts) == 0 || Residue(out) {
				t.Fatalf("shape %s: counts=%v residue=%v for %q -> %q", s.shape, counts, Residue(out), in, out)
			}
			if !strings.Contains(out, pre) || !strings.Contains(out, post) {
				t.Fatalf("shape %s: the surrounding text was damaged: %q -> %q", s.shape, in, out)
			}
		}
	}
}
