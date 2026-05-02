package pbclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"log/slog"
)

// Credentials holds authentication credentials.
type Credentials struct {
	Email    string
	Password string
}

// Client provides unauthenticated access to PocketBase and can create authenticated clients.
type Client interface {
	AuthenticateUser(creds Credentials) (AuthenticatedClient, error)
	AuthenticateSuperuser(creds Credentials) (AuthenticatedClient, error)
}

// AuthenticatedClient provides authenticated HTTP access to PocketBase.
//
// Custom implementations should call PrepareRequest after setting
// Authorization on the request to apply DoOption semantics consistently
// with the canonical implementation.
type AuthenticatedClient interface {
	Do(ctx context.Context, method, path string, body io.Reader, opts ...DoOption) (*http.Response, error)
}

// ClientOption configures optional Client settings.
type ClientOption func(*client)

// WithHTTPClient overrides the default http.Client.
func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithLogger attaches a logger used for debug information.
func WithLogger(logger *slog.Logger) ClientOption {
	return func(c *client) {
		c.logger = logger
	}
}

// WithTimeout sets the HTTP client timeout.
func WithTimeout(timeout time.Duration) ClientOption {
	return func(c *client) {
		if c.httpClient == nil {
			c.httpClient = defaultHTTPClient()
		}
		c.httpClient.Timeout = timeout
	}
}

// WithRetry sets the maximum number of retries for transient errors and the base backoff.
func WithRetry(maxRetries int, backoff time.Duration) ClientOption {
	return func(c *client) {
		if maxRetries < 0 {
			maxRetries = 0
		}
		c.maxRetries = maxRetries
		if backoff > 0 {
			c.backoff = backoff
		}
	}
}

// DoOption configures a single Do invocation.
type DoOption func(*doConfig)

// doConfig is the per-request configuration assembled from DoOptions.
type doConfig struct {
	extraHeaders      http.Header
	authStaleStatuses []int
}

func defaultDoConfig(hasBody bool) doConfig {
	cfg := doConfig{
		extraHeaders:      http.Header{},
		authStaleStatuses: []int{http.StatusUnauthorized, http.StatusForbidden},
	}
	if hasBody {
		cfg.extraHeaders.Set("Content-Type", "application/json")
	}
	return cfg
}

// isReservedHeader reports whether k is a header whose semantics are
// single-value per HTTP spec; such headers use Set semantics in WithHeader
// and support the empty-value suppression sentinel in applyDoConfig.
func isReservedHeader(canonical string) bool {
	switch canonical {
	case "Authorization", "Content-Type":
		return true
	}
	return false
}

// WithContentType sets the Content-Type header sent with the request. An
// empty string suppresses Content-Type entirely (no header on the wire).
// Equivalent to WithHeader("Content-Type", ct); both forms write to the
// same slot, so last call wins regardless of which form was used.
func WithContentType(ct string) DoOption {
	return func(c *doConfig) { c.extraHeaders.Set("Content-Type", ct) }
}

// WithHeader adds a header to the request. For reserved keys
// (Authorization, Content-Type) repeated calls collapse to the last value
// (Set semantics) and an empty value suppresses the header entirely. For
// other keys values accumulate (Add semantics). A WithHeader value for any
// key replaces whatever defaults the client had set for that key.
func WithHeader(k, v string) DoOption {
	return func(c *doConfig) {
		if isReservedHeader(http.CanonicalHeaderKey(k)) {
			c.extraHeaders.Set(k, v)
		} else {
			c.extraHeaders.Add(k, v)
		}
	}
}

// WithAuthStaleStatuses replaces the set of HTTP statuses treated as a
// signal that the auth token is stale. Default is {401, 403}. Pass
// (401, 403, 404) to handle the PocketBase rule-check 404 quirk; pass no
// arguments to disable stale-token detection entirely.
func WithAuthStaleStatuses(codes ...int) DoOption {
	return func(c *doConfig) {
		c.authStaleStatuses = append(c.authStaleStatuses[:0:0], codes...)
	}
}

