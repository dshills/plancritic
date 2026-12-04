// Package redact replaces secrets in text with [REDACTED] before sending to LLM.
package redact

import (
	"regexp"
	"strings"
	"unicode"
)

type pattern struct {
	re        *regexp.Regexp
	markers   []string // substrings that must appear for the regex to match
	lowerCase bool     // if true, match markers against lower-cased input
	repl      string   // replacement string; "" defaults to "[REDACTED]"
	// When secret is set, only submatch group value is replaced (by
	// valueRepl, default "[REDACTED]"), and only when secret reports that
	// it holds a secret; repl is then unused. secret also gets the rest of
	// the separator before it (the submatch just before value) and the
	// rest of the value's line, which tell an assignment from a sentence.
	secret    func(value, sep, rest string) bool
	value     int
	valueRepl string
}

// keyNames are the key names whose assigned values are redacted. A name
// may carry an underscore-separated prefix (DB_PASSWORD, OPENAI_API_KEY);
// the word boundaries around it still reject compound names such as
// "mypassword" or "API_KEY_FILE".
const keyNames = `((?:[a-z0-9]+_)*(?:api[_-]?key|api[_-]?secret|secret[_-]?key|token|password|passwd|credentials|aws_secret_access_key|aws_secret))`

var patterns []pattern

func init() {
	patterns = []pattern{
		// AWS access key IDs
		{
			re:      regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
			markers: []string{"AKIA"},
		},
		// AWS secret access keys (40 char base64 after common prefixes).
		// Capture the separator so the original format is preserved.
		{
			re:        regexp.MustCompile(`(?i)(aws_secret_access_key|aws_secret)(\s*[:=]\s*)[A-Za-z0-9/+=]{40}`),
			markers:   []string{"aws_secret"},
			lowerCase: true,
			repl:      "${1}${2}[REDACTED]",
		},
		// Private key blocks
		{
			re:      regexp.MustCompile(`-----BEGIN [A-Z ]+PRIVATE KEY-----[\s\S]*?-----END [A-Z ]+PRIVATE KEY-----`),
			markers: []string{"-----BEGIN"},
		},
		// Bearer tokens. The word "Bearer" is kept, and prose such as
		// "Bearer tokens" or "Bearer followed by" is left alone.
		{
			re:      regexp.MustCompile(`\b(Bearer\s+)([A-Za-z0-9\-._~+/]+=*)`),
			markers: []string{"Bearer"},
			secret:  bareSecret,
			value:   2,
		},
		// Generic key/secret/token/password assignments (YAML / .env / plain text).
		// Includes aws_secret* so coverage is consistent with the JSON pattern below.
		// Only the value is replaced, so the key and separator are kept.
		// The value arm handles double-quoted, single-quoted, and bare values so
		// multi-word quoted secrets (e.g. password: "my secret") are fully redacted.
		// Values that read as prose or placeholders are left alone; see isSecret.
		{
			re:        regexp.MustCompile(`(?i)\b` + keyNames + `\b([ \t]*[:=][ \t]*)("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\S+)`),
			markers:   []string{"api", "secret", "token", "password", "passwd", "credentials"},
			lowerCase: true,
			secret:    isSecret,
			value:     3,
		},
		// JSON-format secrets: "key": "value" — the [:=] pattern above misses
		// quoted JSON keys/values because of surrounding double-quote chars.
		// Captures the separator whitespace to preserve original formatting.
		// The value pattern handles quoted strings with escape sequences and
		// scalar non-string types (number, boolean, null) without consuming
		// JSON structural delimiters like commas or closing braces. The
		// value becomes the string "[REDACTED]" so the JSON stays valid.
		{
			re:        regexp.MustCompile(`(?i)"\b` + keyNames + `\b"(\s*:\s*)("(?:[^"\\]|\\.)*"|true|false|null|[0-9.eE+\-]+)`),
			markers:   []string{"api", "secret", "token", "password", "passwd", "credentials"},
			lowerCase: true,
			secret:    jsonSecret,
			value:     3,
			valueRepl: `"[REDACTED]"`,
		},
	}

	// Markers for case-insensitive patterns are compared against a lower-cased
	// copy of the input, so normalize them here rather than relying on every
	// caller to hand-lowercase their entries.
	for i := range patterns {
		if !patterns[i].lowerCase {
			continue
		}
		for j, m := range patterns[i].markers {
			patterns[i].markers[j] = strings.ToLower(m)
		}
	}
}

// Redact replaces secret patterns in text with [REDACTED].
//
// For each pattern, a cheap literal marker check runs first; the regex engine
// is only invoked when a marker is present. The case-insensitive lowered copy
// is computed lazily and reused across patterns that need it.
func Redact(text string) string {
	var lower string
	var lowered bool
	for _, p := range patterns {
		haystack := text
		if p.lowerCase {
			if !lowered {
				lower = strings.ToLower(text)
				lowered = true
			}
			haystack = lower
		}
		// An empty markers slice means "no prefilter" — always run the regex.
		if len(p.markers) > 0 && !containsAny(haystack, p.markers) {
			continue
		}
		var next string
		if p.secret != nil {
			next = replaceValues(text, p)
		} else {
			repl := "[REDACTED]"
			if p.repl != "" {
				repl = p.repl
			}
			next = p.re.ReplaceAllString(text, repl)
		}
		if next != text {
			text = next
			// Redaction happened; invalidate the cached lower copy so
			// subsequent case-insensitive patterns see post-redaction text.
			lowered = false
		}
	}
	return text
}

