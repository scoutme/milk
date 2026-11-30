package local

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

// --- buildCanonicalURI ---

func TestBuildCanonicalURI_Empty(t *testing.T) {
	if got := buildCanonicalURI(""); got != "/" {
		t.Errorf("want /, got %q", got)
	}
}

func TestBuildCanonicalURI_SimplePath(t *testing.T) {
	if got := buildCanonicalURI("/v1/models"); got != "/v1/models" {
		t.Errorf("want /v1/models, got %q", got)
	}
}

func TestBuildCanonicalURI_ARNSegment(t *testing.T) {
	// Model ID encoded as a single segment (colons already encoded as %3A by awsURIEncodeModel,
	// slashes as %2F). buildCanonicalURI must re-encode % → %25 so the canonical URI
	// has %253A / %252F as AWS SigV4 requires.
	encoded := awsURIEncodeModel("arn:aws:bedrock:us-east-1::application-inference-profile/abcdef")
	path := "/model/" + encoded + "/converse-stream"
	canonical := buildCanonicalURI(path)

	if canonical == path {
		t.Error("buildCanonicalURI must double-encode percent signs, but got identical path")
	}
	// % in the segment must become %25
	if !containsString(canonical, "%253A") {
		t.Errorf("expected %%253A in canonical URI, got: %s", canonical)
	}
	if !containsString(canonical, "%252F") {
		t.Errorf("expected %%252F in canonical URI, got: %s", canonical)
	}
	// Literal slashes that separate segments must be preserved
	if canonical[:7] != "/model/" {
		t.Errorf("segment separators must not be encoded, got: %s", canonical)
	}
}

// --- awsURIEncodeSegment / awsURIEncodeModel ---

func TestAWSURIEncodeSegment_UnreservedPassthrough(t *testing.T) {
	s := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.~"
	if got := awsURIEncodeSegment(s); got != s {
		t.Errorf("unreserved chars must pass through unchanged, got %q", got)
	}
}

