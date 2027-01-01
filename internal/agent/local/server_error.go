package local

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// serverError turns a service's rejection into one readable line: its own
// message instead of the JSON around it, and what to do when the status says
// so. The full body is in milk.log.
func serverError(status int, body []byte) error {
	msg := strings.TrimSpace(string(body))
	var doc any
	if json.Unmarshal(body, &doc) == nil {
		if s := errorMessage(doc); s != "" {
			msg = s
		}
	}
	hint := ""
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		hint = " — check the API key"
	case http.StatusPaymentRequired:
		hint = " — this account has no credit left with the provider"
	}
	return fmt.Errorf("inference server error %d: %s%s", status, msg, hint)
}

// errorMessage finds the text in the shapes services use: {"error": {"message"}},
// {"error": "…"}, {"message"}, {"detail"}, or any of them in a list.
func errorMessage(v any) string {
	switch v := v.(type) {
	case string:
		return strings.TrimSpace(v)
	case []any:
		if len(v) > 0 {
			return errorMessage(v[0])
		}
	case map[string]any:
		for _, k := range []string{"error", "message", "detail"} {
			if s := errorMessage(v[k]); s != "" {
				return s
			}
		}
	}
	return ""
}
