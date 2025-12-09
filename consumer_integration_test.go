//go:build integration

package pbclient

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/eqr/pbclient/migrations"
	"github.com/pocketbase/pocketbase/core"
)

func TestConsumerAgainstPocketBase(t *testing.T) {
	app, server := newPocketBaseServer(t)
	t.Cleanup(func() {
		server.Close()
		app.Cleanup()
	})

	token := newAuthToken(t, app, core.CollectionNameSuperusers, "test@example.com")

	raw, err := NewClient(server.URL, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	client := &authenticatedClient{
		client:       raw.(*client),
		token:        token,
		tokenExpires: time.Now().Add(time.Hour),
	}

	// Run migration to create consumer_offsets collection
	runner := migrations.NewRunner(client)
	runner.Register(migrations.NewConsumerOffsetsMigration())
	if err := runner.Run(context.Background()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	t.Run("timestamp offset provider", func(t *testing.T) {
		testConsumerWithOffsetProvider(t, client, NewTimestampOffsetProvider())
	})

	t.Run("id offset provider", func(t *testing.T) {
		testConsumerWithOffsetProvider(t, client, NewIDOffsetProvider())
	})
}

func testConsumerWithOffsetProvider(t *testing.T, client *authenticatedClient, provider OffsetProvider) {
	repo := NewRepository[map[string]any](client, "demo2")
	ctx := context.Background()

	// Clean up any existing demo2 records
	existing, err := repo.List(ctx, ListOptions{PerPage: 500})
	if err != nil {
		t.Fatalf("list existing: %v", err)
	}
	for _, item := range existing.Items {
		if id, ok := item["id"].(string); ok {
			repo.Delete(ctx, id)
		}
	}

	// Create consumer
	consumerGroup := fmt.Sprintf("test-consumer-%s-%d", provider.InitialOffset(), time.Now().UnixNano())
	consumer, err := NewConsumer[map[string]any](client, "demo2", ConsumerOptions{
		ConsumerGroup:  consumerGroup,
		OffsetProvider: provider,
		BatchSize:      10,
		PollInterval:   100 * time.Millisecond,
		BufferSize:     50,
	})
	if err != nil {
		t.Fatalf("NewConsumer: %v", err)
	}
	defer consumer.Close()

	// Start consumer
	if err := consumer.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Create some messages
	numMessages := 5
	createdIDs := make([]string, 0, numMessages)
	for i := 0; i < numMessages; i++ {
		created, err := repo.Create(ctx, map[string]any{
			"title": fmt.Sprintf("message-%d", i),
		})
		if err != nil {
			t.Fatalf("Create message %d: %v", i, err)
		}
		createdIDs = append(createdIDs, (*created)["id"].(string))
		time.Sleep(10 * time.Millisecond) // Small delay to ensure ordering
	}

	// Consume and commit messages
	receivedCount := 0
	timeout := time.After(5 * time.Second)

	for receivedCount < numMessages {
		select {
		case msg := <-consumer.Messages():
			title, _ := msg.Data["title"].(string)
			t.Logf("Received message: %s", title)

			if err := msg.Commit(ctx); err != nil {
				t.Fatalf("Commit: %v", err)
			}

			receivedCount++

		case err := <-consumer.Errors():
			t.Fatalf("Consumer error: %v", err)

		case <-timeout:
			t.Fatalf("timeout waiting for messages, received %d/%d", receivedCount, numMessages)
		}
	}

	if receivedCount != numMessages {
		t.Fatalf("expected %d messages, got %d", numMessages, receivedCount)
	}

	// Close and recreate consumer to verify offset persistence
	consumer.Close()

	consumer2, err := NewConsumer[map[string]any](client, "demo2", ConsumerOptions{
		ConsumerGroup:  consumerGroup,
		OffsetProvider: provider,
		BatchSize:      10,
		PollInterval:   100 * time.Millisecond,
		BufferSize:     50,
	})
	if err != nil {
		t.Fatalf("NewConsumer (2nd): %v", err)
	}
	defer consumer2.Close()

	if err := consumer2.Start(ctx); err != nil {
		t.Fatalf("Start (2nd): %v", err)
	}

	// Create new messages
	for i := numMessages; i < numMessages+3; i++ {
		created, err := repo.Create(ctx, map[string]any{
			"title": fmt.Sprintf("message-%d", i),
		})
		if err != nil {
			t.Fatalf("Create message %d: %v", i, err)
		}
		createdIDs = append(createdIDs, (*created)["id"].(string))
		time.Sleep(10 * time.Millisecond)
	}

	// Should only receive the new messages (not the already committed ones)
	newMessagesCount := 0
	timeout = time.After(3 * time.Second)

	for newMessagesCount < 3 {
		select {
		case msg := <-consumer2.Messages():
			title, _ := msg.Data["title"].(string)
			t.Logf("Received new message: %s", title)

			if err := msg.Commit(ctx); err != nil {
				t.Fatalf("Commit (2nd): %v", err)
			}

			newMessagesCount++

		case err := <-consumer2.Errors():
			t.Fatalf("Consumer error (2nd): %v", err)

		case <-timeout:
			t.Fatalf("timeout waiting for new messages, received %d/3", newMessagesCount)
		}
	}

	// Verify no duplicate messages
	select {
	case msg := <-consumer2.Messages():
		t.Fatalf("received unexpected duplicate message: %v", msg.Data)
	case <-time.After(500 * time.Millisecond):
		// Good, no duplicates
	}

	// Clean up created records
	for _, id := range createdIDs {
		repo.Delete(ctx, id)
	}
}

func TestConsumerWithFilter(t *testing.T) {
	app, server := newPocketBaseServer(t)
	t.Cleanup(func() {
		server.Close()
		app.Cleanup()
	})

	token := newAuthToken(t, app, core.CollectionNameSuperusers, "test@example.com")

	raw, err := NewClient(server.URL, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	client := &authenticatedClient{
		client:       raw.(*client),
		token:        token,
		tokenExpires: time.Now().Add(time.Hour),
	}

	// Run migration
	runner := migrations.NewRunner(client)
	runner.Register(migrations.NewConsumerOffsetsMigration())
	if err := runner.Run(context.Background()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	repo := NewRepository[map[string]any](client, "demo2")
	ctx := context.Background()

	// Clean up existing records
	existing, err := repo.List(ctx, ListOptions{PerPage: 500})
	if err != nil {
		t.Fatalf("list existing: %v", err)
	}
	for _, item := range existing.Items {
		if id, ok := item["id"].(string); ok {
			repo.Delete(ctx, id)
		}
	}

	// Create consumer with filter
	consumerGroup := fmt.Sprintf("test-filter-consumer-%d", time.Now().UnixNano())
	consumer, err := NewConsumer[map[string]any](client, "demo2", ConsumerOptions{
		ConsumerGroup:  consumerGroup,
		OffsetProvider: NewTimestampOffsetProvider(),
		Filter:         "title ~ 'important%'",
		BatchSize:      10,
		PollInterval:   100 * time.Millisecond,
		BufferSize:     50,
	})
	if err != nil {
		t.Fatalf("NewConsumer: %v", err)
	}
	defer consumer.Close()

	if err := consumer.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Create messages - some matching filter, some not
	createdIDs := make([]string, 0)
	for i := 0; i < 3; i++ {
		created, err := repo.Create(ctx, map[string]any{
			"title": fmt.Sprintf("important-message-%d", i),
		})
		if err != nil {
			t.Fatalf("Create important message %d: %v", i, err)
		}
		createdIDs = append(createdIDs, (*created)["id"].(string))
		time.Sleep(10 * time.Millisecond)
	}

	for i := 0; i < 3; i++ {
		created, err := repo.Create(ctx, map[string]any{
			"title": fmt.Sprintf("normal-message-%d", i),
		})
		if err != nil {
			t.Fatalf("Create normal message %d: %v", i, err)
		}
		createdIDs = append(createdIDs, (*created)["id"].(string))
		time.Sleep(10 * time.Millisecond)
	}

	// Should only receive the "important" messages
	receivedCount := 0
	timeout := time.After(3 * time.Second)

	for receivedCount < 3 {
		select {
		case msg := <-consumer.Messages():
			title, _ := msg.Data["title"].(string)
			if title[:9] != "important" {
				t.Fatalf("received unexpected message: %s", title)
			}
			t.Logf("Received filtered message: %s", title)

			if err := msg.Commit(ctx); err != nil {
				t.Fatalf("Commit: %v", err)
			}

			receivedCount++

		case err := <-consumer.Errors():
			t.Fatalf("Consumer error: %v", err)

		case <-timeout:
			t.Fatalf("timeout waiting for messages, received %d/3", receivedCount)
		}
	}

	// Verify no additional messages
	select {
	case msg := <-consumer.Messages():
		t.Fatalf("received unexpected message: %v", msg.Data)
	case <-time.After(500 * time.Millisecond):
		// Good, no extra messages
	}

	// Clean up
	for _, id := range createdIDs {
		repo.Delete(ctx, id)
	}
}