func containsAny(s string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// replaceValues replaces submatch p.value of every match of p.re with
// [REDACTED] when p.secret accepts it.
func replaceValues(text string, p pattern) string {
	matches := p.re.FindAllStringSubmatchIndex(text, -1)
	if matches == nil {
		return text
	}
	repl := p.valueRepl
	if repl == "" {
		repl = "[REDACTED]"
	}
	var b strings.Builder
	last := 0
	// Matches come in order, so the end of the line a value sits on is
	// found once per line, not once per match.
	lineEnd := -1
	for _, m := range matches {
		start, end := m[2*p.value], m[2*p.value+1]
		if start < 0 {
			continue
		}
		if end > lineEnd {
			lineEnd = len(text)
			if i := strings.IndexByte(text[end:], '\n'); i >= 0 {
				lineEnd = end + i
			}
		}
		sep := ""
		if s := m[2*p.value-2]; s >= 0 {
			sep = text[s:m[2*p.value-1]]
		}
		if !p.secret(text[start:end], sep, text[end:lineEnd]) {
			continue
		}
		b.WriteString(text[last:start])
		b.WriteString(repl)
		last = end
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// isSecret reports whether a value assigned to a secret-named key should
// be redacted. A quoted value is a secret unless it is empty or a template
// reference such as "${TOKEN}"; a bare one is judged by bareSecret.
func isSecret(v, sep, rest string) bool {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		inner := v[1 : len(v)-1]
		return inner != "" && !templateRE.MatchString(strings.TrimSpace(inner))
	}
	return bareSecret(v, sep, rest)
}

// jsonSecret is isSecret for a JSON value: a non-empty string that is not
// a placeholder, or a number. true, false and null hold no secret.
func jsonSecret(v, _, _ string) bool {
	switch {
	case v == "true" || v == "false" || v == "null":
		return false
	case strings.HasPrefix(v, `"`):
		return isSecret(v, "", "")
	}
	return true
}

// minProseSecretLen is the shortest value inside a sentence treated as a
// secret. Shorter words ("x", "v2", "TBD") are prose far more often.
const minProseSecretLen = 4

// bareSecret reports whether an unquoted value is a secret. Placeholders
// never are. A value joined to its key by a bare "=" (PASSWORD=letmein, as
// in a shell, .env file or query string), or one that ends its line or is
// followed by another field (see endsAssignment), is an assignment and is
// always a secret: "password: letmein". A value followed by more words is read
// as prose, as in "token: a string issued by the server", and is a secret
// only when it does not look like a word: it has a digit or a symbol other
// than a hyphen, an inner capital, or at least 12 letters, so "hunter2",
// "MySecret-Token" and "correct-horse-battery-staple" are still redacted.
func bareSecret(v, sep, rest string) bool {
	if placeholder(v) {
		return false
	}
	// Sentence punctuation after a word is not part of it. Placeholders
	// such as ${TOKEN} end in a bracket, so they were checked first.
	word := strings.TrimRight(v, ".,;:!?)")
	if word != "" && placeholder(word) {
		return false
	}
	if sep == "=" || endsAssignment(rest) {
		return true
	}
	if word == "" || len(word) < minProseSecretLen {
		return false
	}
	letters, innerUpper := 0, false
	for i, r := range word {
		switch {
		case unicode.IsLetter(r):
			letters++
			if i > 0 && unicode.IsUpper(r) {
				innerUpper = true
			}
		case r == '-' && i > 0 && i < len(word)-1 && word[i-1] != '-':
			// An inner hyphen joins words: "per-request", "read-only".
		default:
			return true
		}
	}
	return innerUpper || letters >= 12
}

// endsAssignment reports whether the rest of a value's line shows the
// value ends an assignment rather than starting a sentence: nothing but
// whitespace, a comment, a bracketed note ("(production)"), the closing
// quote of a command-line argument, a shell operator, or another
// key=value / key: value field
// ("{password: letmein, user: alice}", "PASSWORD=letmein USER=alice").
func endsAssignment(rest string) bool {
	t := strings.TrimLeft(rest, " \t\r")
	switch {
	case t == "", strings.HasPrefix(t, "#"), strings.HasPrefix(t, "//"),
		strings.ContainsAny(t[:1], "\"'`|&;\\(["):
		return true
	}
	// A field may follow a comma or semicolon: "Bearer abc, Content-Type: x".
	return nextFieldRE.MatchString(strings.TrimLeft(t, ",; \t"))
}

// nextFieldRE matches a line that starts with a key and an assignment.
var nextFieldRE = regexp.MustCompile(`^[A-Za-z_][\w.-]*\s*(?:=|:\s)`)

// templateRE matches a reference to a secret kept elsewhere: <token>,
// ${DB_PASSWORD}, $API_KEY, %TOKEN%, {{ .Token }}, or [REDACTED]. A
// $-reference must be an upper-case variable name, so "$ecret1" is not one.
// References hold only names: "${PASSWORD:-hunter2}" or a template with a
// quoted default carries a secret and is not one.
var templateRE = regexp.MustCompile(`^(?:<[^<>]*>|\$\{[A-Za-z_][A-Za-z0-9_]*\}|\$[A-Z_][A-Z0-9_]*|%[A-Za-z_][A-Za-z0-9_]*%|\{\{[^{}"'|]*\}\}|\[REDACTED\])$`)

// placeholder reports whether an unquoted value stands in for a secret
// rather than being one: a template reference (templateRE), a mask such as
// xxxx or ****, or an elided value ending in "..." or "…".
func placeholder(v string) bool {
	v = strings.TrimSpace(v)
	if templateRE.MatchString(v) || strings.HasSuffix(v, "...") || strings.HasSuffix(v, "…") {
		return true
	}
	return len(v) >= 3 && strings.Trim(v, "xX*") == ""
}
