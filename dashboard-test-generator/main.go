package main

import (
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/nats-io/nats.go"
)

// Message matches the struct published by the publisher
type Message struct {
	Timestamp   time.Time `json:"timestamp"`
	Label       string    `json:"label"`
	Value       int       `json:"value"` // product number
	Factor      float32   `json:"factor"`
	Reading     float32   `json:"reading"`
	Measurement float32   `json:"measurement"`
	Metric      int       `json:"metric"` // 1=CBW1, 2=CBW2, 5=CBW3
	DFI         int       `json:"dfi"`
}

func main() {
	// Connect to NATS
	nc, err := nats.Connect("nats://nats:4222")
	if err != nil {
		log.Fatal("Failed to connect to NATS:", err)
	}
	defer nc.Close()

	log.Println("Test generator connected to NATS - publishing to eventstream.*")

	// Publish initial burst of 16 events for each CBW to fill pockets 1-16
	log.Println("Publishing initial burst of 16 events per CBW...")
	publishInitialBurst(nc)
	log.Println("Initial burst complete. Loads should now be at pocket 16.")

	// Counter to vary product numbers
	counter := 100 // Start after initial burst

	// Generate events every 3 minutes to simulate new loads
	ticker := time.NewTicker(3 * time.Minute)
	defer ticker.Stop()

	// Publish first event immediately after burst
	log.Println("Waiting for 10 seconds before first 3-minute event...")
	time.Sleep(10 * time.Second)
	publishEvents(nc, counter)
	counter++

	// Then every 3 minutes
	for range ticker.C {
		log.Println("Publishing 3-minute interval event...")
		publishEvents(nc, counter)
		counter++
	}
}

func publishInitialBurst(nc *nats.Conn) {
	// Publish 16 events for each CBW to fill pockets 1-16
	for i := 0; i < 16; i++ {
		now := time.Now().Add(time.Duration(i) * time.Millisecond * 100)
		baseProduct := 5000 + i*10 // Different range for initial burst

		// Publish for all three CBWs
		events := []Message{
			{
				Timestamp:   now,
				Label:       fmt.Sprintf("%d", 1),
				Value:       baseProduct + 1,
				Factor:      1.0,
				Reading:     1.0,
				Measurement: 1.0,
				Metric:      1,
				DFI:         1,
			},
			{
				Timestamp:   now,
				Label:       fmt.Sprintf("%d", 2),
				Value:       baseProduct + 2,
				Factor:      1.0,
				Reading:     1.0,
				Measurement: 1.0,
				Metric:      2,
				DFI:         1,
			},
			{
				Timestamp:   now,
				Label:       fmt.Sprintf("%d", 5),
				Value:       baseProduct + 3,
				Factor:      1.0,
				Reading:     1.0,
				Measurement: 1.0,
				Metric:      5,
				DFI:         1,
			},
		}

		for _, ev := range events {
			data, err := json.Marshal(ev)
			if err != nil {
				log.Printf("Failed to marshal event: %v", err)
				continue
			}
			topic := fmt.Sprintf("eventstream.%d", ev.Metric)
			if err := nc.Publish(topic, data); err != nil {
				log.Printf("Failed to publish to %s: %v", topic, err)
				continue
			}
			log.Printf("Initial burst %d/%d to %s: Metric=%d, Product=%d",
				i+1, 16, topic, ev.Metric, ev.Value)
		}

		// Small delay to avoid overwhelming the system
		if i < 15 {
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func publishEvents(nc *nats.Conn, counter int) {
	now := time.Now()
	baseProduct := 10000 + (counter%1000)*100

	// Publish events for all three CBWs
	events := []Message{
		{
			Timestamp:   now,
			Label:       fmt.Sprintf("%d", 1), // Metric 1 = CBW1
			Value:       baseProduct + 1,
			Factor:      1.0,
			Reading:     1.0,
			Measurement: 1.0,
			Metric:      1, // CBW1
			DFI:         1,
		},
		{
			Timestamp:   now,
			Label:       fmt.Sprintf("%d", 2), // Metric 2 = CBW2
			Value:       baseProduct + 2,
			Factor:      1.0,
			Reading:     1.0,
			Measurement: 1.0,
			Metric:      2, // CBW2
			DFI:         1,
		},
		{
			Timestamp:   now,
			Label:       fmt.Sprintf("%d", 5), // Metric 5 = CBW3
			Value:       baseProduct + 3,
			Factor:      1.0,
			Reading:     1.0,
			Measurement: 1.0,
			Metric:      5, // CBW3
			DFI:         1,
		},
	}

	for _, ev := range events {
		data, err := json.Marshal(ev)
		if err != nil {
			log.Printf("Failed to marshal event: %v", err)
			continue
		}
		// Publish to eventstream.{metric} as the real publisher does
		topic := fmt.Sprintf("eventstream.%d", ev.Metric)
		if err := nc.Publish(topic, data); err != nil {
			log.Printf("Failed to publish to %s: %v", topic, err)
			continue
		}
		log.Printf("Published to %s: Metric=%d, Product=%d",
			topic, ev.Metric, ev.Value)
	}
}