// applyDoConfig merges cfg.extraHeaders into req.Header. Any key present
// in extraHeaders replaces whatever is on req.Header for that key. For
// reserved keys (Authorization, Content-Type), a single empty value is
// treated as a suppression sentinel: the header is removed and not
// re-added. Caller is responsible for setting Authorization (if any)
// BEFORE invoking applyDoConfig so an extraHeaders entry for
// "Authorization" can override or suppress it.
func applyDoConfig(req *http.Request, cfg *doConfig) {
	for k, vs := range cfg.extraHeaders {
		canonical := http.CanonicalHeaderKey(k)
		req.Header.Del(canonical)
		if isReservedHeader(canonical) && len(vs) == 1 && vs[0] == "" {
			continue
		}
		for _, v := range vs {
			req.Header.Add(canonical, v)
		}
	}
}

// PrepareRequest applies DoOptions to req. It is the single entry point
// used by external AuthenticatedClient implementations (such as the
// testpb adapters) so that custom Do impls produce the same on-the-wire
// shape as the canonical authenticatedClient.Do.
func PrepareRequest(req *http.Request, hasBody bool, opts ...DoOption) {
	cfg := defaultDoConfig(hasBody)
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	applyDoConfig(req, &cfg)
}

// client is the implementation of Client.
type client struct {
	baseURL    string
	httpClient *http.Client
	maxRetries int
	backoff    time.Duration
	logger     *slog.Logger
}

// NewClient constructs a PocketBase client.
func NewClient(baseURL string, opts ...ClientOption) (Client, error) {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return nil, errors.New("baseURL is required")
	}

	c := &client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: defaultHTTPClient(),
	}

	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.httpClient == nil {
		c.httpClient = defaultHTTPClient()
	}

	return c, nil
}

const (
	userAuthEndpoint      = "/api/collections/users/auth-with-password"
	superuserAuthEndpoint = "/api/collections/_superusers/auth-with-password"
)

// AuthenticateUser authenticates using the users collection endpoint.
func (c *client) AuthenticateUser(creds Credentials) (AuthenticatedClient, error) {
	return c.authenticate(creds, userAuthEndpoint)
}

// AuthenticateSuperuser authenticates using the superuser endpoint.
func (c *client) AuthenticateSuperuser(creds Credentials) (AuthenticatedClient, error) {
	return c.authenticate(creds, superuserAuthEndpoint)
}

func (c *client) authenticate(creds Credentials, endpoint string) (AuthenticatedClient, error) {
	if strings.TrimSpace(creds.Email) == "" {
		return nil, errors.New("email is required")
	}
	if creds.Password == "" {
		return nil, errors.New("password is required")
	}

	payload := map[string]string{
		"identity": creds.Email,
		"password": creds.Password,
	}

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(payload); err != nil {
		return nil, fmt.Errorf("encode auth payload: %w", err)
	}

	url := c.baseURL + endpoint
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, &buf)
	if err != nil {
		return nil, fmt.Errorf("build auth request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("authentication request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read auth response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, mapHTTPError(resp.StatusCode, body)
	}

	var authResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &authResp); err != nil {
		return nil, fmt.Errorf("parse auth response: %w", err)
	}
	if authResp.Token == "" {
		return nil, errors.New("authentication succeeded but token missing")
	}

	expiry := time.Now().Add(23 * time.Hour)
	if c.logger != nil {
		c.logger.Info("authenticated with PocketBase", "expires", expiry)
	}

	return &authenticatedClient{
		client:       c,
		token:        authResp.Token,
		tokenExpires: expiry,
		creds:        creds,
		authEndpoint: endpoint,
	}, nil
}

// authenticatedClient is the implementation of AuthenticatedClient.
type authenticatedClient struct {
	client       *client
	token        string
	tokenExpires time.Time
	creds        Credentials
	authEndpoint string
	authMutex    sync.Mutex
	tokenMutex   sync.RWMutex
}