func TestAWSURIEncodeSegment_SpecialChars(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"a:b", "a%3Ab"},
		{"a/b", "a%2Fb"},
		{"a b", "a%20b"},
	}
	for _, c := range cases {
		if got := awsURIEncodeSegment(c.in); got != c.want {
			t.Errorf("awsURIEncodeSegment(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestAWSURIEncodeModel_ARN(t *testing.T) {
	arn := "arn:aws:bedrock:eu-central-1:123456789012:application-inference-profile/qljnat3suz4n"
	got := awsURIEncodeModel(arn)
	// must not contain literal colons or slashes
	for _, c := range []byte(got) {
		if c == ':' || c == '/' {
			t.Errorf("encoded ARN must not contain literal : or /, got: %s", got)
		}
	}
	if got == arn {
		t.Error("ARN must be encoded, got unchanged value")
	}
}

// --- headerTransport ---

func TestHeaderTransport_InjectsHeaders(t *testing.T) {
	var gotReq *http.Request
	mock := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
	tr := &headerTransport{
		inner:   mock,
		headers: map[string]string{"X-Custom": "value", "Authorization": "Bearer tok"},
	}
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/", nil)
	tr.RoundTrip(req) //nolint:errcheck
	if gotReq.Header.Get("X-Custom") != "value" {
		t.Error("X-Custom header not injected")
	}
	if gotReq.Header.Get("Authorization") != "Bearer tok" {
		t.Error("Authorization header not injected")
	}
}

func TestHeaderTransport_DoesNotMutateOriginal(t *testing.T) {
	mock := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
	tr := &headerTransport{inner: mock, headers: map[string]string{"X-Injected": "yes"}}
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/", nil)
	tr.RoundTrip(req) //nolint:errcheck
	if req.Header.Get("X-Injected") != "" {
		t.Error("headerTransport must not mutate the original request")
	}
}

// --- sigv4Transport: smoke test that Authorization header is added ---

func TestSigV4Transport_AddsAuthorizationHeader(t *testing.T) {
	var gotReq *http.Request
	mock := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
	tr := &sigv4Transport{
		inner:   mock,
		region:  "us-east-1",
		service: "bedrock",
		creds:   sigv4Creds{keyID: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
	}
	req, _ := http.NewRequest(http.MethodPost, "http://bedrock-runtime.us-east-1.amazonaws.com/model/x/converse", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	tr.RoundTrip(req) //nolint:errcheck
	auth := gotReq.Header.Get("Authorization")
	if !containsString(auth, "AWS4-HMAC-SHA256") {
		t.Errorf("expected AWS4-HMAC-SHA256 Authorization, got: %s", auth)
	}
	if !containsString(auth, "AKIAIOSFODNN7EXAMPLE") {
		t.Errorf("Authorization must include keyID, got: %s", auth)
	}
}

func TestSigV4Transport_AddsDateAndContentSHA256(t *testing.T) {
	var gotReq *http.Request
	mock := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
	tr := &sigv4Transport{inner: mock, region: "us-east-1", service: "bedrock", creds: sigv4Creds{keyID: "K", secret: "S"}}
	req, _ := http.NewRequest(http.MethodPost, "http://example.amazonaws.com/model/x/converse", bytes.NewReader([]byte(`{}`)))
	tr.RoundTrip(req) //nolint:errcheck
	if gotReq.Header.Get("x-amz-date") == "" {
		t.Error("x-amz-date header missing")
	}
	if gotReq.Header.Get("x-amz-content-sha256") == "" {
		t.Error("x-amz-content-sha256 header missing")
	}
}

func TestSigV4Transport_SessionTokenHeader(t *testing.T) {
	var gotReq *http.Request
	mock := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotReq = r
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
	tr := &sigv4Transport{inner: mock, region: "us-east-1", service: "bedrock", creds: sigv4Creds{keyID: "K", secret: "S", token: "MYTOKEN"}}
	req, _ := http.NewRequest(http.MethodPost, "http://example.amazonaws.com/model/x/converse", nil)
	tr.RoundTrip(req) //nolint:errcheck
	if gotReq.Header.Get("x-amz-security-token") != "MYTOKEN" {
		t.Error("x-amz-security-token header missing or wrong")
	}
}

func TestSigV4Transport_RefreshOn403(t *testing.T) {
	callCount := 0
	var lastAuth string
	mock := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		callCount++
		lastAuth = r.Header.Get("Authorization")
		statusCode := http.StatusForbidden
		if callCount > 1 {
			statusCode = http.StatusOK
		}
		return &http.Response{StatusCode: statusCode, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})

	// Write a tiny credential_process script to a temp file.
	script := `#!/bin/sh
echo '{"AccessKeyId":"NEWKEY","SecretAccessKey":"NEWSECRET","SessionToken":"NEWTOKEN"}'`
	f, err := os.CreateTemp("", "aws-creds-*.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString(script) //nolint:errcheck
	f.Close()
	os.Chmod(f.Name(), 0o700) //nolint:errcheck

	tr := &sigv4Transport{
		inner:      mock,
		region:     "us-east-1",
		service:    "bedrock",
		refreshCmd: f.Name(),
		creds:      sigv4Creds{keyID: "OLDKEY", secret: "OLDSECRET"},
	}
	req, _ := http.NewRequest(http.MethodPost, "http://example.amazonaws.com/model/x/converse", bytes.NewReader([]byte(`{}`)))
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 after refresh, got %d", resp.StatusCode)
	}
	if callCount != 2 {
		t.Errorf("expected 2 round trips (initial + retry), got %d", callCount)
	}
	if !containsString(lastAuth, "NEWKEY") {
		t.Errorf("retry should use refreshed credentials, got Authorization: %s", lastAuth)
	}
}

// The 403-refresh retry must re-send the FULL request body: Clone shares the
// Body reference with the clone, so a per-attempt ReadAll drains the caller's
// request after the first attempt — the retry then goes out with an empty
// body against the original ContentLength (seen live against Bedrock: a bare
// HTML 400 from the front door; HTTP/1.1 rejects it client-side as
// "ContentLength=N with Body length 0").
func TestSigV4RefreshRetryResendsFullBody(t *testing.T) {
	payload := `{"messages":[{"role":"user","content":"ping"}],"padding":"` +
		strings.Repeat("x", 4096) + `"}`
	var bodies []string
	var lengths []int64
	mock := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("reading body in mock: %v", err)
		}
		bodies = append(bodies, string(b))
		lengths = append(lengths, r.ContentLength)
		status := http.StatusForbidden
		if len(bodies) > 1 {
			status = http.StatusOK
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})

	script := `#!/bin/sh
echo '{"AccessKeyId":"NEWKEY","SecretAccessKey":"NEWSECRET","SessionToken":"NEWTOKEN"}'`
	f, err := os.CreateTemp("", "aws-creds-body-*.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString(script) //nolint:errcheck
	f.Close()
	os.Chmod(f.Name(), 0o700) //nolint:errcheck

	tr := &sigv4Transport{
		inner:      mock,
		region:     "us-east-1",
		service:    "bedrock",
		refreshCmd: f.Name(),
		// no initial credentials: the first attempt must fail 403 so the
		// refresh path runs.
	}
	req, err := http.NewRequest(http.MethodPost, "http://example.amazonaws.com/model/x/converse", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 after refresh, got %d", resp.StatusCode)
	}
	if len(bodies) != 2 {
		t.Fatalf("expected 2 attempts, got %d", len(bodies))
	}
	if bodies[0] != payload {
		t.Errorf("attempt 1 sent %d bytes, want %d", len(bodies[0]), len(payload))
	}
	if bodies[1] != payload {
		t.Errorf("refresh retry sent %d bytes, want %d — drained-body regression", len(bodies[1]), len(payload))
	}
	for i, cl := range lengths {
		if cl != int64(len(payload)) {
			t.Errorf("attempt %d ContentLength = %d, want %d", i+1, cl, len(payload))
		}
	}
}

// --- regionFromBedrockURL ---

func TestRegionFromBedrockURL(t *testing.T) {
	cases := []struct {
		url    string
		region string
	}{
		{"https://bedrock-runtime.eu-central-1.amazonaws.com", "eu-central-1"},
		{"https://bedrock-runtime.us-east-1.amazonaws.com/model/x", "us-east-1"},
		{"http://localhost:8080", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := regionFromBedrockURL(c.url); got != c.region {
			t.Errorf("regionFromBedrockURL(%q) = %q, want %q", c.url, got, c.region)
		}
	}
}

// --- tokenCmdTransport ---

func TestTokenCmdTransport_FetchesToken(t *testing.T) {
	var gotAuth string
	inner := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotAuth = r.Header.Get("Authorization")
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
	tr := &tokenCmdTransport{inner: inner, cmd: "echo mytoken"}
	req, _ := http.NewRequest("GET", "http://example.com", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp.Body.Close()
	if gotAuth != "Bearer mytoken" {
		t.Errorf("want 'Bearer mytoken', got %q", gotAuth)
	}
}

func TestTokenCmdTransport_CachesToken(t *testing.T) {
	calls := 0
	inner := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
	tr := &tokenCmdTransport{inner: inner, cmd: "echo tok"}
	req, _ := http.NewRequest("GET", "http://example.com", nil)
	for i := 0; i < 3; i++ {
		resp, _ := tr.RoundTrip(req)
		resp.Body.Close()
	}
	// token command is only called once; inner is called 3 times
	if tr.token != "tok" {
		t.Errorf("expected cached token 'tok', got %q", tr.token)
	}
	if calls != 3 {
		t.Errorf("expected 3 inner calls, got %d", calls)
	}
}

func TestTokenCmdTransport_RefreshesOn401(t *testing.T) {
	attempt := 0
	inner := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempt++
		if attempt == 1 {
			return &http.Response{StatusCode: 401, Body: io.NopCloser(bytes.NewReader(nil))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(nil))}, nil
	})
	tr := &tokenCmdTransport{inner: inner, cmd: "echo newtoken"}
	req, _ := http.NewRequest("GET", "http://example.com", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("expected 200 after refresh, got %d", resp.StatusCode)
	}
	if attempt != 2 {
		t.Errorf("expected 2 inner calls (original + retry), got %d", attempt)
	}
}

func TestTokenCmdTransport_EmptyOutputError(t *testing.T) {
	tr := &tokenCmdTransport{inner: http.DefaultTransport, cmd: "echo ''"}
	_, err := tr.fetchToken()
	if err == nil {
		t.Error("expected error for empty token output")
	}
}

// --- helpers ---

func containsString(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || findSubstring(s, sub))
}

func findSubstring(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
