//go:build ignore
// +build ignore

package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/eqr/pbclient"
	"github.com/eqr/pbclient/migrations"
)

type Event struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Payload string `json:"payload"`
	Created string `json:"created"`
}

func main() {
	// Connect to PocketBase
	client, err := pbclient.NewClient("https://your-pocketbase-host")
	if err != nil {
		log.Fatal(err)
	}

	authed, err := client.AuthenticateSuperuser(pbclient.Credentials{
		Email:    "admin@example.com",
		Password: "super-secret",
	})
	if err != nil {
		log.Fatal(err)
	}

	// Run migrations to create consumer_offsets collection
	runner := migrations.NewRunner(authed)
	runner.Register(migrations.NewConsumerOffsetsMigration())
	if err := runner.Run(context.Background()); err != nil {
		log.Fatalf("run migrations: %v", err)
	}

	// Create consumer with timestamp-based offset tracking
	consumer, err := pbclient.NewConsumer[Event](authed, "events", pbclient.ConsumerOptions{
		ConsumerGroup:  "event-processor",
		OffsetProvider: pbclient.NewTimestampOffsetProvider(),
		Filter:         "type = 'user_action'", // Optional: filter messages
		BatchSize:      100,
		PollInterval:   1 * time.Second,
		BufferSize:     100,
	})
	if err != nil {
		log.Fatalf("create consumer: %v", err)
	}
	defer consumer.Close()

	// Start consuming
	ctx := context.Background()
	if err := consumer.Start(ctx); err != nil {
		log.Fatalf("start consumer: %v", err)
	}

	fmt.Println("Consumer started, waiting for messages...")

	// Process messages
	for {
		select {
		case msg := <-consumer.Messages():
			// Process the event
			fmt.Printf("Processing event: type=%s, payload=%s\n", msg.Data.Type, msg.Data.Payload)

			// Simulate processing
			time.Sleep(100 * time.Millisecond)

			// Commit the offset to mark as processed
			if err := msg.Commit(ctx); err != nil {
				log.Printf("failed to commit message: %v", err)
				continue
			}

			fmt.Printf("Committed event: %s\n", msg.Data.ID)

		case err := <-consumer.Errors():
			log.Printf("consumer error: %v", err)

		case <-ctx.Done():
			fmt.Println("Context cancelled, shutting down...")
			return
		}
	}
}

// Example: Using ID-based offset provider instead
func exampleWithIDProvider() {
	client, _ := pbclient.NewClient("https://your-pocketbase-host")
	authed, _ := client.AuthenticateSuperuser(pbclient.Credentials{
		Email:    "admin@example.com",
		Password: "super-secret",
	})

	// Use ID-based offset tracking instead of timestamp
	consumer, _ := pbclient.NewConsumer[Event](authed, "events", pbclient.ConsumerOptions{
		ConsumerGroup:  "event-processor-id-based",
		OffsetProvider: pbclient.NewIDOffsetProvider(), // Use record IDs
		BatchSize:      50,
		PollInterval:   500 * time.Millisecond,
	})
	defer consumer.Close()

	consumer.Start(context.Background())

	// Process messages...
	for msg := range consumer.Messages() {
		fmt.Printf("Event: %s\n", msg.Data.ID)
		msg.Commit(context.Background())
	}
}

// Example: Multiple consumers with the same consumer group (shared offset tracking)
//
// WARNING: This provides shared offset tracking, NOT load balancing like Kafka.
// Multiple consumers with the same group will:
// - Read from the same offset and see the same messages
// - Have race conditions when committing offsets
// - Potentially process duplicate messages
//
// This pattern is useful for:
// - High availability (one consumer can take over if another dies)
// - NOT for load balancing (both will process the same messages)
func exampleSharedOffsetTracking() {
	client, _ := pbclient.NewClient("https://your-pocketbase-host")
	authed, _ := client.AuthenticateSuperuser(pbclient.Credentials{
		Email:    "admin@example.com",
		Password: "super-secret",
	})

	// Create two consumers with the same group name
	// They will share offset tracking but BOTH will see the same messages
	consumer1, _ := pbclient.NewConsumer[Event](authed, "events", pbclient.ConsumerOptions{
		ConsumerGroup:  "shared-group",
		OffsetProvider: pbclient.NewTimestampOffsetProvider(),
	})
	defer consumer1.Close()

	consumer2, _ := pbclient.NewConsumer[Event](authed, "events", pbclient.ConsumerOptions{
		ConsumerGroup:  "shared-group", // Same group name
		OffsetProvider: pbclient.NewTimestampOffsetProvider(),
	})
	defer consumer2.Close()

	ctx := context.Background()
	consumer1.Start(ctx)
	consumer2.Start(ctx)

	// Both consumers share the offset but will process duplicate messages
	// Use different consumer groups if you want independent processing
}
