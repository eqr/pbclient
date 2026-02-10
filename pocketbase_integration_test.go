package pbclient_test

import (
	"context"
	"testing"

	"github.com/eqr/pbclient"
	"github.com/eqr/pbclient/testpb"
)

// This integration test spins up an in-process PocketBase instance using the
// upstream test harness to exercise basic repository CRUD against real routes.
func TestRepositoryAgainstPocketBase(t *testing.T) {
	pb := testpb.Start(t)
	client := pb.SuperuserClient(t, "test@example.com")

	repo := pbclient.NewRepository[map[string]any](client, "demo2")

	ctx := context.Background()

	list, err := repo.List(ctx, pbclient.ListOptions{PerPage: 1})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Items) == 0 {
		t.Fatalf("expected seeded demo records")
	}

	created, err := repo.Create(ctx, map[string]any{"title": "pbclient integration"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	createdMap := *created
	id, _ := createdMap["id"].(string)
	title, _ := createdMap["title"].(string)
	if id == "" || title != "pbclient integration" {
		t.Fatalf("Create returned unexpected record: %+v", createdMap)
	}

	fetched, err := repo.Get(ctx, id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	fetchedMap := *fetched
	if fetchedMap["title"] != title {
		t.Fatalf("Get mismatch: got %v want %v", fetchedMap["title"], title)
	}

	updated, err := repo.Update(ctx, id, map[string]any{"title": "pbclient updated"})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	updatedMap := *updated
	if updatedMap["title"] != "pbclient updated" {
		t.Fatalf("Update mismatch: got %v", updatedMap["title"])
	}

	if err := repo.Delete(ctx, id); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}
