package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"
)

// LiveStatusEvent matches the struct published by subscriber
type LiveStatusEvent struct {
	UUID    string `json:"uuid"`
	CBW     int    `json:"cbw"`
	Pocket  int    `json:"pocket"`
	Product int    `json:"product"`
	Entered int64  `json:"entered"` // Unix timestamp
	Elapsed int    `json:"elapsed"` // Seconds since entry to pocket 16
}

// CBWState holds current state for a CBW
type CBWState struct {
	Product int       `json:"product"`
	Elapsed int       `json:"elapsed"`
	Updated time.Time `json:"updated"`
}

// Hub manages WebSocket clients and broadcasts messages
type Hub struct {
	clients    map[*websocket.Conn]bool
	register   chan *websocket.Conn
	unregister chan *websocket.Conn
	broadcast  chan []byte
	mu         sync.RWMutex
	states     map[int]CBWState // key: CBW number (1,2,3)
}

func NewHub() *Hub {
	return &Hub{
		clients:    make(map[*websocket.Conn]bool),
		register:   make(chan *websocket.Conn),
		unregister: make(chan *websocket.Conn),
		broadcast:  make(chan []byte),
		states:     make(map[int]CBWState),
	}
}

func (h *Hub) Run() {
	for {
		select {
		case client := <-h.register:
			h.mu.Lock()
			h.clients[client] = true
			h.mu.Unlock()
			// Send current state to new client
			h.sendCurrentState(client)
			log.Printf("Client connected. Total clients: %d", len(h.clients))

		case client := <-h.unregister:
			h.mu.Lock()
			if _, ok := h.clients[client]; ok {
				delete(h.clients, client)
				client.Close()
			}
			h.mu.Unlock()
			log.Printf("Client disconnected. Total clients: %d", len(h.clients))

		case message := <-h.broadcast:
			h.mu.RLock()
			for client := range h.clients {
				if err := client.WriteMessage(websocket.TextMessage, message); err != nil {
					log.Printf("WebSocket write error: %v", err)
					h.unregister <- client
				}
			}
			h.mu.RUnlock()
		}
	}
}

func (h *Hub) sendCurrentState(client *websocket.Conn) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	for cbw, state := range h.states {
		msg := map[string]interface{}{
			"cbw":     cbw,
			"product": state.Product,
			"elapsed": state.Elapsed,
		}
		data, err := json.Marshal(msg)
		if err != nil {
			log.Printf("Failed to marshal state: %v", err)
			continue
		}
		if err := client.WriteMessage(websocket.TextMessage, data); err != nil {
			log.Printf("Failed to send initial state: %v", err)
			return
		}
	}
}

func (h *Hub) UpdateState(event LiveStatusEvent) {
	h.mu.Lock()
	h.states[event.CBW] = CBWState{
		Product: event.Product,
		Elapsed: event.Elapsed,
		Updated: time.Now(),
	}
	h.mu.Unlock()

	// Broadcast update to all clients
	msg := map[string]interface{}{
		"type":    "update",
		"cbw":     event.CBW,
		"product": event.Product,
		"elapsed": event.Elapsed,
	}
	data, err := json.Marshal(msg)
	if err != nil {
		log.Printf("Failed to marshal update: %v", err)
		return
	}
	log.Printf("Broadcasting update for CBW %d to %d clients", event.CBW, len(h.clients))
	h.broadcast <- data
}

func getNATSURL() string {
	if url := os.Getenv("NATS_URL"); url != "" {
		return url
	}
	return "nats://nats:4222"
}

func connectNATS() (*nats.Conn, error) {
	url := getNATSURL()
	maxRetries := 5
	var nc *nats.Conn
	var err error

	for attempt := 1; attempt <= maxRetries; attempt++ {
		nc, err = nats.Connect(url,
			nats.MaxReconnects(-1),
			nats.ReconnectWait(2*time.Second),
			nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
				log.Printf("NATS disconnected: %v", err)
			}),
			nats.ReconnectHandler(func(_ *nats.Conn) {
				log.Println("NATS reconnected")
			}),
		)
		if err == nil {
			log.Printf("Connected to NATS at %s", url)
			return nc, nil
		}
		log.Printf("NATS connection attempt %d failed: %v", attempt, err)
		if attempt < maxRetries {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
	}
	return nil, fmt.Errorf("failed to connect to NATS after %d attempts: %v", maxRetries, err)
}

func main() {
	// Create hub
	hub := NewHub()
	go hub.Run()

	// Connect to NATS
	nc, err := connectNATS()
	if err != nil {
		log.Fatal(err)
	}
	defer nc.Close()

	// Subscribe to live status topics
	_, err = nc.Subscribe("live-status.cbw.>", func(m *nats.Msg) {
		var event LiveStatusEvent
		if err := json.Unmarshal(m.Data, &event); err != nil {
			log.Printf("Failed to unmarshal live status event: %v", err)
			return
		}
		// Validate CBW is 1,2,3
		if event.CBW < 1 || event.CBW > 3 {
			log.Printf("Invalid CBW number: %d", event.CBW)
			return
		}
		log.Printf("Received live status: CBW=%d, Product=%d, Elapsed=%ds",
			event.CBW, event.Product, event.Elapsed)
		hub.UpdateState(event)
	})
	if err != nil {
		log.Fatal("Failed to subscribe to NATS:", err)
	}
	log.Println("Subscribed to live-status.cbw.>")

	// WebSocket upgrader
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return true // Allow all origins for development
		},
	}

	// HTTP handlers
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "static/index.html")
	})

	http.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Printf("WebSocket upgrade failed: %v", err)
			return
		}
		log.Printf("WebSocket client connected from %s", r.RemoteAddr)
		hub.register <- conn

		// Keep connection alive
		go func() {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					log.Printf("WebSocket client disconnected from %s", conn.RemoteAddr())
					hub.unregister <- conn
					break
				}
			}
		}()
	})

	// Serve static files
	fs := http.FileServer(http.Dir("static"))
	http.Handle("/static/", http.StripPrefix("/static/", fs))

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	addr := ":" + port

	log.Printf("Dashboard server starting on http://localhost%s", addr)
	if err := http.ListenAndServe(addr, nil); err != nil {
		log.Fatal("HTTP server error:", err)
	}
}
