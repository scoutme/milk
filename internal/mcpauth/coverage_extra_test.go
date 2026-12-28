package mcpauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseAuthTimeout(t *testing.T) {
	if got := parseAuthTimeout(""); got != defaultAuthTimeout {
		t.Errorf("empty = %v, want %v", got, defaultAuthTimeout)
	}
	if got := parseAuthTimeout("5m"); got != 5*time.Minute {
		t.Errorf("5m = %v", got)
	}
	if got := parseAuthTimeout("bogus"); got != defaultAuthTimeout {
		t.Errorf("bogus = %v, want default", got)
	}
	if got := parseAuthTimeout("-3s"); got != defaultAuthTimeout {
		t.Errorf("negative = %v, want default", got)
	}
	if got := parseAuthTimeout("0s"); got != defaultAuthTimeout {
		t.Errorf("zero = %v, want default", got)
	}
}

func TestBuildAuthURL_ExistingQuery(t *testing.T) {
	got := buildAuthURL("https://a.example/authorize?tenant=1", "cid", "http://127.0.0.1:1/cb", "ch", "st", nil)
	if !strings.Contains(got, "authorize?tenant=1&") {
		t.Errorf("existing query must be joined with &, got %q", got)
	}
	if strings.Contains(got, "scope=") {
		t.Errorf("no scopes given, scope param must be absent: %q", got)
	}
	got2 := buildAuthURL("https://a.example/authorize", "cid", "http://127.0.0.1:1/cb", "ch", "st", []string{"read", "write"})
	if !strings.Contains(got2, "authorize?") || !strings.Contains(got2, "scope=read+write") {
		t.Errorf("fresh query / scopes: %q", got2)
	}
}

// TestWaitForCallback_Branches exercises each rejection path of the loopback
// callback server directly: error param, state mismatch, missing code, and
// the success path — all served by a real listener on 127.0.0.1.
func TestWaitForCallback_Branches(t *testing.T) {
	cases := []struct {
		name    string
		query   string
		wantErr string
		want    string
	}{
		{"success", "code=abc123&state=s1", "", "abc123"},
		{"error param", "error=access_denied&state=s1", "authorization denied", ""},
		{"state mismatch", "code=abc&state=WRONG", "state mismatch", ""},
		{"missing code", "state=s1", "no authorization code", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			type res struct {
				code string
				err  error
			}
			done := make(chan res, 1)
			go func() {
				code, err := waitForCallback(ctx, ln, "s1", 4*time.Second)
				done <- res{code, err}
			}()
			u := fmt.Sprintf("http://%s/callback?%s", ln.Addr().String(), tc.query)
			resp, err := http.Get(u) //nolint:bodyclose // closed by resp.Body.Close below
			if err != nil {
				t.Fatalf("callback request: %v", err)
			}
			resp.Body.Close()
			got := <-done
			if tc.wantErr == "" {
				if got.err != nil || got.code != tc.want {
					t.Fatalf("got (%q, %v), want (%q, nil)", got.code, got.err, tc.want)
				}
			} else {
				if got.err == nil || !strings.Contains(got.err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", got.err, tc.wantErr)
				}
			}
		})
	}
}

func TestWaitForCallback_ContextCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := waitForCallback(ctx, ln, "s", 10*time.Second); err == nil {
		t.Fatal("cancelled ctx must return an error")
	}
}

