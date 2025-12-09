package pbclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ConsumerOptions configures consumer behavior.
type ConsumerOptions struct {
	// ConsumerGroup identifies this consumer (REQUIRED).
	// Multiple consumers with the same group name will share offset tracking.
	//
	// WARNING: Unlike Kafka, this does NOT provide load balancing.
	// Multiple consumers in the same group will:
	//   - See and process the SAME messages (duplicates)
	//   - Have race conditions on offset commits
	//   - Risk losing at-least-once delivery guarantees
	// Use shared groups only for high availability, not load distribution.
	ConsumerGroup string

	// OffsetProvider determines offset tracking strategy (REQUIRED).
	// Use NewTimestampOffsetProvider() or NewIDOffsetProvider().
	OffsetProvider OffsetProvider

	// Filter to apply when fetching messages (optional).
	Filter string

	// BatchSize for polling messages (default: 100).
	BatchSize int

	// PollInterval between checks for new messages (default: 1s).
	PollInterval time.Duration

	// BufferSize for message channel (default: 100).
	BufferSize int

	// ErrorBufferSize for error channel (default: 10).
	ErrorBufferSize int

	// OffsetCollection is the collection name for storing offsets (default: "consumer_offsets").
	OffsetCollection string
}

// Message wraps a record with commit capability.
type Message[T any] struct {
	Data   T
	offset string

	consumer *Consumer[T]
}

// Commit marks this message as successfully processed by updating the consumer offset.
func (m *Message[T]) Commit(ctx context.Context) error {
	return m.consumer.commitOffset(ctx, m.offset)
}

// Consumer manages offset-tracked consumption from a PocketBase collection.
type Consumer[T any] struct {
	collection string
	client     AuthenticatedClient
	opts       ConsumerOptions

	repo       *Repository[T]
	offsetRepo *Repository[map[string]any]

	messages chan Message[T]
	errors   chan error
	done     chan struct{}

	mu         sync.RWMutex
	lastOffset string
	offsetID   string

	closeOnce sync.Once
}

// consumerOffsetRecord represents the stored offset for a consumer group.
type consumerOffsetRecord struct {
	ID         string `json:"id,omitempty"`
	ConsumerID string `json:"consumer_id"`
	Collection string `json:"collection"`
	LastOffset string `json:"last_offset"`
	Updated    string `json:"updated"`
}

// NewConsumer creates a consumer that reads from a collection with offset tracking.
func NewConsumer[T any](
	client AuthenticatedClient,
	collection string,
	opts ConsumerOptions,
) (*Consumer[T], error) {
	if client == nil {
		return nil, errors.New("client is required")
	}
	if collection == "" {
		return nil, errors.New("collection is required")
	}
	if opts.ConsumerGroup == "" {
		return nil, errors.New("ConsumerGroup is required")
	}
	if opts.OffsetProvider == nil {
		return nil, errors.New("OffsetProvider is required - use NewTimestampOffsetProvider() or NewIDOffsetProvider()")
	}

	if opts.BatchSize <= 0 {
		opts.BatchSize = 100
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 1 * time.Second
	}
	if opts.BufferSize <= 0 {
		opts.BufferSize = 100
	}
	if opts.ErrorBufferSize <= 0 {
		opts.ErrorBufferSize = 10
	}
	if opts.OffsetCollection == "" {
		opts.OffsetCollection = "consumer_offsets"
	}

	consumer := &Consumer[T]{
		collection: collection,
		client:     client,
		opts:       opts,
		repo:       NewRepository[T](client, collection),
		offsetRepo: NewRepository[map[string]any](client, opts.OffsetCollection),
		messages:   make(chan Message[T], opts.BufferSize),
		errors:     make(chan error, opts.ErrorBufferSize),
		done:       make(chan struct{}),
	}

	return consumer, nil
}

// Start begins consuming messages. Call this before reading from Messages() channel.
func (c *Consumer[T]) Start(ctx context.Context) error {
	if err := c.loadOffset(ctx); err != nil {
		return fmt.Errorf("load offset: %w", err)
	}

	go c.pollLoop(ctx)

	return nil
}

