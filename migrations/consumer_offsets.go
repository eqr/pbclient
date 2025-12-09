package migrations

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/eqr/pbclient"
)

// ConsumerOffsetsMigration creates the consumer_offsets collection for tracking consumer progress.
type ConsumerOffsetsMigration struct{}

func (m *ConsumerOffsetsMigration) Name() string {
	return "20241209_create_consumer_offsets"
}

func (m *ConsumerOffsetsMigration) Up(client pbclient.AuthenticatedClient) error {
	collection := map[string]any{
		"name": "consumer_offsets",
		"type": "base",
		"schema": []map[string]any{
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

	body, err := json.Marshal(collection)
	if err != nil {
		return fmt.Errorf("marshal collection schema: %w", err)
	}

	resp, err := client.Do(context.Background(), http.MethodPost, "/api/collections", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create consumer_offsets collection: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("create consumer_offsets collection failed (status %d): %s", resp.StatusCode, string(respBody))
	}

	return nil
}

func (m *ConsumerOffsetsMigration) Down(client pbclient.AuthenticatedClient) error {
	resp, err := client.Do(context.Background(), http.MethodGet, "/api/collections", nil)
	if err != nil {
		return fmt.Errorf("list collections: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read collections response: %w", err)
	}

	var result struct {
		Items []map[string]any `json:"items"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("parse collections response: %w", err)
	}

	var collectionID string
	for _, item := range result.Items {
		if name, ok := item["name"].(string); ok && name == "consumer_offsets" {
			if id, ok := item["id"].(string); ok {
				collectionID = id
				break
			}
		}
	}

	if collectionID == "" {
		return nil
	}

	path := fmt.Sprintf("/api/collections/%s", collectionID)
	resp, err = client.Do(context.Background(), http.MethodDelete, path, nil)
	if err != nil {
		return fmt.Errorf("delete consumer_offsets collection: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("delete consumer_offsets collection failed (status %d): %s", resp.StatusCode, string(respBody))
	}

	return nil
}

// NewConsumerOffsetsMigration creates a new consumer offsets migration instance.
func NewConsumerOffsetsMigration() Migration {
	return &ConsumerOffsetsMigration{}
}
