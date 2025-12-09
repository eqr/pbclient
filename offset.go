package pbclient

import (
	"errors"
	"fmt"
	"time"
)

// OffsetProvider defines how offsets are tracked and queried for message consumption.
type OffsetProvider interface {
	// BuildFilter creates a filter expression for records after the given offset.
	// lastOffset is the last processed offset (empty string if starting fresh).
	// userFilter is an optional additional filter to combine.
	BuildFilter(lastOffset string, userFilter string) string

	// ExtractOffset extracts the offset value from a record.
	// Record is represented as a map for generic handling.
	ExtractOffset(record map[string]any) (string, error)

	// InitialOffset returns the offset to use when starting fresh (no saved offset).
	InitialOffset() string

	// SortField returns the field name to sort by for this offset provider.
	// Example: "+created" or "+id"
	SortField() string
}

// TimestampOffsetProvider tracks offsets using PocketBase's built-in created timestamp.
// This works with any collection without requiring schema changes.
type TimestampOffsetProvider struct{}

// NewTimestampOffsetProvider creates a timestamp-based offset provider.
func NewTimestampOffsetProvider() OffsetProvider {
	return &TimestampOffsetProvider{}
}

func (t *TimestampOffsetProvider) BuildFilter(lastOffset string, userFilter string) string {
	var filter string

	if lastOffset == "" || lastOffset == t.InitialOffset() {
		filter = ""
	} else {
		filter = fmt.Sprintf("created > '%s'", lastOffset)
	}

	if userFilter != "" {
		if filter != "" {
			filter = fmt.Sprintf("(%s) && (%s)", filter, userFilter)
		} else {
			filter = userFilter
		}
	}

	return filter
}

func (t *TimestampOffsetProvider) ExtractOffset(record map[string]any) (string, error) {
	created, ok := record["created"].(string)
	if !ok {
		return "", errors.New("record missing 'created' field")
	}
	return created, nil
}

func (t *TimestampOffsetProvider) InitialOffset() string {
	return time.Now().Format(time.RFC3339Nano)
}

func (t *TimestampOffsetProvider) SortField() string {
	return "+created"
}

// IDOffsetProvider tracks offsets using record IDs with lexicographic ordering.
// PocketBase record IDs are 15-character alphanumeric strings.
type IDOffsetProvider struct{}

// NewIDOffsetProvider creates an ID-based offset provider.
func NewIDOffsetProvider() OffsetProvider {
	return &IDOffsetProvider{}
}

func (i *IDOffsetProvider) BuildFilter(lastOffset string, userFilter string) string {
	var filter string

	if lastOffset != "" && lastOffset != i.InitialOffset() {
		filter = fmt.Sprintf("id > '%s'", lastOffset)
	}

	if userFilter != "" {
		if filter != "" {
			filter = fmt.Sprintf("(%s) && (%s)", filter, userFilter)
		} else {
			filter = userFilter
		}
	}

	return filter
}

func (i *IDOffsetProvider) ExtractOffset(record map[string]any) (string, error) {
	id, ok := record["id"].(string)
	if !ok {
		return "", errors.New("record missing 'id' field")
	}
	return id, nil
}

func (i *IDOffsetProvider) InitialOffset() string {
	return ""
}

func (i *IDOffsetProvider) SortField() string {
	return "+id"
}
