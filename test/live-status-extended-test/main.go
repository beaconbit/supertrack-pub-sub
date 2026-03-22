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
	events := make(chan LiveStatusEvent, 1000)
	sub, err := nc.Subscribe("live-status.cbw.1", func(msg *nats.Msg) {
		var event LiveStatusEvent
		if err := json.Unmarshal(msg.Data, &event); err != nil {
			log.Printf("Failed to unmarshal live status event: %v", err)
			return
		}
		events <- event
	})
	if err != nil {
		log.Fatal("Failed to subscribe:", err)
	}
	defer sub.Unsubscribe()

	fmt.Println("Subscribed to live-status.cbw.1")

	// Give subscriber time to connect
	time.Sleep(3 * time.Second)

	// Step 1: Publish 16 messages to fill pockets 1-16
	fmt.Println("Publishing 16 initial messages...")
	for i := 0; i < 16; i++ {
		testMsg := Message{
			Timestamp:   time.Now().Add(time.Duration(i) * time.Millisecond * 10),
			Label:       fmt.Sprintf("initial-load-%d", i),
			Value:       100 + i, // product varies
			Factor:      1.0,
			Reading:     1.0,
			Measurement: 1.0,
			Metric:      1, // CBW1
			DFI:         1,
		}

		data, err := json.Marshal(testMsg)
		if err != nil {
			log.Fatal("Failed to marshal message:", err)
		}

		if err := nc.Publish("eventstream.test", data); err != nil {
			log.Fatal("Failed to publish:", err)
		}
		time.Sleep(10 * time.Millisecond) // Small delay to avoid overwhelming
	}
	fmt.Println("16 messages published")

	// Step 2: Wait for first load to reach pocket 16 (elapsed=0)
	fmt.Println("Waiting for first load to reach pocket 16...")
	var firstUUID uuid.UUID
	select {
	case event := <-events:
		if event.Elapsed != 0 {
			log.Fatalf("Expected first event with elapsed=0, got %d", event.Elapsed)
		}
		firstUUID = event.UUID
		fmt.Printf("First load arrived at pocket 16: UUID=%s, elapsed=0\n", firstUUID)
	case <-time.After(10 * time.Second):
		log.Fatal("Timeout waiting for first load to reach pocket 16")
	}

	// Step 3: Monitor for 180 seconds (3 minutes)
	fmt.Println("Monitoring live status events for 180 seconds...")
	collectedEvents := make(map[uuid.UUID][]int) // UUID -> slice of elapsed times
	startTime := time.Now()
	monitorDuration := 180 * time.Second
	timeout := time.After(monitorDuration)

	// Collect events during monitoring period
	for {
		select {
		case event := <-events:
			collectedEvents[event.UUID] = append(collectedEvents[event.UUID], event.Elapsed)
			// Log every 30 seconds for progress
			if len(collectedEvents[firstUUID])%30 == 0 {
				fmt.Printf("Progress: %d events for first load, elapsed up to %d\n",
					len(collectedEvents[firstUUID]), event.Elapsed)
			}
		case <-timeout:
			fmt.Printf("Monitoring period complete. Total time: %v\n", time.Since(startTime))
			goto MonitorComplete
		}
	}

