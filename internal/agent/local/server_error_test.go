package local

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

func TestServerError(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{402, `{"error":{"message":"Insufficient Balance","code":"x"}}`, "inference server error 402: Insufficient Balance — this account has no credit left with the provider"},
		{401, `{"detail":"Invalid API Key"}`, "inference server error 401: Invalid API Key — check the API key"},
		{400, `{"object":"error","message":"Invalid model: nope"}`, "inference server error 400: Invalid model: nope"},
		{400, `[{"error":{"message":"bad field"}}]`, "inference server error 400: bad field"},
		{502, "<html>bad gateway</html>\n", "inference server error 502: <html>bad gateway</html>"},
		{500, `{"code":7}`, `inference server error 500: {"code":7}`},
	} {
		if got := serverError(tc.status, []byte(tc.body)).Error(); got != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
	}
}

// Summarize is also the wizard's "does it answer?" check: a rejection must
// say why, not that the response had no choices.
func TestSummarize_ReportsRejection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":{"message":"Insufficient Balance"}}`))
	}))
	defer srv.Close()
	a := NewFromConfig(config.AgentConfig{Name: "x", URL: srv.URL, Model: "m"})
	if _, _, err := a.Summarize(context.Background(), "hi"); err == nil || !strings.Contains(err.Error(), "no credit left") {
		t.Fatalf("err = %v", err)
	}
}