// Do executes an authenticated HTTP request with retries.
//
// opts tailor a single request: WithContentType overrides the default
// Content-Type, WithHeader attaches additional headers (caller wins over
// client defaults), and WithAuthStaleStatuses replaces the set of HTTP
// statuses treated as stale-auth signals (default {401, 403}). On a
// stale-auth response Do clears the cached token; if WithRetry has set
// maxRetries >= 1, Do then re-auths and retries the request, otherwise
// the stale response is returned to the caller as-is.
//
// If the caller supplies their own Authorization via
// WithHeader("Authorization", ...) — including an empty value to suppress
// the bearer — stale-auth handling is skipped: the cached client token is
// not cleared and Do does not retry on a stale-auth status, since the
// failing request did not use the client's credentials. Other retry
// classes (network errors, 429) continue to apply.
func (ac *authenticatedClient) Do(ctx context.Context, method, path string, body io.Reader, opts ...DoOption) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	var bodyBytes []byte
	if body != nil {
		data, err := io.ReadAll(body)
		if err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}
		bodyBytes = data
	}

	cfg := defaultDoConfig(bodyBytes != nil)
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}

	url := ac.client.baseURL + "/" + strings.TrimLeft(path, "/")
	attempts := ac.client.maxRetries

	for attempt := 0; attempt <= attempts; attempt++ {
		if err := ac.ensureAuthenticated(); err != nil {
			return nil, err
		}

		token := ac.readToken()
		var reqBody io.Reader
		if bodyBytes != nil {
			reqBody = bytes.NewReader(bodyBytes)
		}

		req, err := http.NewRequestWithContext(ctx, method, url, reqBody)
		if err != nil {
			return nil, fmt.Errorf("build request: %w", err)
		}

		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		applyDoConfig(req, &cfg)

		resp, err := ac.client.httpClient.Do(req)
		if err != nil {
			if attempt == attempts {
				return nil, err
			}
			if waitErr := ac.wait(ctx, attempt); waitErr != nil {
				return nil, waitErr
			}
			continue
		}

		if slices.Contains(cfg.authStaleStatuses, resp.StatusCode) {
			// Skip stale-auth handling if caller supplied their own
			// Authorization header (any value, including empty for
			// suppression). The cached client token wasn't used for this
			// request, so clearing it and reauthing would couple shared
			// client state to credentials the client doesn't own.
			if _, callerAuth := cfg.extraHeaders["Authorization"]; !callerAuth {
				ac.clearToken()
				if attempt < attempts {
					resp.Body.Close()
					if waitErr := ac.wait(ctx, attempt); waitErr != nil {
						return nil, waitErr
					}
					continue
				}
			}
			return resp, nil
		}

		if resp.StatusCode == http.StatusTooManyRequests && attempt < attempts {
			resp.Body.Close()
			if waitErr := ac.wait(ctx, attempt); waitErr != nil {
				return nil, waitErr
			}
			continue
		}

		return resp, nil
	}

	return nil, errors.New("request failed after retries")
}

func (ac *authenticatedClient) ensureAuthenticated() error {
	if ac.tokenValid() {
		return nil
	}
	ac.authMutex.Lock()
	defer ac.authMutex.Unlock()

	if ac.tokenValid() {
		return nil
	}
	return ac.reauthenticate()
}

func (ac *authenticatedClient) reauthenticate() error {
	payload := map[string]string{
		"identity": ac.creds.Email,
		"password": ac.creds.Password,
	}

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(payload); err != nil {
		return fmt.Errorf("encode auth payload: %w", err)
	}

	url := ac.client.baseURL + ac.authEndpoint
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, &buf)
	if err != nil {
		return fmt.Errorf("build auth request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := ac.client.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("authentication request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read auth response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		ac.clearToken()
		return mapHTTPError(resp.StatusCode, body)
	}

	var authResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &authResp); err != nil {
		return fmt.Errorf("parse auth response: %w", err)
	}
	if authResp.Token == "" {
		return errors.New("authentication succeeded but token missing")
	}

	expiry := time.Now().Add(23 * time.Hour)
	ac.tokenMutex.Lock()
	ac.token = authResp.Token
	ac.tokenExpires = expiry
	ac.tokenMutex.Unlock()

	if ac.client.logger != nil {
		ac.client.logger.Info("re-authenticated with PocketBase", "expires", expiry)
	}
	return nil
}

func (ac *authenticatedClient) wait(ctx context.Context, attempt int) error {
	backoff := ac.client.backoff
	if backoff <= 0 {
		backoff = 200 * time.Millisecond
	}
	delay := backoff << attempt

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (ac *authenticatedClient) tokenValid() bool {
	ac.tokenMutex.RLock()
	defer ac.tokenMutex.RUnlock()

	if ac.token == "" {
		return false
	}
	if ac.tokenExpires.IsZero() {
		return true
	}
	return time.Now().Before(ac.tokenExpires)
}

func (ac *authenticatedClient) readToken() string {
	ac.tokenMutex.RLock()
	defer ac.tokenMutex.RUnlock()
	return ac.token
}

func (ac *authenticatedClient) clearToken() {
	ac.tokenMutex.Lock()
	defer ac.tokenMutex.Unlock()
	ac.token = ""
	ac.tokenExpires = time.Time{}
}

func defaultHTTPClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second}
}