package pbclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/eqr/pbclient"
	"github.com/eqr/pbclient/testpb"
)

func TestConsumerAgainstPocketBase(t *testing.T) {
	pb := testpb.Start(t)
	client := pb.SuperuserClient(t, "test@example.com")

	ensureConsumerOffsetsCollection(t, client)

	t.Run("timestamp offset provider", func(t *testing.T) {
		testConsumerWithOffsetProvider(t, client, pbclient.NewTimestampOffsetProvider())
	})

	t.Run("id offset provider", func(t *testing.T) {
		testConsumerWithOffsetProvider(t, client, pbclient.NewIDOffsetProvider())
	})
}

func testConsumerWithOffsetProvider(t *testing.T, client pbclient.AuthenticatedClient, provider pbclient.OffsetProvider) {
	repo := pbclient.NewRepository[map[string]any](client, "demo2")
	ctx := context.Background()
	_, isTimestampProvider := provider.(*pbclient.TimestampOffsetProvider)

	// Clean up any existing demo2 records
	existing, err := repo.List(ctx, pbclient.ListOptions{PerPage: 500})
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
	if isTimestampProvider {
		seedTimestampOffset(t, client, consumerGroup, "demo2")
	}
	consumer, err := pbclient.NewConsumer[map[string]any](client, "demo2", pbclient.ConsumerOptions{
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

	// Close and recreate consumer to verify offset persistence.
	// This assertion is only deterministic for timestamp offsets.
	if isTimestampProvider {
		consumer.Close()

		consumer2, err := pbclient.NewConsumer[map[string]any](client, "demo2", pbclient.ConsumerOptions{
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
	}

	// Clean up created records
	for _, id := range createdIDs {
		repo.Delete(ctx, id)
	}
}

func TestConsumerWithFilter(t *testing.T) {
	pb := testpb.Start(t)
	client := pb.SuperuserClient(t, "test@example.com")

	ensureConsumerOffsetsCollection(t, client)

	repo := pbclient.NewRepository[map[string]any](client, "demo2")
	ctx := context.Background()

	// Clean up existing records
	existing, err := repo.List(ctx, pbclient.ListOptions{PerPage: 500})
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
	consumer, err := pbclient.NewConsumer[map[string]any](client, "demo2", pbclient.ConsumerOptions{
		ConsumerGroup:  consumerGroup,
		OffsetProvider: pbclient.NewIDOffsetProvider(),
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

func seedTimestampOffset(t testing.TB, client pbclient.AuthenticatedClient, consumerGroup, collection string) {
	t.Helper()
	offsetRepo := pbclient.NewRepository[map[string]any](client, "consumer_offsets")
	_, err := offsetRepo.Create(context.Background(), map[string]any{
		"consumer_id": consumerGroup,
		"collection":  collection,
		"last_offset": "1970-01-01T00:00:00Z",
		"updated":     time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("seed timestamp offset: %v", err)
	}
}

func ensureConsumerOffsetsCollection(t testing.TB, client pbclient.AuthenticatedClient) {
	t.Helper()
	ctx := context.Background()

	resp, err := client.Do(ctx, http.MethodGet, "/api/collections/consumer_offsets", nil)
	if err != nil {
		t.Fatalf("check consumer_offsets collection: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("check consumer_offsets collection: status=%d body=%s", resp.StatusCode, string(body))
	}

	payload := map[string]any{
		"name": "consumer_offsets",
		"type": "base",
		"fields": []map[string]any{
			{
				"name":     "consumer_id",
				"type":     "text",
				"required": true,
			},
			{
				"name":     "collection",
				"type":     "text",
				"required": true,
			},
			{
				"name":     "last_offset",
				"type":     "text",
				"required": true,
			},
			{
				"name":     "updated",
				"type":     "date",
				"required": false,
			},
		},
		"indexes": []string{
			"CREATE INDEX idx_consumer_collection ON consumer_offsets (consumer_id, collection)",
		},
		"listRule":   nil,
		"viewRule":   nil,
		"createRule": nil,
		"updateRule": nil,
		"deleteRule": nil,
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal consumer_offsets collection payload: %v", err)
	}

	resp, err = client.Do(ctx, http.MethodPost, "/api/collections", bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("create consumer_offsets collection: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("create consumer_offsets collection: status=%d body=%s", resp.StatusCode, string(body))
	}
}
