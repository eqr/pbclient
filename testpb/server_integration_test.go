package testpb_test

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/eqr/pbclient/testpb"
	"github.com/pocketbase/pocketbase/tests"
)

func TestStartAndSuperuserClient(t *testing.T) {
	pb := testpb.Start(t)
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
	pb := testpb.Start(t, testpb.WithHookBinder(func(app *tests.TestApp) error {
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