MonitorComplete:

	// Step 4: Validate events for first load
	firstLoadEvents := collectedEvents[firstUUID]
	if len(firstLoadEvents) == 0 {
		log.Fatal("No events collected for first load during monitoring period")
	}

	fmt.Printf("First load events collected: %d\n", len(firstLoadEvents))

	// Check that elapsed times are sequential (allow up to 5 missing seconds)
	// We expect elapsed values from 0 up to around 179
	missing := 0
	maxElapsed := 0
	for i, elapsed := range firstLoadEvents {
		if elapsed > maxElapsed {
			maxElapsed = elapsed
		}
		if i > 0 {
			prev := firstLoadEvents[i-1]
			if elapsed < prev {
				log.Fatalf("Elapsed decreased: %d -> %d", prev, elapsed)
			}
			if elapsed > prev+1 {
				missing += elapsed - prev - 1
				fmt.Printf("  Gap detected: %d -> %d (missing %d seconds)\n",
					prev, elapsed, elapsed-prev-1)
			}
		}
	}

	// Check we got events up to at least 175 seconds (allow some tolerance)
	if maxElapsed < 175 {
		log.Fatalf("Expected elapsed up to at least 175, got max %d", maxElapsed)
	}

	fmt.Printf("First load validation: max elapsed=%d, missing seconds=%d (tolerance: <=5)\n",
		maxElapsed, missing)
	if missing > 5 {
		log.Fatalf("Too many missing seconds: %d > 5", missing)
	}

	// Step 5: Publish 17th message to trigger new load at pocket 16
	fmt.Println("Publishing 17th message to trigger new load...")
	resetMsg := Message{
		Timestamp:   time.Now(),
		Label:       "reset-load",
		Value:       999,
		Factor:      1.0,
		Reading:     1.0,
		Measurement: 1.0,
		Metric:      1,
		DFI:         1,
	}

	data, err := json.Marshal(resetMsg)
	if err != nil {
		log.Fatal("Failed to marshal reset message:", err)
	}
	if err := nc.Publish("eventstream.test", data); err != nil {
		log.Fatal("Failed to publish reset message:", err)
	}
	fmt.Println("17th message published")

	// Step 6: Wait for new load event (elapsed=0 with different UUID)
	fmt.Println("Waiting for new load to reach pocket 16...")
	var secondUUID uuid.UUID
	select {
	case event := <-events:
		if event.Elapsed != 0 {
			log.Fatalf("Expected new load event with elapsed=0, got %d", event.Elapsed)
		}
		if event.UUID == firstUUID {
			log.Fatal("Expected new UUID, got same UUID as first load")
		}
		secondUUID = event.UUID
		fmt.Printf("New load arrived at pocket 16: UUID=%s, elapsed=0\n", secondUUID)
	case <-time.After(10 * time.Second):
		log.Fatal("Timeout waiting for new load to reach pocket 16")
	}

	// Step 7: Monitor for 10 more seconds
	fmt.Println("Monitoring new load for 10 seconds...")
	secondStart := time.Now()
	secondTimeout := time.After(10 * time.Second)
	secondEvents := []int{}

	for {
		select {
		case event := <-events:
			if event.UUID == secondUUID {
				secondEvents = append(secondEvents, event.Elapsed)
				if len(secondEvents)%3 == 0 {
					fmt.Printf("  New load events: %d, elapsed=%d\n",
						len(secondEvents), event.Elapsed)
				}
			}
		case <-secondTimeout:
			fmt.Printf("Second monitoring complete. Total time: %v\n", time.Since(secondStart))
			goto SecondComplete
		}
	}

SecondComplete:

	// Step 8: Validate second load events
	if len(secondEvents) == 0 {
		log.Fatal("No events collected for second load")
	}

	fmt.Printf("Second load events collected: %d\n", len(secondEvents))

	// Check that elapsed times are sequential from 0 up to at least 9
	secondMissing := 0
	secondMax := 0
	for i, elapsed := range secondEvents {
		if elapsed > secondMax {
			secondMax = elapsed
		}
		if i > 0 {
			prev := secondEvents[i-1]
			if elapsed < prev {
				log.Fatalf("Second load elapsed decreased: %d -> %d", prev, elapsed)
			}
			if elapsed > prev+1 {
				secondMissing += elapsed - prev - 1
				fmt.Printf("  Gap detected: %d -> %d (missing %d seconds)\n",
					prev, elapsed, elapsed-prev-1)
			}
		}
	}

	if secondMax < 9 {
		log.Fatalf("Expected second load elapsed up to at least 9, got max %d", secondMax)
	}

	fmt.Printf("Second load validation: max elapsed=%d, missing seconds=%d\n",
		secondMax, secondMissing)

	// Summary
	fmt.Println("\n=== TEST SUMMARY ===")
	fmt.Println("✅ First load (3 minutes):")
	fmt.Printf("   - UUID: %s\n", firstUUID)
	fmt.Printf("   - Events: %d\n", len(firstLoadEvents))
	fmt.Printf("   - Max elapsed: %d\n", maxElapsed)
	fmt.Printf("   - Missing seconds: %d (<=5 tolerance)\n", missing)
	fmt.Println("✅ State reset successful:")
	fmt.Printf("   - New UUID: %s\n", secondUUID)
	fmt.Printf("   - Initial elapsed: 0\n")
	fmt.Println("✅ Second load (10 seconds):")
	fmt.Printf("   - Events: %d\n", len(secondEvents))
	fmt.Printf("   - Max elapsed: %d\n", secondMax)
	fmt.Printf("   - Missing seconds: %d\n", secondMissing)
	fmt.Println("\n🎉 All tests passed! Live status publishing is working correctly.")
}
