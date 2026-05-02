package pbclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientRetries429(t *testing.T) {
	var attempts int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts < 3 {
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()), WithRetry(2, 10*time.Millisecond))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c := rawClient.(*client)
	client := &authenticatedClient{
		client:       c,
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := client.Do(context.Background(), http.MethodGet, "/test", nil)
	if err != nil {
		t.Fatalf("doRequest: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status: %d", resp.StatusCode)
	}
	if attempts != 3 {
		t.Fatalf("expected 3 attempts, got %d", attempts)
	}
}

func TestClientRetriesNetworkErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	flaky := &flakyTransport{
		failFor: 1,
		base:    ts.Client().Transport,
	}

	httpClient := &http.Client{Transport: flaky}
	rawClient, err := NewClient(ts.URL, WithHTTPClient(httpClient), WithRetry(2, 5*time.Millisecond))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c := rawClient.(*client)
	client := &authenticatedClient{
		client:       c,
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := client.Do(context.Background(), http.MethodGet, "/test", nil)
	if err != nil {
		t.Fatalf("doRequest: %v", err)
	}
	defer resp.Body.Close()

	if flaky.calls != 2 {
		t.Fatalf("expected 2 attempts, got %d", flaky.calls)
	}
}

func TestAuthenticateSuccessAndFailure(t *testing.T) {
	var authCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/collections/users/auth-with-password":
			authCalls++
			if r.Method != http.MethodPost {
				http.Error(w, "bad method", http.StatusBadRequest)
				return
			}
			if authCalls == 1 {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"token":"tok1"}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"invalid"}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c := rawClient.(*client)
	ac := &authenticatedClient{
		client:       c,
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
	}

	// success
	if err := ac.reauthenticate(); err != nil {
		t.Fatalf("authenticate success: %v", err)
	}
	if ac.readToken() != "tok1" {
		t.Fatalf("expected token tok1, got %q", ac.readToken())
	}
	if ac.tokenExpires.IsZero() {
		t.Fatalf("expected token expiry set")
	}

	// failure clears token
	if err := ac.reauthenticate(); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}
	if ac.readToken() != "" {
		t.Fatalf("token should be cleared after failure")
	}
	if !ac.tokenExpires.IsZero() {
		t.Fatalf("token expiry should be cleared after failure")
	}
}

func TestEnsureAuthenticatedRefreshOnExpiry(t *testing.T) {
	var authCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCalls++
		_, _ = w.Write([]byte(`{"token":"fresh"}`))
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c := rawClient.(*client)
	client := &authenticatedClient{
		client:       c,
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
		token:        "stale",
		tokenExpires: time.Now().Add(-time.Minute),
	}

	if err := client.ensureAuthenticated(); err != nil {
		t.Fatalf("ensureAuthenticated: %v", err)
	}
	if authCalls != 1 {
		t.Fatalf("expected one auth call, got %d", authCalls)
	}
	if client.readToken() != "fresh" {
		t.Fatalf("expected refreshed token, got %q", client.readToken())
	}
}

func TestDoRequestClearsTokenOnUnauthorized(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/collections/users/auth-with-password" {
			_, _ = w.Write([]byte(`{"token":"ok"}`))
			return
		}
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c := rawClient.(*client)
	client := &authenticatedClient{
		client:       c,
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := client.Do(context.Background(), http.MethodGet, "/anything", nil)
	if err != nil {
		t.Fatalf("doRequest: %v", err)
	}
	defer resp.Body.Close()

	if client.readToken() != "" {
		t.Fatalf("token should be cleared on 401")
	}
}

type flakyTransport struct {
	failFor int
	calls   int
	base    http.RoundTripper
}

func (t *flakyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.calls++
	if t.calls <= t.failFor {
		return nil, errors.New("temporary failure")
	}
	return t.base.RoundTrip(req)
}

func TestWithHeaderUnreservedAccumulates(t *testing.T) {
	cfg := defaultDoConfig(false)
	WithHeader("X-Foo", "a")(&cfg)
	WithHeader("X-Foo", "b")(&cfg)

	got := cfg.extraHeaders.Values("X-Foo")
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("expected [a b], got %v", got)
	}
}