func TestPostForm_ErrorBranches(t *testing.T) {
	ctx := context.Background()

	// Transport-level failure: unreachable port.
	_, err := postForm(ctx, "http://127.0.0.1:1/token", nil)
	if err == nil {
		t.Error("unreachable token endpoint must error")
	}

	// Invalid request URL → NewRequest fails.
	if _, err := postForm(ctx, "://not-a-url", nil); err == nil {
		t.Error("malformed endpoint must error")
	}

	// Non-JSON body → invalid-response error carrying the status.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, "<html>gateway</html>")
	}))
	defer srv.Close()
	if _, err := postForm(ctx, srv.URL, nil); err == nil || !strings.Contains(err.Error(), "invalid response") {
		t.Errorf("non-JSON error body: %v", err)
	}

	// JSON error object from the token endpoint.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{
			"error": "invalid_grant", "error_description": "expired",
		})
	}))
	defer srv2.Close()
	if _, err := postForm(ctx, srv2.URL, nil); err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Errorf("error object: %v", err)
	}

	// Valid JSON, non-2xx without an error field → status error.
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"access_token": "x"}`)
	}))
	defer srv3.Close()
	if _, err := postForm(ctx, srv3.URL, nil); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Errorf("status error: %v", err)
	}

	// 2xx but missing access_token.
	srv4 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"token_type": "bearer"}`)
	}))
	defer srv4.Close()
	if _, err := postForm(ctx, srv4.URL, nil); err == nil || !strings.Contains(err.Error(), "missing access_token") {
		t.Errorf("missing access_token: %v", err)
	}
}

func TestExchangeAndRefresh_ErrorPropagation(t *testing.T) {
	ctx := context.Background()
	// Transport error propagates from ExchangeCode / RefreshAccessToken.
	if _, err := ExchangeCode(ctx, "http://127.0.0.1:1/token", "c", "v", "id", "", "rb"); err == nil {
		t.Error("ExchangeCode transport error must propagate")
	}
	if _, err := RefreshAccessToken(ctx, "http://127.0.0.1:1/token", "rt", "id", "secret"); err == nil {
		t.Error("RefreshAccessToken transport error must propagate")
	}

	// Client-secret branch: the secret must be included in the form.
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotBody = r.Form.Encode()
		fmt.Fprint(w, `{"access_token":"at","refresh_token":"rt","token_type":"Bearer"}`)
	}))
	defer srv.Close()
	if _, err := ExchangeCode(ctx, srv.URL, "c", "v", "id", "s3cret", "rb"); err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	if !strings.Contains(gotBody, "client_secret=s3cret") {
		t.Errorf("client_secret missing from form: %q", gotBody)
	}
	if _, err := RefreshAccessToken(ctx, srv.URL, "rt", "id", "s3cret"); err != nil {
		t.Fatalf("RefreshAccessToken: %v", err)
	}
	if !strings.Contains(gotBody, "client_secret=s3cret") {
		t.Errorf("client_secret missing from refresh form: %q", gotBody)
	}
	// Empty secret: no client_secret field.
	if _, err := ExchangeCode(ctx, srv.URL, "c", "v", "id", "", "rb"); err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	if strings.Contains(gotBody, "client_secret") {
		t.Errorf("empty secret must omit client_secret: %q", gotBody)
	}
}

