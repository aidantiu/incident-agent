// Package redact removes secrets, addresses and personal data from text before it leaves the Pi
// (to the LLM, to GitHub issues or to Telegram). Every rule is covered by a test (redact_test.go).
package redact

import (
	"regexp"
	"strings"
)

type rule struct {
	kind string
	re   *regexp.Regexp
	// repl builds the replacement; nil means the whole match becomes [REDACTED:kind].
	repl string
}

func mk(kind, expr string) rule { return rule{kind: kind, re: regexp.MustCompile(expr)} }

// Order matters: credentials first, then addresses and people, then generic long runs.
var rules = []rule{
	mk("pem", `-----BEGIN [A-Z ]+-----[\s\S]*?-----END [A-Z ]+-----`),
	mk("jwt", `\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\b`),
	mk("github-token", `\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`),
	mk("api-key", `\b(?:gsk_|sk-)[A-Za-z0-9_-]{20,}\b`),
	mk("aws-key", `\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
	mk("slack-token", `\bxox[abprs]-[A-Za-z0-9-]{10,}\b`),
	mk("telegram-token", `\b\d{8,10}:[A-Za-z0-9_-]{35}\b`),
	{kind: "auth-header", re: regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`), repl: "$1 [REDACTED:auth-header]"},
	{kind: "secret-value", re: regexp.MustCompile(`(?i)\b((?:password|passwd|secret|token|api[_-]?key|authorization|credential)s?["']?\s*[:=]\s*["']?)[^\s"',;]+`), repl: "$1[REDACTED:secret-value]"},
	mk("email", `\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`),
	{kind: "query", re: regexp.MustCompile(`([^\s"'?]+)\?[^\s"']+`), repl: "$1?[REDACTED:query]"},
	mk("ipv4", `\b(?:\d{1,3}\.){3}\d{1,3}\b`),
	mk("ipv6", `(?i)\b(?:[0-9a-f]{1,4}:){7}[0-9a-f]{1,4}\b|(?i)(?:[0-9a-f]{1,4}:){1,6}:(?:[0-9a-f]{1,4}(?::[0-9a-f]{1,4}){0,5})?|(?i)::(?:[0-9a-f]{1,4}(?::[0-9a-f]{1,4}){0,6})`),
	mk("hostname", `\b(?:[A-Za-z0-9-]+\.)+ymnwri\.com\b`),
	mk("hex-run", `\b[0-9a-fA-F]{32,}\b`),
	mk("base64-run", `\b[A-Za-z0-9+/]{40,}={0,2}`),
}

// Kept on purpose: image digests and tags are evidence, not secrets. Existing redaction markers are kept too,
// so that redacting twice (Residue) changes nothing.
var keep = regexp.MustCompile(`sha256:[0-9a-f]{64}|sha-[0-9a-f]{8}|\[REDACTED:[a-z0-9-]+\]`)

// Text redacts s and returns the result with the number of replacements per kind.
func Text(s string) (string, map[string]int) {
	counts := map[string]int{}
	var kept []string
	s = keep.ReplaceAllStringFunc(s, func(m string) string {
		kept = append(kept, m)
		return "\x00KEEP" + itoa(len(kept)-1) + "\x00"
	})
	for _, r := range rules {
		s = r.re.ReplaceAllStringFunc(s, func(m string) string {
			if r.kind == "hostname" && strings.EqualFold(m, "podinfo.ymnwri.com") {
				return m
			}
			if strings.Contains(m, "\x00KEEP") { // already redacted, or a digest
				return m
			}
			if r.kind == "secret-value" {
				if sm := r.re.FindStringSubmatch(m); len(sm) == 2 {
					v := strings.TrimSpace(strings.TrimPrefix(m, sm[1]))
					if strings.EqualFold(v, "bearer") || strings.EqualFold(v, "basic") {
						return m
					}
				}
			}
			counts[r.kind]++
			if r.repl == "" {
				return "[REDACTED:" + r.kind + "]"
			}
			return r.re.ReplaceAllString(m, r.repl)
		})
	}
	for i, k := range kept {
		s = strings.Replace(s, "\x00KEEP"+itoa(i)+"\x00", k, 1)
	}
	return s, counts
}

// Residue reports whether redacted text still contains something a rule would redact again.
// A request whose evidence has residue is not sent to the model.
func Residue(redacted string) bool {
	_, c := Text(redacted)
	return len(c) > 0
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
