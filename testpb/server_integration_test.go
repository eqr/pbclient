package testpb

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/pocketbase/pocketbase/tests"
)

func TestStartAndSuperuserClient(t *testing.T) {
	pb := Start(t)
	client := pb.SuperuserClient(t, "test@example.com")

	resp, err := client.Do(context.Background(), http.MethodGet, "/api/collections/demo2/records?page=1&perPage=1", nil)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status=%d body=%s", resp.StatusCode, string(body))
	}
}

func TestStartWithHookBinder(t *testing.T) {
	called := false
	pb := Start(t, WithHookBinder(func(app *tests.TestApp) error {
		_ = app
		called = true
		return nil
	}))

	if pb == nil {
		t.Fatalf("Start returned nil")
	}
	if !called {
		t.Fatalf("expected hook binder to run")
	}
}

func TestPocketBaseDataDir_WalkUpFromDeepSubdir(t *testing.T) {
	root := t.TempDir()
	seeded := filepath.Join(root, "vendor", "github.com", "pocketbase", "pocketbase", "tests", "data")
	if err := os.MkdirAll(seeded, 0o755); err != nil {
		t.Fatalf("mkdir seeded: %v", err)
	}
	deep := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatalf("mkdir deep: %v", err)
	}

	t.Chdir(deep)

	got := pocketBaseDataDirWith(t, "/nonexistent-gopath-for-test")

	gotResolved, err := filepath.EvalSymlinks(got)
	if err != nil {
		t.Fatalf("eval symlinks(got=%q): %v", got, err)
	}
	wantResolved, err := filepath.EvalSymlinks(seeded)
	if err != nil {
		t.Fatalf("eval symlinks(want=%q): %v", seeded, err)
	}
	if gotResolved != wantResolved {
		t.Fatalf("pocketBaseDataDir resolved to %q; want %q", gotResolved, wantResolved)
	}
}

func TestPocketBaseDataDir_WalkUpTerminatesAtRoot(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "x", "y", "z")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatalf("mkdir deep: %v", err)
	}
	t.Chdir(deep)

	stub := &skipRecordingTB{TB: t}
	got := pocketBaseDataDirWith(stub, "/nonexistent-gopath-for-test")

	if got != "" {
		t.Fatalf("expected empty result when nothing found, got %q", got)
	}
	if !stub.skipfCalled {
		t.Fatalf("expected Skipf to be invoked when no data dir resolvable")
	}
}

// skipRecordingTB wraps testing.TB to record Skipf invocations without
// actually skipping the surrounding test. All other methods delegate to the
// embedded TB so failures still surface.
type skipRecordingTB struct {
	testing.TB
	skipfCalled bool
}

func (s *skipRecordingTB) Skipf(format string, args ...any) {
	s.skipfCalled = true
}

func (s *skipRecordingTB) Skip(args ...any) {
	s.skipfCalled = true
}

func (s *skipRecordingTB) SkipNow() {
	s.skipfCalled = true
}
