package telegram

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The HTTP client's errors embed the full request URL, so a failed Ping used
// to surface `Get "https://api.telegram.org/bot<token>/getMe": …` verbatim in
// the TUI transcript, on ACP stderr, and in debug logs (the oversight ping
// failure warning). The token must never leave the package.
func TestPingErrorRedactsToken(t *testing.T) {
	const token = "7123456789:AA-test-secret-token"
	n := New(Config{APIBase: "http://127.0.0.1:1", Token: token, ChatID: 1})
	err := n.Ping(context.Background())
	if err == nil {
		t.Fatal("Ping against a refused endpoint must fail")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("token leaked in Ping error: %v", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("expected [redacted] marker in error, got: %v", err)
	}
}

func TestRedactToken(t *testing.T) {
	const token = "123456:ABC_def-ghi"
	cases := []struct {
		name string
		err  error
		want string // expected error string
	}{
		{"nil", nil, ""},
		{"token absent", errors.New(`Get "https://example.invalid/x": boom`),
			`Get "https://example.invalid/x": boom`},
		{"token in url", errors.New(`Get "https://api.telegram.org/bot` + token + `/getMe": dial tcp`),
			`Get "https://api.telegram.org/bot[redacted]/getMe": dial tcp`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RedactToken(c.err, token)
			if c.err == nil {
				if got != nil {
					t.Fatalf("nil in, got %v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("expected an error back")
			}
			if got.Error() != c.want {
				t.Fatalf("got %q, want %q", got.Error(), c.want)
			}
			if strings.Contains(got.Error(), token) {
				t.Fatalf("token leaked: %v", got)
			}
		})
	}
	// An empty token has nothing to strip: the error comes back unchanged.
	orig := errors.New("boom")
	if got := RedactToken(orig, ""); got != orig {
		t.Fatalf("empty token must return the original error, got %v", got)
	}
}