func TestRegisterClient_ErrorBranches(t *testing.T) {
	ctx := context.Background()

	// Transport failure.
	if _, err := RegisterClient(ctx, "http://127.0.0.1:1/register", "http://cb", nil); err == nil {
		t.Error("unreachable registration endpoint must error")
	}

	// Non-2xx with a plain-text body → status error (no DCR error object).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, "nope")
	}))
	defer srv.Close()
	if _, err := RegisterClient(ctx, srv.URL, "http://cb", nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("status error: %v", err)
	}

	// 2xx with invalid JSON.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "{oops")
	}))
	defer srv2.Close()
	if _, err := RegisterClient(ctx, srv2.URL, "http://cb", nil); err == nil || !strings.Contains(err.Error(), "invalid response") {
		t.Errorf("invalid JSON: %v", err)
	}

	// 2xx JSON but no client_id.
	srv3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"client_name": "milk"}`)
	}))
	defer srv3.Close()
	if _, err := RegisterClient(ctx, srv3.URL, "http://cb", []string{"a", "b"}); err == nil || !strings.Contains(err.Error(), "missing client_id") {
		t.Errorf("missing client_id: %v", err)
	}
}

func TestLoadToken_CorruptJSON(t *testing.T) {
	withTempMilkHome(t)
	dir, err := storeDir()
	if err != nil {
		t.Fatal(err)
	}
	path := tokenFileName("corrupt-server")
	if err := os.WriteFile(filepath.Join(dir, path), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadToken("corrupt-server"); err == nil {
		t.Fatal("corrupt token file must error")
	}
}

func TestDiscoveryOriginOfErrors(t *testing.T) {
	if _, err := originOf("%zz"); err == nil {
		t.Error("invalid URL must error")
	}
	if _, err := originOf("just-a-host"); err == nil {
		t.Error("missing scheme/host must error")
	}
}

func TestFetchJSON_Non2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	var dst map[string]any
	if err := fetchJSON(t.Context(), srv.URL, &dst); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Errorf("fetchJSON non-2xx: %v", err)
	}
	// Bad request construction.
	if err := fetchJSON(t.Context(), "://bad", &dst); err == nil {
		t.Error("malformed URL must error")
	}
}

// TestOpenURL intercepts the opener spawn through the execCommand seam, so no
// platform — Windows, macOS or Linux — ever opens a real browser window during
// test runs: the previous implementation spawned the genuine opener and popped
// an about:blank tab on every desktop run. It still exercises Start() on the
// returned cmd (a harmless no-op process stands in for the opener).
func TestOpenURL(t *testing.T) {
	orig := execCommand
	t.Cleanup(func() { execCommand = orig })

	var gotName string
	var gotArgs []string
	execCommand = func(name string, args ...string) *exec.Cmd {
		gotName, gotArgs = name, args
		if runtime.GOOS == "windows" {
			return exec.Command("cmd", "/c", "exit", "0")
		}
		return exec.Command("true")
	}

	// Must return promptly (Start, not Run) with no error once spawned.
	if err := OpenURL("about:blank"); err != nil {
		t.Fatalf("OpenURL: %v", err)
	}
	wantName, _ := openURLCommand(runtime.GOOS, "about:blank")
	if gotName != wantName {
		t.Errorf("spawned opener = %q, want %q", gotName, wantName)
	}
	if len(gotArgs) == 0 || gotArgs[len(gotArgs)-1] != "about:blank" {
		t.Errorf("args = %q, want url as last argument", gotArgs)
	}
}

// TestOpenURLCommand pins the per-platform opener command for every GOOS on
// any host, so the darwin/windows branches stay covered without a Mac or
// Windows runner.
func TestOpenURLCommand(t *testing.T) {
	cases := []struct {
		goos     string
		wantName string
		wantArgs []string
	}{
		{"darwin", "open", []string{"about:blank"}},
		{"windows", "cmd", []string{"/c", "start", "", "about:blank"}},
		{"linux", "xdg-open", []string{"about:blank"}},
	}
	for _, c := range cases {
		name, args := openURLCommand(c.goos, "about:blank")
		if name != c.wantName {
			t.Errorf("openURLCommand(%s) name = %q, want %q", c.goos, name, c.wantName)
		}
		if strings.Join(args, "\x00") != strings.Join(c.wantArgs, "\x00") {
			t.Errorf("openURLCommand(%s) args = %q, want %q", c.goos, args, c.wantArgs)
		}
	}
}

// TestWaitForCallback_ShutdownFallsBackToClose covers the deferred shutdown
// sequence: a client that sends partial request headers and then stalls keeps
// its connection in header-read (StateActive), which is exactly what
// Shutdown's 2s grace waits on — the grace expires, Shutdown returns an error,
// and the forced Close fallback runs. Every other test here exits through the
// graceful path; this is the branch codecov flagged as missing lines on #566.
func TestWaitForCallback_ShutdownFallsBackToClose(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c, derr := net.Dial("tcp", ln.Addr().String())
		if derr != nil {
			return
		}
		defer c.Close()
		// Request line + partial headers, never terminated: the server is
		// actively reading, never idle, so Shutdown cannot finish early.
		_, _ = c.Write([]byte("GET /callback?code=x HTTP/1.1\r\nHost: 127.0.0.1\r\n"))
		time.Sleep(3 * time.Second) // outlive Shutdown's 2s grace
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Short callback timeout: waitForCallback returns on time.After and its
	// defer runs Shutdown → (grace expires) → Close.
	if _, err := waitForCallback(ctx, ln, "s1", 300*time.Millisecond); err == nil {
		t.Fatal("timeout path must return an error")
	}
}