func TestWithHeaderReservedAuthorizationLastWins(t *testing.T) {
	cfg := defaultDoConfig(false)
	WithHeader("Authorization", "A")(&cfg)
	WithHeader("Authorization", "B")(&cfg)

	got := cfg.extraHeaders.Values("Authorization")
	if len(got) != 1 || got[0] != "B" {
		t.Fatalf("expected [B], got %v", got)
	}
}

func TestWithHeaderReservedContentTypeCanonicalizedSet(t *testing.T) {
	cfg := defaultDoConfig(false)
	WithHeader("content-type", "X")(&cfg)
	WithHeader("Content-Type", "Y")(&cfg)

	if got := cfg.extraHeaders.Get("Content-Type"); got != "Y" {
		t.Fatalf("expected Y, got %q", got)
	}
	if vs := cfg.extraHeaders.Values("Content-Type"); len(vs) != 1 {
		t.Fatalf("expected single value, got %v", vs)
	}
}

func TestWithAuthStaleStatusesEmptyArgs(t *testing.T) {
	cfg := defaultDoConfig(false)
	WithAuthStaleStatuses()(&cfg)

	if len(cfg.authStaleStatuses) != 0 {
		t.Fatalf("expected empty slice, got %v", cfg.authStaleStatuses)
	}
}

func TestWithAuthStaleStatusesReplacesDefaults(t *testing.T) {
	cfg := defaultDoConfig(false)
	WithAuthStaleStatuses(404)(&cfg)

	if len(cfg.authStaleStatuses) != 1 || cfg.authStaleStatuses[0] != 404 {
		t.Fatalf("expected [404], got %v", cfg.authStaleStatuses)
	}
}

func TestPrepareRequestDefaultJSONForBody(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "http://x/", nil)
	PrepareRequest(req, true)

	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("expected application/json, got %q", got)
	}
}

func TestPrepareRequestEmptyContentTypeSuppresses(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "http://x/", nil)
	PrepareRequest(req, true, WithContentType(""))

	if got := req.Header.Values("Content-Type"); len(got) != 0 {
		t.Fatalf("expected no Content-Type header, got %v", got)
	}
}

func TestPrepareRequestNoBodyNoContentType(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "http://x/", nil)
	PrepareRequest(req, false)

	if got := req.Header.Values("Content-Type"); len(got) != 0 {
		t.Fatalf("expected no Content-Type header, got %v", got)
	}
}

func TestPrepareRequestUnreservedAccumulates(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "http://x/", nil)
	PrepareRequest(req, false, WithHeader("X-Foo", "a"), WithHeader("X-Foo", "b"))

	got := req.Header.Values("X-Foo")
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("expected [a b], got %v", got)
	}
}

func TestPrepareRequestAuthorizationCallerWins(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "http://x/", nil)
	req.Header.Set("Authorization", "Bearer default")
	PrepareRequest(req, false, WithHeader("Authorization", "Custom"))

	got := req.Header.Values("Authorization")
	if len(got) != 1 || got[0] != "Custom" {
		t.Fatalf("expected [Custom], got %v", got)
	}
}

func TestPrepareRequestRepeatedAuthorizationLastWins(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "http://x/", nil)
	req.Header.Set("Authorization", "Bearer default")
	PrepareRequest(req, false,
		WithHeader("Authorization", "A"),
		WithHeader("Authorization", "B"),
	)

	got := req.Header.Values("Authorization")
	if len(got) != 1 || got[0] != "B" {
		t.Fatalf("expected [B], got %v", got)
	}
}

func TestPrepareRequestContentTypeParity(t *testing.T) {
	reqA, _ := http.NewRequest(http.MethodPost, "http://x/", nil)
	PrepareRequest(reqA, true, WithHeader("Content-Type", "application/xml"))

	reqB, _ := http.NewRequest(http.MethodPost, "http://x/", nil)
	PrepareRequest(reqB, true, WithContentType("application/xml"))

	a := reqA.Header.Values("Content-Type")
	b := reqB.Header.Values("Content-Type")
	if len(a) != len(b) || len(a) != 1 || a[0] != b[0] || a[0] != "application/xml" {
		t.Fatalf("expected parity [application/xml], got a=%v b=%v", a, b)
	}
}

func TestPrepareRequestNilOptionIgnored(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "http://x/", nil)
	PrepareRequest(req, false, nil, WithHeader("X-Foo", "a"), nil)

	if got := req.Header.Get("X-Foo"); got != "a" {
		t.Fatalf("expected a, got %q", got)
	}
}

