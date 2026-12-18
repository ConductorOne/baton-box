package box

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The transfer request must not inherit uhttp's 60s response-header timeout: Box
// holds that request open while it moves content, and only the caller's context may
// bound the wait.
func TestNewTransferHTTPClient_NoHeaderTimeout(t *testing.T) {
	c := NewTransferHTTPClient()
	ua, ok := c.Transport.(*userAgentTransport)
	if !ok {
		t.Fatalf("transport is %T, want *userAgentTransport", c.Transport)
	}
	tr, ok := ua.next.(*http.Transport)
	if !ok {
		t.Fatalf("wrapped transport is %T, want *http.Transport", ua.next)
	}
	if tr.ResponseHeaderTimeout != 0 {
		t.Errorf("ResponseHeaderTimeout = %v, want 0", tr.ResponseHeaderTimeout)
	}
	if c.Timeout != 0 {
		t.Errorf("client Timeout = %v, want 0", c.Timeout)
	}
	if tr.Proxy == nil {
		t.Error("Proxy is nil, want proxy settings from the environment")
	}
}

func TestNewTransferHTTPClient_SetsUserAgent(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := NewTransferHTTPClient().Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_ = resp.Body.Close()
	if !strings.HasPrefix(gotUA, "baton-sdk/") {
		t.Errorf("User-Agent = %q, want a baton-sdk/ prefix", gotUA)
	}
}

// GetUser must bypass uhttp's GET cache, so an action sees a status that an earlier
// action in the same process just changed.
func TestGetUser_SkipsCache(t *testing.T) {
	var gotCacheControl string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCacheControl = r.Header.Get("Cache-Control")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","type":"user","status":"active"}`))
	}))
	defer srv.Close()

	c, err := NewClient(srv.Client(), "test-token", srv.URL)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := c.GetUser(context.Background(), "1"); err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if gotCacheControl != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", gotCacheControl)
	}
}

func TestRequestAccessToken_ErrorCodes(t *testing.T) {
	tests := []struct {
		name     string
		code     int
		body     string
		wantAuth bool
	}{
		{"invalid_client", http.StatusBadRequest, `{"error":"invalid_client","error_description":"The client credentials are invalid"}`, true},
		{"invalid_grant", http.StatusBadRequest, `{"error":"invalid_grant"}`, true},
		{"unauthorized", http.StatusUnauthorized, `nope`, true},
		{"temporarily_unavailable", http.StatusBadRequest, `{"error":"temporarily_unavailable"}`, false},
		{"server error", http.StatusInternalServerError, `{"error":"server_error"}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := RequestAccessToken(context.Background(), "id", "secret", "ent", srv.URL)
			if err == nil {
				t.Fatal("expected error")
			}
			wrapped := fmt.Errorf("baton-box: failed to get token: %w", err)
			st, ok := status.FromError(wrapped)
			if tc.wantAuth {
				if !ok || st.Code() != codes.Unauthenticated {
					t.Fatalf("status = %v (ok=%v), want Unauthenticated", st.Code(), ok)
				}
				if !strings.Contains(st.Message(), tc.body) {
					t.Errorf("message %q lost the original body", st.Message())
				}
				return
			}
			if ok && st.Code() == codes.Unauthenticated {
				t.Fatalf("unexpected Unauthenticated for %s: %v", tc.name, err)
			}
		})
	}
}
