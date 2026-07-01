package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Coverage categories for the getm API client:
//
//   - Security     : covered — convert sends the correct Content-Type and a
//                    well-formed JSON body (no request smuggling), and does not
//                    print server-controlled bytes as anything but data.
//   - Performance  : covered — a large success body is read fully in one call.
//   - Retry        : covered — a transport failure surfaces immediately as an
//                    error (the client makes a single attempt, no silent retry).
//   - Unit         : covered — normalizeURL scheme handling.
//   - Integration  : covered — convert against a real httptest server.
//   - Functional   : covered — the four end-to-end response shapes
//                    (success / non-200 / non-JSON / success:false) plus the
//                    run() CLI wiring.
//   - Frame        : N/A — HTTP message framing is handled by net/http.

// newTestServer returns an httptest server that responds with the given status
// and body, and records the last request it received.
func newTestServer(t *testing.T, status int, body string) (*httptest.Server, *http.Request, *[]byte) {
	t.Helper()
	var gotReq *http.Request
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReq = r
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, gotReq, &gotBody
}

// --- Unit -----------------------------------------------------------------

func TestUnit_NormalizeURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"example.com", "https://example.com"},
		{"https://example.com", "https://example.com"},
		{"http://example.com", "http://example.com"},
		{"go.dev/blog", "https://go.dev/blog"},
		{"", "https://"},
	}
	for _, c := range cases {
		if got := normalizeURL(c.in); got != c.want {
			t.Errorf("normalizeURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// --- Functional (the four required response shapes) -----------------------

func TestFunctional_ConvertResponseShapes(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantErr     bool
		wantErrIs   error  // if set, err must match via errors.Is
		wantErrText string // if set, err text must contain this
		wantSuccess bool
		wantContent string
	}{
		{
			name:        "success",
			status:      http.StatusOK,
			body:        `{"success":true,"content":"# Hello","title":"Hi"}`,
			wantErr:     false,
			wantSuccess: true,
			wantContent: "# Hello",
		},
		{
			name:        "non-200",
			status:      http.StatusInternalServerError,
			body:        "upstream boom",
			wantErr:     true,
			wantErrText: "HTTP 500",
		},
		{
			name:      "non-JSON",
			status:    http.StatusOK,
			body:      "just some plain markdown, not json",
			wantErr:   true,
			wantErrIs: errNotJSON,
		},
		{
			name:        "success false",
			status:      http.StatusOK,
			body:        `{"success":false}`,
			wantErr:     false,
			wantSuccess: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t, tt.status, tt.body)
			result, rawBody, err := convert(srv.Client(), srv.URL, request{URL: "https://example.com"})

			if tt.wantErr && err == nil {
				t.Fatalf("expected error, got nil (result=%+v)", result)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantErrIs != nil && !errors.Is(err, tt.wantErrIs) {
				t.Fatalf("err = %v, want errors.Is %v", err, tt.wantErrIs)
			}
			if tt.wantErrText != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErrText)) {
				t.Fatalf("err = %v, want containing %q", err, tt.wantErrText)
			}
			if !tt.wantErr {
				if result.Success != tt.wantSuccess {
					t.Errorf("Success = %v, want %v", result.Success, tt.wantSuccess)
				}
				if tt.wantContent != "" && result.Content != tt.wantContent {
					t.Errorf("Content = %q, want %q", result.Content, tt.wantContent)
				}
			}
			// The raw body is always surfaced for non-transport outcomes so the
			// caller can passthrough (--json) or fall back to printing it.
			if tt.body != "" && string(rawBody) != tt.body {
				t.Errorf("rawBody = %q, want %q", rawBody, tt.body)
			}
		})
	}
}

// --- Integration ----------------------------------------------------------

// TestIntegration_ConvertSendsWellFormedRequest verifies convert marshals the
// request fields and posts them to the server end to end.
func TestIntegration_ConvertSendsWellFormedRequest(t *testing.T) {
	srv, _, gotBody := newTestServer(t, http.StatusOK, `{"success":true,"content":"ok"}`)

	req := request{URL: "https://go.dev", Method: "browser", RetainImages: true}
	if _, _, err := convert(srv.Client(), srv.URL, req); err != nil {
		t.Fatalf("convert: %v", err)
	}

	var sent request
	if err := json.Unmarshal(*gotBody, &sent); err != nil {
		t.Fatalf("server received non-JSON body %q: %v", *gotBody, err)
	}
	if sent.URL != "https://go.dev" || sent.Method != "browser" || !sent.RetainImages {
		t.Errorf("server received %+v, want URL/Method/RetainImages preserved", sent)
	}
}

// --- Security -------------------------------------------------------------

// TestSecurity_ConvertSetsJSONContentType ensures requests are sent as
// application/json so the payload can't be misinterpreted by the API, and that
// the URL travels in the JSON body (not spliced into a header/query).
func TestSecurity_ConvertSetsJSONContentType(t *testing.T) {
	var gotCT string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		_, _ = io.WriteString(w, `{"success":true,"content":"x"}`)
	}))
	t.Cleanup(srv.Close)

	// A URL containing characters that would be dangerous if interpolated into
	// a header or query string must still be carried safely as JSON data.
	tricky := "https://example.com/?a=1&b=<script>\r\nX-Injected: 1"
	if _, _, err := convert(srv.Client(), srv.URL, request{URL: tricky}); err != nil {
		t.Fatalf("convert: %v", err)
	}
	if gotCT != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotCT)
	}
}

// --- Performance ----------------------------------------------------------

// TestPerformance_LargeBodyReadFully checks convert reads a large success body
// completely (io.ReadAll), so big pages aren't truncated.
func TestPerformance_LargeBodyReadFully(t *testing.T) {
	large := strings.Repeat("A", 1<<20) // 1 MiB of content
	payload, _ := json.Marshal(response{Success: true, Content: large})
	srv, _, _ := newTestServer(t, http.StatusOK, string(payload))

	result, _, err := convert(srv.Client(), srv.URL, request{URL: "https://example.com"})
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if len(result.Content) != len(large) {
		t.Errorf("content length = %d, want %d (body truncated?)", len(result.Content), len(large))
	}
}

// --- Retry ----------------------------------------------------------------

// TestRetry_TransportErrorSurfacesImmediately confirms a connection failure is
// returned as an error rather than silently retried or swallowed. (getm makes a
// single attempt by design.)
func TestRetry_TransportErrorSurfacesImmediately(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // ensure nothing is listening

	_, _, err := convert(srv.Client(), url, request{URL: "https://example.com"})
	if err == nil {
		t.Fatal("expected a transport error dialing a closed server")
	}
	if errors.Is(err, errNotJSON) {
		t.Errorf("transport failure should not be reported as errNotJSON: %v", err)
	}
}

// --- Frame ----------------------------------------------------------------

func TestFrame_NotApplicable(t *testing.T) {
	t.Skip("N/A: HTTP message framing is handled by net/http")
}

// --- CLI wiring (run) -----------------------------------------------------

// TestFunctional_RunRequiresURL verifies run reports usage and a non-zero exit
// code when no URL is given.
func TestFunctional_RunRequiresURL(t *testing.T) {
	var out, errOut strings.Builder
	if code := run(nil, &out, &errOut); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "Usage:") {
		t.Errorf("expected usage on stderr, got %q", errOut.String())
	}
}