func TestDoStaleAuthNoRetryReturns401(t *testing.T) {
	var calls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/collections/users/auth-with-password" {
			_, _ = w.Write([]byte(`{"token":"ok"}`))
			return
		}
		calls++
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c := rawClient.(*client)
	ac := &authenticatedClient{
		client:       c,
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/anything", nil)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 surfaced to caller, got %d", resp.StatusCode)
	}
	if ac.readToken() != "" {
		t.Fatalf("token should be cleared on 401")
	}
	if calls != 1 {
		t.Fatalf("expected 1 call (no retry), got %d", calls)
	}
}

func TestDoStaleAuthRetryRefreshesToken(t *testing.T) {
	var protectedCalls, authCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/collections/users/auth-with-password" {
			authCalls++
			_, _ = w.Write([]byte(`{"token":"fresh"}`))
			return
		}
		protectedCalls++
		if protectedCalls == 1 {
			http.Error(w, "denied", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()), WithRetry(1, time.Millisecond))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c := rawClient.(*client)
	ac := &authenticatedClient{
		client:       c,
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
		token:        "stale",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/anything", nil)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after retry, got %d", resp.StatusCode)
	}
	if protectedCalls != 2 {
		t.Fatalf("expected 2 protected calls, got %d", protectedCalls)
	}
	if authCalls != 1 {
		t.Fatalf("expected 1 token mint after stale auth, got %d", authCalls)
	}
	if ac.readToken() != "fresh" {
		t.Fatalf("expected fresh token, got %q", ac.readToken())
	}
}

func TestDoDefault404DoesNotClearToken(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "missing", http.StatusNotFound)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	c := rawClient.(*client)
	ac := &authenticatedClient{
		client:       c,
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/missing", nil)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", resp.StatusCode)
	}
	if ac.readToken() != "token" {
		t.Fatalf("token should not be cleared on default 404, got %q", ac.readToken())
	}
}

func TestDoWithContentTypeOnTheWire(t *testing.T) {
	tests := []struct {
		name        string
		opts        []DoOption
		hasBody     bool
		wantValues  []string
		wantPresent bool
	}{
		{
			name:        "explicit text/plain",
			opts:        []DoOption{WithContentType("text/plain")},
			hasBody:     true,
			wantValues:  []string{"text/plain"},
			wantPresent: true,
		},
		{
			name:        "empty suppresses default",
			opts:        []DoOption{WithContentType("")},
			hasBody:     true,
			wantPresent: false,
		},
		{
			name:        "unspecified uses application/json default",
			opts:        nil,
			hasBody:     true,
			wantValues:  []string{"application/json"},
			wantPresent: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Values("Content-Type")
				w.WriteHeader(http.StatusOK)
			}))
			defer ts.Close()

			rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			ac := &authenticatedClient{
				client:       rawClient.(*client),
				token:        "token",
				tokenExpires: time.Now().Add(time.Hour),
			}

			var body io.Reader
			if tc.hasBody {
				body = strings.NewReader(`{"x":1}`)
			}

			resp, err := ac.Do(context.Background(), http.MethodPost, "/anything", body, tc.opts...)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			resp.Body.Close()

			if tc.wantPresent {
				if len(got) != len(tc.wantValues) {
					t.Fatalf("expected %v, got %v", tc.wantValues, got)
				}
				for i, v := range tc.wantValues {
					if got[i] != v {
						t.Fatalf("expected %v, got %v", tc.wantValues, got)
					}
				}
			} else if len(got) != 0 {
				t.Fatalf("expected no Content-Type, got %v", got)
			}
		})
	}
}

func TestDoWithHeaderAccumulatesAndDistinctKeys(t *testing.T) {
	var fooValues, barValues []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fooValues = r.Header.Values("X-Foo")
		barValues = r.Header.Values("X-Bar")
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ac := &authenticatedClient{
		client:       rawClient.(*client),
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/anything", nil,
		WithHeader("X-Foo", "a"),
		WithHeader("X-Foo", "b"),
		WithHeader("X-Bar", "c"),
	)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()

	if len(fooValues) != 2 || fooValues[0] != "a" || fooValues[1] != "b" {
		t.Fatalf("expected X-Foo=[a b], got %v", fooValues)
	}
	if len(barValues) != 1 || barValues[0] != "c" {
		t.Fatalf("expected X-Bar=[c], got %v", barValues)
	}
}

