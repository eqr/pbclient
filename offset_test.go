package pbclient

import (
	"testing"
	"time"
)

func TestTimestampOffsetProvider(t *testing.T) {
	provider := NewTimestampOffsetProvider()

	t.Run("BuildFilter with empty offset", func(t *testing.T) {
		filter := provider.BuildFilter("", "status = 'pending'")
		if filter != "status = 'pending'" {
			t.Errorf("expected 'status = 'pending'', got '%s'", filter)
		}
	})

	t.Run("BuildFilter with offset", func(t *testing.T) {
		offset := "2024-12-09T10:30:00.000Z"
		filter := provider.BuildFilter(offset, "")
		expected := "created > '2024-12-09T10:30:00.000Z'"
		if filter != expected {
			t.Errorf("expected '%s', got '%s'", expected, filter)
		}
	})

	t.Run("BuildFilter with offset and user filter", func(t *testing.T) {
		offset := "2024-12-09T10:30:00.000Z"
		filter := provider.BuildFilter(offset, "status = 'pending'")
		expected := "(created > '2024-12-09T10:30:00.000Z') && (status = 'pending')"
		if filter != expected {
			t.Errorf("expected '%s', got '%s'", expected, filter)
		}
	})

	t.Run("ExtractOffset from record", func(t *testing.T) {
		record := map[string]any{
			"id":      "abc123",
			"created": "2024-12-09T10:30:00.000Z",
			"data":    "test",
		}

		offset, err := provider.ExtractOffset(record)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if offset != "2024-12-09T10:30:00.000Z" {
			t.Errorf("expected '2024-12-09T10:30:00.000Z', got '%s'", offset)
		}
	})

	t.Run("ExtractOffset missing created field", func(t *testing.T) {
		record := map[string]any{
			"id":   "abc123",
			"data": "test",
		}

		_, err := provider.ExtractOffset(record)
		if err == nil {
			t.Fatal("expected error for missing 'created' field")
		}
	})

	t.Run("InitialOffset returns current time", func(t *testing.T) {
		before := time.Now()
		offset := provider.InitialOffset()
		after := time.Now()

		parsed, err := time.Parse(time.RFC3339Nano, offset)
		if err != nil {
			t.Fatalf("failed to parse offset: %v", err)
		}

		if parsed.Before(before) || parsed.After(after.Add(time.Second)) {
			t.Errorf("offset not within expected time range")
		}
	})

	t.Run("SortField returns created", func(t *testing.T) {
		sortField := provider.SortField()
		if sortField != "+created" {
			t.Errorf("expected '+created', got '%s'", sortField)
		}
	})
}

func TestIDOffsetProvider(t *testing.T) {
	provider := NewIDOffsetProvider()

	t.Run("BuildFilter with empty offset", func(t *testing.T) {
		filter := provider.BuildFilter("", "status = 'pending'")
		if filter != "status = 'pending'" {
			t.Errorf("expected 'status = 'pending'', got '%s'", filter)
		}
	})

	t.Run("BuildFilter with offset", func(t *testing.T) {
		offset := "abc123xyz456789"
		filter := provider.BuildFilter(offset, "")
		expected := "id > 'abc123xyz456789'"
		if filter != expected {
			t.Errorf("expected '%s', got '%s'", expected, filter)
		}
	})

	t.Run("BuildFilter with offset and user filter", func(t *testing.T) {
		offset := "abc123xyz456789"
		filter := provider.BuildFilter(offset, "status = 'pending'")
		expected := "(id > 'abc123xyz456789') && (status = 'pending')"
		if filter != expected {
			t.Errorf("expected '%s', got '%s'", expected, filter)
		}
	})

	t.Run("ExtractOffset from record", func(t *testing.T) {
		record := map[string]any{
			"id":      "abc123xyz456789",
			"created": "2024-12-09T10:30:00.000Z",
			"data":    "test",
		}

		offset, err := provider.ExtractOffset(record)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if offset != "abc123xyz456789" {
			t.Errorf("expected 'abc123xyz456789', got '%s'", offset)
		}
	})

	t.Run("ExtractOffset missing id field", func(t *testing.T) {
		record := map[string]any{
			"created": "2024-12-09T10:30:00.000Z",
			"data":    "test",
		}

		_, err := provider.ExtractOffset(record)
		if err == nil {
			t.Fatal("expected error for missing 'id' field")
		}
	})

	t.Run("InitialOffset returns empty string", func(t *testing.T) {
		offset := provider.InitialOffset()
		if offset != "" {
			t.Errorf("expected empty string, got '%s'", offset)
		}
	})

	t.Run("SortField returns id", func(t *testing.T) {
		sortField := provider.SortField()
		if sortField != "+id" {
			t.Errorf("expected '+id', got '%s'", sortField)
		}
	})
}
