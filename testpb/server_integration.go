package testpb

import (
	"context"
	"go/build"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"

	"github.com/eqr/pbclient"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
)

// HookBinder allows callers to register app hooks before serving routes.
type HookBinder func(app *tests.TestApp) error

// Option configures Start.
type Option func(*startOptions)

type startOptions struct {
	dataDir    string
	hookBinder HookBinder
}

// WithDataDir overrides the PocketBase test data directory.
func WithDataDir(dir string) Option {
	return func(o *startOptions) {
		o.dataDir = strings.TrimSpace(dir)
	}
}

// WithHookBinder registers a callback invoked after app initialization and before serving.
func WithHookBinder(binder HookBinder) Option {
	return func(o *startOptions) {
		if binder == nil {
			return
		}
		if o.hookBinder == nil {
			o.hookBinder = binder
			return
		}
		prev := o.hookBinder
		o.hookBinder = func(app *tests.TestApp) error {
			if err := prev(app); err != nil {
				return err
			}
			return binder(app)
		}
	}
}

// Server wraps an embedded PocketBase test app and HTTP server.
type Server struct {
	app       *tests.TestApp
	http      *httptest.Server
	closeOnce sync.Once
}

// Start boots an embedded PocketBase test server.
func Start(t testing.TB, opts ...Option) *Server {
	t.Helper()

	cfg := startOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.dataDir == "" {
		cfg.dataDir = pocketBaseDataDir(t)
	}

	app, err := tests.NewTestApp(cfg.dataDir)
	if err != nil {
		t.Fatalf("init test app: %v", err)
	}
	if cfg.hookBinder != nil {
		if err := cfg.hookBinder(app); err != nil {
			app.Cleanup()
			t.Fatalf("bind hooks: %v", err)
		}
	}

	router, err := apis.NewRouter(app)
	if err != nil {
		app.Cleanup()
		t.Fatalf("build router: %v", err)
	}

	serveEvent := &core.ServeEvent{
		App:    app,
		Router: router,
	}
	if err := app.OnServe().Trigger(serveEvent, func(e *core.ServeEvent) error {
		return e.Next()
	}); err != nil {
		app.Cleanup()
		t.Fatalf("trigger serve event: %v", err)
	}

	mux, err := router.BuildMux()
	if err != nil {
		app.Cleanup()
		t.Fatalf("build mux: %v", err)
	}

	s := &Server{
		app:  app,
		http: httptest.NewServer(mux),
	}
	t.Cleanup(s.Close)
	return s
}

// Close shuts down the test server and cleans app state.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		if s.http != nil {
			s.http.Close()
		}
		if s.app != nil {
			s.app.Cleanup()
		}
	})
}

// Token generates an auth token for a record identified by collection + email.
func (s *Server) Token(t testing.TB, collection, email string) string {
	t.Helper()
	record, err := s.app.FindAuthRecordByEmail(collection, email)
	if err != nil {
		t.Fatalf("find auth record: %v", err)
	}
	token, err := record.NewAuthToken()
	if err != nil {
		t.Fatalf("generate auth token: %v", err)
	}
	return token
}

// ClientWithToken returns a pbclient.AuthenticatedClient backed by the embedded server.
//
// The returned client honors pbclient.WithContentType and pbclient.WithHeader
// on each Do call. pbclient.WithAuthStaleStatuses is a documented no-op
// because the adapter has no token-refresh lifecycle (the token is fixed for
// the life of the client).
func (s *Server) ClientWithToken(token string) pbclient.AuthenticatedClient {
	return tokenClientAdapter{
		baseURL: s.http.URL,
		token:   token,
		hc:      s.http.Client(),
	}
}

// ClientForRecord builds a token client for a collection record.
//
// The returned client honors pbclient.WithContentType and pbclient.WithHeader
// on each Do call. pbclient.WithAuthStaleStatuses is a documented no-op
// because the adapter has no token-refresh lifecycle (the token is fixed for
// the life of the client).
func (s *Server) ClientForRecord(t testing.TB, collection, email string) pbclient.AuthenticatedClient {
	t.Helper()
	return s.ClientWithToken(s.Token(t, collection, email))
}

// SuperuserClient builds a token client for a superuser email.
//
// The returned client honors pbclient.WithContentType and pbclient.WithHeader
// on each Do call. pbclient.WithAuthStaleStatuses is a documented no-op
// because the adapter has no token-refresh lifecycle (the token is fixed for
// the life of the client).
func (s *Server) SuperuserClient(t testing.TB, email string) pbclient.AuthenticatedClient {
	t.Helper()
	return s.ClientForRecord(t, core.CollectionNameSuperusers, email)
}

type tokenClientAdapter struct {
	baseURL string
	token   string
	hc      *http.Client
}

func (c tokenClientAdapter) Do(ctx context.Context, method, path string, body io.Reader, opts ...pbclient.DoOption) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+"/"+strings.TrimLeft(path, "/"), body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	pbclient.PrepareRequest(req, body != nil, opts...)
	return c.hc.Do(req)
}

func pocketBaseDataDir(t testing.TB) string {
	return pocketBaseDataDirWith(t, build.Default.GOPATH)
}

func pocketBaseDataDirWith(t testing.TB, gopath string) string {
	version := pocketBaseVersion()
	relVendor := filepath.Join("vendor", "github.com", "pocketbase", "pocketbase", "tests", "data")

	var checked []string
	if cwd, err := os.Getwd(); err == nil {
		for dir := cwd; ; {
			candidate := filepath.Join(dir, relVendor)
			checked = append(checked, candidate)
			if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
				return candidate
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}

	modCandidate := filepath.Join(gopath, "pkg", "mod", "github.com", "pocketbase", "pocketbase@"+version, "tests", "data")
	checked = append(checked, modCandidate)
	if info, err := os.Stat(modCandidate); err == nil && info.IsDir() {
		return modCandidate
	}

	t.Skipf("PocketBase test data not found (looked in %v)", checked)
	return ""
}

func pocketBaseVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && info != nil {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/pocketbase/pocketbase" {
				return dep.Version
			}
		}
	}
	// fallback to known version in go.mod
	return "v0.31.0"
}
