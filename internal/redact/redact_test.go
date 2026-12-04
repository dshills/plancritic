package redact

import (
	"strings"
	"testing"
)

func TestRedactAWSKey(t *testing.T) {
	input := "key is AKIAIOSFODNN7EXAMPLE and more text"
	got := Redact(input)
	if strings.Contains(got, "AKIAIOSFODNN7EXAMPLE") {
		t.Error("AWS key should be redacted")
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Error("expected [REDACTED] replacement")
	}
}

func TestRedactBearerToken(t *testing.T) {
	input := "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc123"
	got := Redact(input)
	if strings.Contains(got, "eyJhbGciOiJIUzI1NiJ9") {
		t.Error("Bearer token should be redacted")
	}
}

func TestRedactPrivateKey(t *testing.T) {
	input := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA0Z3VS5JJcds3xfn/ygWyF8PbnGH\n-----END RSA PRIVATE KEY-----"
	got := Redact(input)
	if strings.Contains(got, "MIIEpAIBAAKCAQEA0Z3VS5JJcds3xfn") {
		t.Error("private key should be redacted")
	}
}

func TestRedactGenericSecrets(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"api_key", "api_key=sk-1234567890abcdef"},
		{"token", "token: ghp_abcdef1234567890"},
		{"password", "password=hunter2"},
		{"api-secret", "api-secret: mysecretvalue"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Redact(tt.input)
			if !strings.Contains(got, "[REDACTED]") {
				t.Errorf("expected redaction for %q, got: %s", tt.name, got)
			}
		})
	}
}

func TestRedactPreservesNonSecrets(t *testing.T) {
	input := "This is a normal plan step with no secrets."
	got := Redact(input)
	if got != input {
		t.Errorf("non-secret text was modified: %s", got)
	}
}

