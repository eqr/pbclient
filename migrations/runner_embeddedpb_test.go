package migrations

import (
	"context"
	"errors"
	"testing"

	pbclient "github.com/eqr/pbclient"
	"github.com/eqr/pbclient/testpb"
)

func TestRunnerIntegration_RunIdempotentAndAutoCreate(t *testing.T) {
	pb := testpb.Start(t)
	client := pb.SuperuserClient(t, "test@example.com")
	runner := NewRunner(client, WithAppName("integration"))

	callCounts := map[string]int{}
	migrations := []Migration{
		stubMigration{name: "202401_alpha", up: func(context.Context, pbclient.AuthenticatedClient) error {
			callCounts["202401_alpha"]++
			return nil
		}},
		stubMigration{name: "202402_beta", up: func(context.Context, pbclient.AuthenticatedClient) error {
			callCounts["202402_beta"]++
			return nil
		}},
	}

	if err := runner.RegisterAll(migrations...); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}

	if err := runner.Run(context.Background()); err != nil {
		t.Fatalf("Run first pass: %v", err)
	}

	applied, err := runner.Applied(context.Background())
	if err != nil {
		t.Fatalf("Applied: %v", err)
	}
	if len(applied) != 2 {
		t.Fatalf("applied=%d want 2", len(applied))
	}

	// Idempotent second run should not call Up again or duplicate records.
	if err := runner.Run(context.Background()); err != nil {
		t.Fatalf("Run second pass: %v", err)
	}
	if callCounts["202401_alpha"] != 1 || callCounts["202402_beta"] != 1 {
		t.Fatalf("Up called more than once: %v", callCounts)
	}

	resp, err := client.Do(context.Background(), "GET", "/api/collections/"+defaultCollectionName, nil)
	if err != nil {
		t.Fatalf("check collection: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected collection 200, got %d", resp.StatusCode)
	}
}

func TestRunnerIntegration_RunStopsOnFailure(t *testing.T) {
	pb := testpb.Start(t)
	client := pb.SuperuserClient(t, "test@example.com")
	runner := NewRunner(client, WithAppName("integration"))

	migrations := []Migration{
		stubMigration{name: "202401_ok"},
		stubMigration{name: "202402_fail", up: func(context.Context, pbclient.AuthenticatedClient) error { return errors.New("boom") }},
		stubMigration{name: "202403_skip"},
	}

	if err := runner.RegisterAll(migrations...); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}

	err := runner.Run(context.Background())
	if err == nil {
		t.Fatalf("expected failure")
	}

	applied, errApplied := runner.Applied(context.Background())
	if errApplied != nil {
		t.Fatalf("Applied: %v", errApplied)
	}
	if len(applied) != 1 || applied[0].Name != "202401_ok" {
		t.Fatalf("unexpected applied after failure: %+v", applied)
	}
}

func TestRunnerIntegration_DownRemovesLatest(t *testing.T) {
	pb := testpb.Start(t)
	client := pb.SuperuserClient(t, "test@example.com")
	runner := NewRunner(client, WithAppName("integration"))

	downCalls := make([]string, 0)
	migrations := []Migration{
		stubMigration{name: "202401_a", down: func(context.Context, pbclient.AuthenticatedClient) error {
			downCalls = append(downCalls, "202401_a")
			return nil
		}},
		stubMigration{name: "202402_b", down: func(context.Context, pbclient.AuthenticatedClient) error {
			downCalls = append(downCalls, "202402_b")
			return nil
		}},
		stubMigration{name: "202403_c", down: func(context.Context, pbclient.AuthenticatedClient) error {
			downCalls = append(downCalls, "202403_c")
			return nil
		}},
	}

	if err := runner.RegisterAll(migrations...); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}

	if err := runner.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if err := runner.Down(context.Background(), 2); err != nil {
		t.Fatalf("Down: %v", err)
	}

	applied, err := runner.Applied(context.Background())
	if err != nil {
		t.Fatalf("Applied: %v", err)
	}
	if len(applied) != 1 || applied[0].Name != "202401_a" {
		t.Fatalf("unexpected remaining applied: %+v", applied)
	}

	expect := []string{"202403_c", "202402_b"}
	if len(downCalls) != len(expect) {
		t.Fatalf("downCalls %v, want %v", downCalls, expect)
	}
	for i, name := range expect {
		if downCalls[i] != name {
			t.Fatalf("downCalls[%d]=%s want %s", i, downCalls[i], name)
		}
	}
}