func TestDoWithHeaderAuthorizationCallerWins(t *testing.T) {
	var got []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ac := &authenticatedClient{
		client:       rawClient.(*client),
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/anything", nil,
		WithHeader("Authorization", "Custom xyz"),
	)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()

	if len(got) != 1 || got[0] != "Custom xyz" {
		t.Fatalf("expected [Custom xyz], got %v", got)
	}
}

func TestDoWithHeaderAuthorizationLastWins(t *testing.T) {
	var got []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ac := &authenticatedClient{
		client:       rawClient.(*client),
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/anything", nil,
		WithHeader("Authorization", "A"),
		WithHeader("Authorization", "B"),
	)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()

	if len(got) != 1 || got[0] != "B" {
		t.Fatalf("expected [B], got %v", got)
	}
}

func TestDoWithHeaderContentTypeParity(t *testing.T) {
	var got []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ac := &authenticatedClient{
		client:       rawClient.(*client),
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodPost, "/anything",
		strings.NewReader(`<x/>`),
		WithHeader("Content-Type", "application/xml"),
	)
	if err != nil {
		t.Fatalf("Do via WithHeader: %v", err)
	}
	resp.Body.Close()
	viaHeader := got

	resp, err = ac.Do(context.Background(), http.MethodPost, "/anything",
		strings.NewReader(`<x/>`),
		WithContentType("application/xml"),
	)
	if err != nil {
		t.Fatalf("Do via WithContentType: %v", err)
	}
	resp.Body.Close()
	viaCT := got

	if len(viaHeader) != 1 || len(viaCT) != 1 || viaHeader[0] != viaCT[0] || viaHeader[0] != "application/xml" {
		t.Fatalf("expected parity [application/xml], got viaHeader=%v viaCT=%v", viaHeader, viaCT)
	}
}

func TestDoWithAuthStaleStatuses404RetriesAndRefreshes(t *testing.T) {
	var protectedCalls, authCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/collections/users/auth-with-password" {
			authCalls++
			_, _ = w.Write([]byte(`{"token":"fresh"}`))
			return
		}
		protectedCalls++
		if protectedCalls == 1 {
			http.Error(w, "missing", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()), WithRetry(1, time.Millisecond))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ac := &authenticatedClient{
		client:       rawClient.(*client),
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
		token:        "stale",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/anything", nil,
		WithAuthStaleStatuses(401, 403, 404),
	)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after retry, got %d", resp.StatusCode)
	}
	if protectedCalls != 2 {
		t.Fatalf("expected 2 protected calls, got %d", protectedCalls)
	}
	if authCalls != 1 {
		t.Fatalf("expected 1 token mint after stale 404, got %d", authCalls)
	}
	if ac.readToken() != "fresh" {
		t.Fatalf("expected fresh token, got %q", ac.readToken())
	}
}

func TestDoWithAuthStaleStatusesEmptyOptOut(t *testing.T) {
	var protectedCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/collections/users/auth-with-password" {
			_, _ = w.Write([]byte(`{"token":"ok"}`))
			return
		}
		protectedCalls++
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()), WithRetry(1, time.Millisecond))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ac := &authenticatedClient{
		client:       rawClient.(*client),
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/anything", nil,
		WithAuthStaleStatuses(),
	)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 surfaced to caller, got %d", resp.StatusCode)
	}
	if ac.readToken() != "token" {
		t.Fatalf("token should NOT be cleared when opt-out, got %q", ac.readToken())
	}
	if protectedCalls != 1 {
		t.Fatalf("expected 1 protected call (no retry), got %d", protectedCalls)
	}
}

func TestDoCallerAuthorizationDoesNotClearClientToken(t *testing.T) {
	var protectedCalls, authCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/collections/users/auth-with-password" {
			authCalls++
			_, _ = w.Write([]byte(`{"token":"fresh"}`))
			return
		}
		protectedCalls++
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()), WithRetry(2, time.Millisecond))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ac := &authenticatedClient{
		client:       rawClient.(*client),
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
		token:        "client-token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/anything", nil,
		WithHeader("Authorization", "Bearer caller-supplied"),
	)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 surfaced to caller, got %d", resp.StatusCode)
	}
	if ac.readToken() != "client-token" {
		t.Fatalf("client token must NOT be cleared when caller supplied Authorization, got %q", ac.readToken())
	}
	if protectedCalls != 1 {
		t.Fatalf("expected 1 protected call (no stale-auth retry on caller-supplied auth), got %d", protectedCalls)
	}
	if authCalls != 0 {
		t.Fatalf("expected 0 token mints (no reauth on caller-supplied auth), got %d", authCalls)
	}
}