func TestRedactJSONContextSecrets(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"json_api_key", `{"api_key": "sk-1234567890abcdef"}`},
		{"json_api_secret", `{"api_secret": "supersecretvalue"}`},
		{"json_token", `{"token": "ghp_abcdef1234567890"}`},
		{"json_password", `{"password": "hunter2"}`},
		{"json_aws_secret", `{"aws_secret_access_key": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}`},
		{"json_credentials", `{"credentials": "my-secret-creds"}`},
		{"json_secret_key", `{"secret_key": "topsecret"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Redact(tt.input)
			if !strings.Contains(got, "[REDACTED]") {
				t.Errorf("expected redaction for JSON %q, got: %s", tt.name, got)
			}
		})
	}
}

func TestRedactJSONEscapedQuote(t *testing.T) {
	input := `{"password": "p@ss\"word"}`
	got := Redact(input)
	if strings.Contains(got, "p@ss") {
		t.Error("escaped-quote JSON secret should be fully redacted")
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Error("expected [REDACTED] in output")
	}
}

func TestRedactJSONCompactDoesNotOverredact(t *testing.T) {
	// Compact JSON without spaces: structural delimiters must not be consumed.
	input := `{"api_key":"secret123","other":"safe"}`
	got := Redact(input)
	if strings.Contains(got, "secret123") {
		t.Error("compact JSON secret value should be redacted")
	}
	if !strings.Contains(got, `"other":"safe"`) {
		t.Errorf("unrelated compact JSON field should be preserved, got: %s", got)
	}
}

func TestRedactJSONPreservesKey(t *testing.T) {
	input := `{"api_key": "sk-supersecret123", "other": "safe"}`
	got := Redact(input)
	if strings.Contains(got, "sk-supersecret123") {
		t.Error("JSON secret value should be redacted")
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Error("expected [REDACTED] in output")
	}
	if !strings.Contains(got, `"other": "safe"`) {
		t.Error("unrelated JSON field should be preserved")
	}
	// Key name must be preserved so redacted output remains diagnostic.
	if !strings.Contains(got, "api_key") {
		t.Error("key name should be preserved in redacted output")
	}
}

// Specs and plans describe secrets in prose. None of these hold one, and
// redacting them would show the model a document with holes in it.
func TestRedactLeavesProseAlone(t *testing.T) {
	for _, input := range []string{
		"4. Bearer tokens: the word Bearer followed by a token",
		"Set the Authorization header to Bearer <token>.",
		"ANTHROPIC_API_KEY: the provider credential",
		"Never put token=ghp_... in a URL.",
		"The token: a string issued by the server.",
		"password: required, at least 12 characters",
		"Token: see below",
		"Bearer tokens, which expire hourly, are refreshed.",
		"token: per-request, never cached",
		"DB_PASSWORD=${DB_PASSWORD}",
		"api_key: $OPENAI_API_KEY",
		"password: <token>",
		`password: ""`,
		"password: ********",
		"API_KEY_FILE: /run/secrets/key",
		`{"token": "${TOKEN}", "password": "", "api_key": null}`,
	} {
		if got := Redact(input); got != input {
			t.Errorf("Redact(%q) = %q, want it unchanged", input, got)
		}
	}
}

func TestRedactKeepsKeyAndRedactsValue(t *testing.T) {
	tests := []struct{ input, want string }{
		// A value that ends its line is an assignment, whatever it looks like.
		{"password: letmein", "password: [REDACTED]"},
		{"password: hello!", "password: [REDACTED]"},
		{"credentials: x", "credentials: [REDACTED]"},
		{"password: hunter # dev only", "password: [REDACTED] # dev only"},
		{"Authorization: Bearer abcdefgh", "Authorization: Bearer [REDACTED]"},
		{`curl -H "Authorization: Bearer abcdefgh" https://api`, `curl -H "Authorization: Bearer [REDACTED]" https://api`},
		{"DB_PASSWORD=s3cr3t-value", "DB_PASSWORD=[REDACTED]"},
		{"OPENAI_API_KEY=sk-proj-abc123", "OPENAI_API_KEY=[REDACTED]"},
		{`password: "two words"`, "password: [REDACTED]"},
		// Inside a sentence, a value that does not look like a word.
		{"password: hunter2 for dev", "password: [REDACTED] for dev"},
		{"token: HunterTwo is set", "token: [REDACTED] is set"},
		{"password: correct-horse-battery-staple was leaked", "password: [REDACTED] was leaked"},
		{"token: MySecret-Token was leaked", "token: [REDACTED] was leaked"},
		{"token=ghp_abcdef1234567890 and token: the rest", "token=[REDACTED] and token: the rest"},
		// Inline fields and shell commands are assignments too.
		{"{password: letmein, username: alice}", "{password: [REDACTED] username: alice}"},
		{"PASSWORD=letmein USER=alice ./run", "PASSWORD=[REDACTED] USER=alice ./run"},
		{"PASSWORD=letmein && make test", "PASSWORD=[REDACTED] && make test"},
		{"password: !!!", "password: [REDACTED]"},
		{"PASSWORD=letmein ./run", "PASSWORD=[REDACTED] ./run"},
		{"token: 1234 used in production", "token: [REDACTED] used in production"},
		{"password:\ntoken: hunter2", "password:\ntoken: [REDACTED]"},
		{`{"password":" "}`, `{"password":"[REDACTED]"}`},
		{`password: "${PASSWORD:-hunter2}"`, "password: [REDACTED]"},
		{`secret_key: "{{ .Key | default 's3cret' }}"`, "secret_key: [REDACTED]"},
		{"Authorization: Bearer abcdefgh (production)", "Authorization: Bearer [REDACTED] (production)"},
		{"Authorization: Bearer abcdefgh, Content-Type: application/json", "Authorization: Bearer [REDACTED], Content-Type: application/json"},
		// Quoted values are redacted unless they are a template reference.
		{`password: "$ecret123"`, "password: [REDACTED]"},
		{`password: "xxxxxxxx"`, "password: [REDACTED]"},
		{`token: "ghp_..."`, "token: [REDACTED]"},
		// JSON keeps its shape.
		{`{"DB_PASSWORD":"hunter2","user":"x"}`, `{"DB_PASSWORD":"[REDACTED]","user":"x"}`},
		{`{"token": 12345}`, `{"token": "[REDACTED]"}`},
	}
	for _, tt := range tests {
		if got := Redact(tt.input); got != tt.want {
			t.Errorf("Redact(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestBareSecretInsideASentence(t *testing.T) {
	const rest = " and more words"
	tests := []struct {
		v    string
		want bool
	}{
		{"the", false},
		{"followed", false},
		{"required,", false},
		{"read-only", false},
		{"hunter", false},
		{"v2", false},
		{"1234", true},
		{"hunter2", true},
		{"hello!x", true},
		{"mysecretvalue", true},
		{"HunterTwo", true},
		{"sk-1234", true},
		{"-abcdef", true},
		{"ab--cdef", true},
		{"<token>", false},
		{"ghp_...", false},
		{"xxxxxxxx", false},
		{"[REDACTED]", false},
	}
	for _, tt := range tests {
		if got := bareSecret(tt.v, ": ", rest); got != tt.want {
			t.Errorf("bareSecret(%q) = %v, want %v", tt.v, got, tt.want)
		}
	}
}
