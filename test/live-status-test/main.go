package main

import (
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
)

type Message struct {
	Timestamp   time.Time `json:"timestamp"`
	Label       string    `json:"label"`
	Value       int       `json:"value"`
	Factor      float32   `json:"factor"`
	Reading     float32   `json:"reading"`
	Measurement float32   `json:"measurement"`
	Metric      int       `json:"metric"`
	DFI         int       `json:"dfi"`
}

type LiveStatusEvent struct {
	UUID    uuid.UUID `json:"uuid"`
	CBW     int       `json:"cbw"`
	Pocket  int       `json:"pocket"`
	Product int       `json:"product"`
	Entered int64     `json:"entered"` // Unix timestamp
	Elapsed int       `json:"elapsed"` // Seconds since entry to pocket 16
}

func main() {
	// Connect to NATS (running on localhost:4223 in test setup)
	nc, err := nats.Connect("nats://localhost:4223")
	if err != nil {
		log.Fatal("Failed to connect to NATS:", err)
	}
	defer nc.Close()

	fmt.Println("Connected to NATS")

	// Subscribe to live-status.cbw.1
	receivedEvents := make(chan LiveStatusEvent, 100)
	sub, err := nc.Subscribe("live-status.cbw.1", func(msg *nats.Msg) {
		var event LiveStatusEvent
		if err := json.Unmarshal(msg.Data, &event); err != nil {
			log.Printf("Failed to unmarshal live status event: %v", err)
			return
		}
		fmt.Printf("[EVENT] UUID=%s, CBW=%d, Pocket=%d, Product=%d, Elapsed=%d\n",
			event.UUID, event.CBW, event.Pocket, event.Product, event.Elapsed)
		receivedEvents <- event
	})
	if err != nil {
		log.Fatal("Failed to subscribe:", err)
	}
	defer sub.Unsubscribe()

	fmt.Println("Subscribed to live-status.cbw.1")

	// Also subscribe to live-status.cbw.2 and .3
	nc.Subscribe("live-status.cbw.2", func(msg *nats.Msg) {
		var event LiveStatusEvent
		if err := json.Unmarshal(msg.Data, &event); err != nil {
			return
		}
		fmt.Printf("[EVENT-CBW2] UUID=%s, Elapsed=%d\n", event.UUID, event.Elapsed)
	})

	nc.Subscribe("live-status.cbw.3", func(msg *nats.Msg) {
		var event LiveStatusEvent
		if err := json.Unmarshal(msg.Data, &event); err != nil {
			return
		}
		fmt.Printf("[EVENT-CBW3] UUID=%s, Elapsed=%d\n", event.UUID, event.Elapsed)
	})

	// Give subscriber time to connect
	fmt.Println("Waiting for subscriber to be ready...")
	time.Sleep(3 * time.Second)

	// Publish multiple test messages to trigger loads through pockets
	// We need to publish enough messages so some reach pocket 16
	fmt.Println("Publishing test messages...")

	// Publish messages for CBW1 (Metric=1)
	for i := 0; i < 20; i++ {
		testMsg := Message{
			Timestamp:   time.Now().Add(time.Duration(i) * time.Millisecond * 100),
			Label:       fmt.Sprintf("test-load-%d", i),
			Value:       100 + i, // product varies
			Factor:      1.0,
			Reading:     1.0,
			Measurement: 1.0,
			Metric:      1, // CBW1
			DFI:         1,
		}

		data, err := json.Marshal(testMsg)
		if err != nil {
			log.Printf("Failed to marshal message %d: %v", i, err)
			continue
		}

		if err := nc.Publish("eventstream.test", data); err != nil {
			log.Printf("Failed to publish message %d: %v", i, err)
		}
		time.Sleep(50 * time.Millisecond) // Small delay between messages
	}

	fmt.Println("Published 20 test messages. Waiting for live status events...")

	// Collect events for 15 seconds
	timeout := time.After(15 * time.Second)
	eventCount := 0
	var events []LiveStatusEvent

	for {
		select {
		case event := <-receivedEvents:
			eventCount++
			events = append(events, event)
			fmt.Printf("Received event %d: elapsed=%d\n", eventCount, event.Elapsed)

			// Check if we have events with elapsed > 0 (shows timer is incrementing)
			if event.Elapsed > 0 {
				fmt.Printf("✓ Got event with elapsed=%d (timer is incrementing)\n", event.Elapsed)
			}

		case <-timeout:
			fmt.Printf("\n=== Test Complete ===\n")
			fmt.Printf("Total events received: %d\n", eventCount)

			if eventCount == 0 {
				log.Fatal("❌ No live status events received - test failed")
			}

			// Analyze events
			byUUID := make(map[uuid.UUID][]LiveStatusEvent)
			for _, e := range events {
				byUUID[e.UUID] = append(byUUID[e.UUID], e)
			}

			fmt.Printf("Events from %d different loads:\n", len(byUUID))
			for uuid, evs := range byUUID {
				fmt.Printf("  UUID %s: %d events\n", uuid, len(evs))
				// Check if elapsed times are increasing
				for i := 1; i < len(evs); i++ {
					if evs[i].Elapsed > evs[i-1].Elapsed {
						fmt.Printf("    ✓ Elapsed increasing: %d -> %d\n", evs[i-1].Elapsed, evs[i].Elapsed)
					}
				}
			}

			// Check if we got events with elapsed=0 (initial) and elapsed>0 (updates)
			hasZeroElapsed := false
			hasPositiveElapsed := false
			for _, e := range events {
				if e.Elapsed == 0 {
					hasZeroElapsed = true
				}
				if e.Elapsed > 0 {
					hasPositiveElapsed = true
				}
			}

			if hasZeroElapsed {
				fmt.Println("✓ Received initial events (elapsed=0)")
			}
			if hasPositiveElapsed {
				fmt.Println("✓ Received update events (elapsed>0)")
			}

			if eventCount >= 3 {
				fmt.Println("✅ Test passed: Live status events are being published")
			} else {
				fmt.Println("⚠️  Test inconclusive: Few events received")
			}
			return
		}
	}
}