// Messages returns the channel for receiving messages.
func (c *Consumer[T]) Messages() <-chan Message[T] {
	return c.messages
}

// Errors returns the channel for receiving errors.
func (c *Consumer[T]) Errors() <-chan error {
	return c.errors
}

// Close stops the consumer and releases resources.
func (c *Consumer[T]) Close() error {
	c.closeOnce.Do(func() {
		close(c.done)
	})
	return nil
}

// loadOffset loads the last processed offset from storage.
func (c *Consumer[T]) loadOffset(ctx context.Context) error {
	filter := And(
		Eq("consumer_id", c.opts.ConsumerGroup),
		Eq("collection", c.collection),
	)

	result, err := c.offsetRepo.List(ctx, ListOptions{
		Filter:  filter,
		PerPage: 1,
	})

	if err != nil {
		return fmt.Errorf("query offset: %w", err)
	}

	if len(result.Items) == 0 {
		c.mu.Lock()
		c.lastOffset = c.opts.OffsetProvider.InitialOffset()
		c.mu.Unlock()
		return nil
	}

	record := result.Items[0]
	id, _ := record["id"].(string)
	lastOffset, _ := record["last_offset"].(string)

	c.mu.Lock()
	c.offsetID = id
	c.lastOffset = lastOffset
	c.mu.Unlock()

	return nil
}

// commitOffset updates the stored offset.
func (c *Consumer[T]) commitOffset(ctx context.Context, offset string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if offset == "" {
		return errors.New("offset is empty")
	}

	c.lastOffset = offset

	offsetRecord := map[string]any{
		"consumer_id": c.opts.ConsumerGroup,
		"collection":  c.collection,
		"last_offset": offset,
		"updated":     time.Now().Format(time.RFC3339),
	}

	var err error
	if c.offsetID == "" {
		created, createErr := c.offsetRepo.Create(ctx, offsetRecord)
		if createErr != nil {
			return fmt.Errorf("create offset: %w", createErr)
		}
		if created != nil {
			if id, ok := (*created)["id"].(string); ok {
				c.offsetID = id
			}
		}
		err = createErr
	} else {
		_, err = c.offsetRepo.Update(ctx, c.offsetID, offsetRecord)
	}

	if err != nil {
		return fmt.Errorf("update offset: %w", err)
	}

	return nil
}

// pollLoop continuously polls for new messages.
func (c *Consumer[T]) pollLoop(ctx context.Context) {
	ticker := time.NewTicker(c.opts.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-c.done:
			return
		case <-ticker.C:
			if err := c.fetchBatch(ctx); err != nil {
				select {
				case c.errors <- fmt.Errorf("fetch batch: %w", err):
				default:
				}
			}
		}
	}
}

// fetchBatch fetches a batch of messages and sends them to the messages channel.
func (c *Consumer[T]) fetchBatch(ctx context.Context) error {
	c.mu.RLock()
	currentOffset := c.lastOffset
	c.mu.RUnlock()

	filter := c.opts.OffsetProvider.BuildFilter(currentOffset, c.opts.Filter)

	result, err := c.repo.List(ctx, ListOptions{
		Filter:  filter,
		Sort:    c.opts.OffsetProvider.SortField(),
		PerPage: c.opts.BatchSize,
	})

	if err != nil {
		return err
	}

	if len(result.Items) == 0 {
		return nil
	}

	for _, item := range result.Items {
		recordMap, err := toMap(item)
		if err != nil {
			select {
			case c.errors <- fmt.Errorf("convert record to map: %w", err):
			default:
			}
			continue
		}

		offset, err := c.opts.OffsetProvider.ExtractOffset(recordMap)
		if err != nil {
			select {
			case c.errors <- fmt.Errorf("extract offset: %w", err):
			default:
			}
			continue
		}

		msg := Message[T]{
			Data:     item,
			offset:   offset,
			consumer: c,
		}

		select {
		case c.messages <- msg:
		case <-c.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return nil
}

// toMap converts a generic type to map[string]any via JSON marshaling.
func toMap(v any) (map[string]any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}

	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}

	return m, nil
}