func TestDoCallerAuthorizationSuppressionOptsOut(t *testing.T) {
	var protectedCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/collections/users/auth-with-password" {
			_, _ = w.Write([]byte(`{"token":"fresh"}`))
			return
		}
		protectedCalls++
		// Verify no Authorization header — caller suppressed it.
		if got := r.Header.Values("Authorization"); len(got) != 0 {
			t.Errorf("expected suppressed Authorization, got %v", got)
		}
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()), WithRetry(2, time.Millisecond))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ac := &authenticatedClient{
		client:       rawClient.(*client),
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
		token:        "client-token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodGet, "/anything", nil,
		WithHeader("Authorization", ""),
	)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if ac.readToken() != "client-token" {
		t.Fatalf("client token must NOT be cleared when caller suppressed Authorization, got %q", ac.readToken())
	}
	if protectedCalls != 1 {
		t.Fatalf("expected 1 protected call (no stale-auth retry), got %d", protectedCalls)
	}
}

func TestDoContentTypeSuppressionViaWithHeader(t *testing.T) {
	var got []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ac := &authenticatedClient{
		client:       rawClient.(*client),
		token:        "token",
		tokenExpires: time.Now().Add(time.Hour),
	}

	resp, err := ac.Do(context.Background(), http.MethodPost, "/anything",
		strings.NewReader(`payload`),
		WithHeader("Content-Type", ""),
	)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()

	if len(got) != 0 {
		t.Fatalf("expected no Content-Type (suppressed via WithHeader), got %v", got)
	}
}

func TestDoContentTypeLastOptionWins(t *testing.T) {
	cases := []struct {
		name string
		opts []DoOption
		want string
	}{
		{
			name: "WithContentType then WithHeader",
			opts: []DoOption{
				WithContentType("text/plain"),
				WithHeader("Content-Type", "application/xml"),
			},
			want: "application/xml",
		},
		{
			name: "WithHeader then WithContentType",
			opts: []DoOption{
				WithHeader("Content-Type", "application/xml"),
				WithContentType("text/plain"),
			},
			want: "text/plain",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Values("Content-Type")
				w.WriteHeader(http.StatusOK)
			}))
			defer ts.Close()

			rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			ac := &authenticatedClient{
				client:       rawClient.(*client),
				token:        "token",
				tokenExpires: time.Now().Add(time.Hour),
			}

			resp, err := ac.Do(context.Background(), http.MethodPost, "/anything",
				strings.NewReader(`x`), tc.opts...,
			)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			resp.Body.Close()

			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("expected [%s], got %v", tc.want, got)
			}
		})
	}
}

func TestEnsureAuthenticatedSingleFlight(t *testing.T) {
	var authCalls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/collections/users/auth-with-password" {
			http.NotFound(w, r)
			return
		}
		authCalls++
		_, _ = w.Write([]byte(`{"token":"once"}`))
	}))
	defer ts.Close()

	rawClient, err := NewClient(ts.URL, WithHTTPClient(ts.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	client := &authenticatedClient{
		client:       rawClient.(*client),
		creds:        Credentials{Email: "admin@example.com", Password: "password"},
		authEndpoint: userAuthEndpoint,
		tokenExpires: time.Now().Add(-time.Hour),
	}

	start := make(chan struct{})
	done := make(chan struct{}, 2)

	go func() {
		<-start
		_ = client.ensureAuthenticated()
		done <- struct{}{}
	}()
	go func() {
		<-start
		_ = client.ensureAuthenticated()
		done <- struct{}{}
	}()

	close(start)
	<-done
	<-done

	if authCalls != 1 {
		t.Fatalf("expected single authentication call, got %d", authCalls)
	}
	if client.readToken() != "once" {
		t.Fatalf("token not set correctly, got %q", client.readToken())
	}
}
