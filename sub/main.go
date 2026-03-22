package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/nats-io/nats.go"
)

var dead = make(chan Load, 1)

// Live status channels for loads at pocket 16
var cbw1liveCh = make(chan Load, 1)
var cbw2liveCh = make(chan Load, 1)
var cbw3liveCh = make(chan Load, 1)

// Your message struct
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

type Load struct {
	UUID    uuid.UUID
	CBW     int
	Pocket  int
	Product int
	Entered time.Time
	Exited  time.Time
	Delta   int
}

// LiveStatusEvent is published to NATS for live tracking
type LiveStatusEvent struct {
	UUID    uuid.UUID `json:"uuid"`
	CBW     int       `json:"cbw"`
	Pocket  int       `json:"pocket"`
	Product int       `json:"product"`
	Entered int64     `json:"entered"` // Unix timestamp
	Elapsed int       `json:"elapsed"` // Seconds since entry to pocket 16
}

// liveStatusPublisher publishes live status updates to NATS topic "live-status.cbw.{cbw}"
func liveStatusPublisher(nc *nats.Conn, incomingCh <-chan Load, cbw int) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	var currentLoad *Load
	var startTime time.Time
	var elapsed int

	for {
		select {
		case e := <-incomingCh:
			// New load arrived at pocket 16
			currentLoad = &Load{
				UUID:    e.UUID,
				CBW:     e.CBW,
				Pocket:  e.Pocket,
				Product: e.Product,
				Entered: e.Entered,
			}
			startTime = time.Now()
			elapsed = 0

			// Publish initial event
			event := LiveStatusEvent{
				UUID:    currentLoad.UUID,
				CBW:     currentLoad.CBW,
				Pocket:  currentLoad.Pocket,
				Product: currentLoad.Product,
				Entered: currentLoad.Entered.Unix(),
				Elapsed: 0,
			}
			data, _ := json.Marshal(event)
			topic := fmt.Sprintf("live-status.cbw.%d", cbw)
			if err := nc.Publish(topic, data); err != nil {
				log.Printf("Failed to publish live status to %s: %v", topic, err)
			} else {
				log.Printf("Published live status to %s: %v", topic, event)
			}

		case <-ticker.C:
			if currentLoad != nil {
				elapsed = int(time.Since(startTime) / time.Second)
				if elapsed > 3600 {
					// Timeout after 1 hour
					currentLoad = nil
					continue
				}

				// Publish update
				event := LiveStatusEvent{
					UUID:    currentLoad.UUID,
					CBW:     currentLoad.CBW,
					Pocket:  currentLoad.Pocket,
					Product: currentLoad.Product,
					Entered: currentLoad.Entered.Unix(),
					Elapsed: elapsed,
				}
				data, _ := json.Marshal(event)
				topic := fmt.Sprintf("live-status.cbw.%d", cbw)
				if err := nc.Publish(topic, data); err != nil {
					log.Printf("Failed to publish live status to %s: %v", topic, err)
				}
			}
		}
	}
}

// executeWithRetry executes a database operation with exponential backoff retry
func executeWithRetry(ctx context.Context, maxRetries int, operation func() error) error {
	var lastErr error
	for attempt := 1; attempt <= maxRetries; attempt++ {
		lastErr = operation()
		if lastErr == nil {
			return nil
		}

		log.Printf("Database operation attempt %d failed: %v", attempt, lastErr)

		if attempt < maxRetries {
			backoff := time.Duration(attempt*attempt) * time.Second
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
			log.Printf("Retrying in %v...", backoff)

			select {
			case <-time.After(backoff):
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return fmt.Errorf("failed after %d retries: %v", maxRetries, lastErr)
}

func pocketStatusUpdater(
	db *sql.DB,
	incomingCh <-chan Load,
	outgoingCh chan<- Load,
	tableName string) {

	var curr Load
	var prev Load

	// listen for messages
	for {
		select {
		case e := <-incomingCh:
			log.Println(tableName, " loop received msg: ", e)
			if e.Pocket == 16 {
				switch e.CBW {
				case 1:
					cbw1liveCh <- e
				case 2:
					cbw2liveCh <- e
				case 3:
					cbw3liveCh <- e
				}

			}
			// update struct
			curr.UUID = e.UUID
			curr.CBW = e.CBW
			curr.Product = e.Product
			curr.Pocket = e.Pocket + 1
			curr.Entered = e.Entered

			prev.Exited = curr.Entered
			prev.Delta = int(prev.Exited.Sub(prev.Entered) / time.Second)

			log.Println(tableName, " current: ", curr)
			log.Println(tableName, " prev: ", prev)
			if !curr.Entered.IsZero() && !prev.Entered.IsZero() {
				// if there's no missing info
				// Prepare next load to emit after successful commit
				nextLoad := Load{
					UUID:    prev.UUID,
					CBW:     prev.CBW,
					Pocket:  prev.Pocket,
					Product: prev.Product,
					Entered: curr.Entered,
					Exited:  time.Time{},
					Delta:   0,
				}
				// Prepare stay record for previous load
				stayRecord := Load{
					UUID:    prev.UUID,
					CBW:     prev.CBW,
					Pocket:  prev.Pocket,
					Product: prev.Product,
					Entered: prev.Entered,
					Exited:  curr.Entered,
					Delta:   int(curr.Entered.Sub(prev.Entered) / time.Second),
				}
				// Execute transaction with retry
				ctx := context.Background()
				err := executeWithRetry(ctx, 3, func() error {
					tx, err := db.BeginTx(ctx, nil)
					if err != nil {
						return fmt.Errorf("begin transaction: %w", err)
					}
					// Ensure rollback on error
					defer func() {
						if err != nil {
							tx.Rollback()
						}
					}()

					// Insert stay record
					query := fmt.Sprintf(`
		    INSERT INTO %s (
		      id,
		      entered,
		      exited,
		      delta_seconds,
		      product
		    ) VALUES ($1, $2, $3, $4, $5)
		      `, tableName)
					_, err = tx.ExecContext(
						ctx,
						query,
						stayRecord.UUID,
						stayRecord.Entered.Unix(),
						stayRecord.Exited.Unix(),
						stayRecord.Delta,
						stayRecord.Product,
					)
					if err != nil {
						return fmt.Errorf("insert record: %w", err)
					}

					// Commit transaction
					if err := tx.Commit(); err != nil {
						return fmt.Errorf("commit: %w", err)
					}

					return nil
				})

				if err != nil {
					log.Printf("Failed to write to database %s after retries: %v", tableName, err)
					// Don't return - keep goroutine alive for future messages
					// The load progression will be stalled, but system remains operational
					continue
				}

				// Only after successful commit, emit load to next pocket
				log.Println(tableName, " emitting: ", nextLoad)
				outgoingCh <- nextLoad
				log.Println("success writing to database ", tableName, "\n", stayRecord)
			} else {
				log.Println("not writing to database ", tableName, "\n", "maybe curr failed: ", curr, "\nmaybe prev failed: ", prev)
			}
			prev.UUID = curr.UUID
			prev.CBW = curr.CBW
			prev.Pocket = curr.Pocket
			prev.Product = curr.Product
			prev.Entered = curr.Entered
			log.Println("\n final status before next message arrives: \ncurr: ", curr, "\nprev: ", prev)

		}
	}
}

func main() {
	cbw1pocket1Ch := make(chan Load, 1)
	cbw1pocket2Ch := make(chan Load, 1)
	cbw1pocket3Ch := make(chan Load, 1)
	cbw1pocket4Ch := make(chan Load, 1)
	cbw1pocket5Ch := make(chan Load, 1)
	cbw1pocket6Ch := make(chan Load, 1)
	cbw1pocket7Ch := make(chan Load, 1)
	cbw1pocket8Ch := make(chan Load, 1)
	cbw1pocket9Ch := make(chan Load, 1)
	cbw1pocket10Ch := make(chan Load, 1)
	cbw1pocket11Ch := make(chan Load, 1)
	cbw1pocket12Ch := make(chan Load, 1)
	cbw1pocket13Ch := make(chan Load, 1)
	cbw1pocket14Ch := make(chan Load, 1)
	cbw1pocket15Ch := make(chan Load, 1)
	cbw1pocket16Ch := make(chan Load, 1)
	cbw1pocket17Ch := make(chan Load, 1)
	cbw1pocket18Ch := make(chan Load, 1)
	cbw1pocket19Ch := make(chan Load, 1)
	cbw1pocket20Ch := make(chan Load, 1)
	cbw1pocket21Ch := make(chan Load, 1)
	cbw1pocket22Ch := make(chan Load, 1)
	cbw1pocket23Ch := make(chan Load, 1)
	cbw1pocket24Ch := make(chan Load, 1)
	cbw1pocket25Ch := make(chan Load, 1)
	cbw1pocket26Ch := make(chan Load, 1)
	cbw1pocket27Ch := make(chan Load, 1)
	cbw1pocket28Ch := make(chan Load, 1)
	cbw1pocket29Ch := make(chan Load, 1)
	cbw1pocket30Ch := make(chan Load, 1)
	cbw1pocket31Ch := make(chan Load, 1)
	cbw1pocket32Ch := make(chan Load, 1)

	cbw2pocket1Ch := make(chan Load, 1)
	cbw2pocket2Ch := make(chan Load, 1)
	cbw2pocket3Ch := make(chan Load, 1)
	cbw2pocket4Ch := make(chan Load, 1)
	cbw2pocket5Ch := make(chan Load, 1)
	cbw2pocket6Ch := make(chan Load, 1)
	cbw2pocket7Ch := make(chan Load, 1)
	cbw2pocket8Ch := make(chan Load, 1)
	cbw2pocket9Ch := make(chan Load, 1)
	cbw2pocket10Ch := make(chan Load, 1)
	cbw2pocket11Ch := make(chan Load, 1)
	cbw2pocket12Ch := make(chan Load, 1)
	cbw2pocket13Ch := make(chan Load, 1)
	cbw2pocket14Ch := make(chan Load, 1)
	cbw2pocket15Ch := make(chan Load, 1)
	cbw2pocket16Ch := make(chan Load, 1)
	cbw2pocket17Ch := make(chan Load, 1)
	cbw2pocket18Ch := make(chan Load, 1)
	cbw2pocket19Ch := make(chan Load, 1)
	cbw2pocket20Ch := make(chan Load, 1)
	cbw2pocket21Ch := make(chan Load, 1)
	cbw2pocket22Ch := make(chan Load, 1)
	cbw2pocket23Ch := make(chan Load, 1)
	cbw2pocket24Ch := make(chan Load, 1)
	cbw2pocket25Ch := make(chan Load, 1)
	cbw2pocket26Ch := make(chan Load, 1)
	cbw2pocket27Ch := make(chan Load, 1)
	cbw2pocket28Ch := make(chan Load, 1)
	cbw2pocket29Ch := make(chan Load, 1)
	cbw2pocket30Ch := make(chan Load, 1)
	cbw2pocket31Ch := make(chan Load, 1)
	cbw2pocket32Ch := make(chan Load, 1)

	cbw3pocket1Ch := make(chan Load, 1)
	cbw3pocket2Ch := make(chan Load, 1)
	cbw3pocket3Ch := make(chan Load, 1)
	cbw3pocket4Ch := make(chan Load, 1)
	cbw3pocket5Ch := make(chan Load, 1)
	cbw3pocket6Ch := make(chan Load, 1)
	cbw3pocket7Ch := make(chan Load, 1)
	cbw3pocket8Ch := make(chan Load, 1)
	cbw3pocket9Ch := make(chan Load, 1)
	cbw3pocket10Ch := make(chan Load, 1)
	cbw3pocket11Ch := make(chan Load, 1)
	cbw3pocket12Ch := make(chan Load, 1)
	cbw3pocket13Ch := make(chan Load, 1)
	cbw3pocket14Ch := make(chan Load, 1)
	cbw3pocket15Ch := make(chan Load, 1)
	cbw3pocket16Ch := make(chan Load, 1)
	cbw3pocket17Ch := make(chan Load, 1)
	cbw3pocket18Ch := make(chan Load, 1)
	cbw3pocket19Ch := make(chan Load, 1)
	cbw3pocket20Ch := make(chan Load, 1)
	cbw3pocket21Ch := make(chan Load, 1)
	cbw3pocket22Ch := make(chan Load, 1)
	cbw3pocket23Ch := make(chan Load, 1)
	cbw3pocket24Ch := make(chan Load, 1)
	cbw3pocket25Ch := make(chan Load, 1)
	cbw3pocket26Ch := make(chan Load, 1)
	cbw3pocket27Ch := make(chan Load, 1)
	cbw3pocket28Ch := make(chan Load, 1)
	cbw3pocket29Ch := make(chan Load, 1)
	cbw3pocket30Ch := make(chan Load, 1)
	cbw3pocket31Ch := make(chan Load, 1)
	cbw3pocket32Ch := make(chan Load, 1)
	// --- Connect to Postgres ---
	db, err := sql.Open("postgres", "postgres://admin:password123@postgres:5432/eventlog?sslmode=disable")
	if err != nil {
		log.Fatal("postgres connect:", err)
	}
	defer db.Close()

	// Make sure DB is reachable
	if err := db.Ping(); err != nil {
		log.Fatal("postgres ping:", err)
	}
	// Configure connection pool
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(time.Hour)
	fmt.Println("Connected to Postgres with connection pool")

	// --- Connect to NATS ---
	var nc *nats.Conn
	var natsErr error
	var natsOutageStart *time.Time

	maxRetries := 5
	for attempt := 1; attempt <= maxRetries; attempt++ {
		nc, natsErr = nats.Connect("nats://nats:4222",
			nats.MaxReconnects(-1),
			nats.ReconnectWait(2*time.Second),
			nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
				if natsOutageStart == nil {
					now := time.Now()
					natsOutageStart = &now
					log.Printf("NATS disconnected: %v", err)
				}
			}),
			nats.ReconnectHandler(func(_ *nats.Conn) {
				if natsOutageStart != nil {
					log.Printf("NATS reconnected after %v outage", time.Since(*natsOutageStart))
					natsOutageStart = nil
				}
			}))
		if natsErr == nil {
			fmt.Println("Connected to NATS with automatic reconnection")
			break
		}
		log.Printf("NATS connection attempt %d failed: %v", attempt, natsErr)
		if attempt < maxRetries {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
	}
	if natsErr != nil {
		log.Fatal("Failed to connect to NATS after retries:", natsErr)
	}
	defer nc.Close()

	// --- Subscribe ---
	_, err = nc.Subscribe("eventstream.>", func(m *nats.Msg) {
		var msg Message

		// Decode JSON
		if err := json.Unmarshal(m.Data, &msg); err != nil {
			log.Println("decode error:", err)
			return
		}
		fmt.Println("message read from nats")
		fmt.Printf("%v", msg)

		// send event over go chan to loop 1 subscriber

		// insert into postgres
		_, err := db.ExecContext(
			context.Background(),
			`INSERT INTO general (
		timestamp,
		source_mac,
		source_ip,
		value,
		factor,
		reading,
		measurement,
		metric,
		data_field_index
	    ) VALUES (
		$1, $2, $3, $4, $5, $6, $7, $8, $9
	    )`,
			msg.Timestamp.Unix(),
			"00:00:00:00",
			"0.0.0.0",
			msg.Value,
			msg.Factor,
			msg.Reading,
			msg.Measurement,
			msg.Metric,
			msg.DFI,
		)
		if err != nil {
			log.Println("db insert error:", err)
			return
		}

		// check which cbw it dropped into
		switch msg.Metric {
		case 1:
			log.Println("emitting msg to cbw1pocket1Ch", msg)
			cbw1pocket1Ch <- Load{
				UUID:    uuid.New(),
				CBW:     1,
				Pocket:  1,
				Product: msg.Value,
				Entered: msg.Timestamp,
				Exited:  time.Time{},
				Delta:   0,
			}
		case 2:
			log.Println("emitting msg to cbw2pocket1Ch", msg)
			cbw2pocket1Ch <- Load{
				UUID:    uuid.New(),
				CBW:     2,
				Pocket:  1,
				Product: msg.Value,
				Entered: msg.Timestamp,
				Exited:  time.Time{},
				Delta:   0,
			}
		case 5:
			log.Println("emitting msg to cbw3pocket1Ch", msg)
			cbw3pocket1Ch <- Load{
				UUID:    uuid.New(),
				CBW:     3,
				Pocket:  1,
				Product: msg.Value,
				Entered: msg.Timestamp,
				Exited:  time.Time{},
				Delta:   0,
			}
		}

		fmt.Printf("Inserted event: %s (%s)\n", msg.Label, msg.Timestamp.Format(time.RFC3339))
	})
	if err != nil {
		log.Fatal("subscribe:", err)
	}

	go liveStatusPublisher(nc, cbw1liveCh, 1)
	go liveStatusPublisher(nc, cbw2liveCh, 2)
	go liveStatusPublisher(nc, cbw3liveCh, 3)

	go pocketStatusUpdater(db, cbw1pocket1Ch, cbw1pocket2Ch, "cbw1pocket1")
	go pocketStatusUpdater(db, cbw1pocket2Ch, cbw1pocket3Ch, "cbw1pocket2")
	go pocketStatusUpdater(db, cbw1pocket3Ch, cbw1pocket4Ch, "cbw1pocket3")
	go pocketStatusUpdater(db, cbw1pocket4Ch, cbw1pocket5Ch, "cbw1pocket4")
	go pocketStatusUpdater(db, cbw1pocket5Ch, cbw1pocket6Ch, "cbw1pocket5")
	go pocketStatusUpdater(db, cbw1pocket6Ch, cbw1pocket7Ch, "cbw1pocket6")
	go pocketStatusUpdater(db, cbw1pocket7Ch, cbw1pocket8Ch, "cbw1pocket7")
	go pocketStatusUpdater(db, cbw1pocket8Ch, cbw1pocket9Ch, "cbw1pocket8")
	go pocketStatusUpdater(db, cbw1pocket9Ch, cbw1pocket10Ch, "cbw1pocket9")
	go pocketStatusUpdater(db, cbw1pocket10Ch, cbw1pocket11Ch, "cbw1pocket10")
	go pocketStatusUpdater(db, cbw1pocket11Ch, cbw1pocket12Ch, "cbw1pocket11")
	go pocketStatusUpdater(db, cbw1pocket12Ch, cbw1pocket13Ch, "cbw1pocket12")
	go pocketStatusUpdater(db, cbw1pocket13Ch, cbw1pocket14Ch, "cbw1pocket13")
	go pocketStatusUpdater(db, cbw1pocket14Ch, cbw1pocket15Ch, "cbw1pocket14")
	go pocketStatusUpdater(db, cbw1pocket15Ch, cbw1pocket16Ch, "cbw1pocket15")
	go pocketStatusUpdater(db, cbw1pocket16Ch, cbw1pocket17Ch, "cbw1pocket16")
	go pocketStatusUpdater(db, cbw1pocket17Ch, cbw1pocket18Ch, "cbw1pocket17")
	go pocketStatusUpdater(db, cbw1pocket18Ch, cbw1pocket19Ch, "cbw1pocket18")
	go pocketStatusUpdater(db, cbw1pocket19Ch, cbw1pocket20Ch, "cbw1pocket19")
	go pocketStatusUpdater(db, cbw1pocket20Ch, cbw1pocket21Ch, "cbw1pocket20")
	go pocketStatusUpdater(db, cbw1pocket21Ch, cbw1pocket22Ch, "cbw1pocket21")
	go pocketStatusUpdater(db, cbw1pocket22Ch, cbw1pocket23Ch, "cbw1pocket22")
	go pocketStatusUpdater(db, cbw1pocket23Ch, cbw1pocket24Ch, "cbw1pocket23")
	go pocketStatusUpdater(db, cbw1pocket24Ch, cbw1pocket25Ch, "cbw1pocket24")
	go pocketStatusUpdater(db, cbw1pocket25Ch, cbw1pocket26Ch, "cbw1pocket25")
	go pocketStatusUpdater(db, cbw1pocket26Ch, cbw1pocket27Ch, "cbw1pocket26")
	go pocketStatusUpdater(db, cbw1pocket27Ch, cbw1pocket28Ch, "cbw1pocket27")
	go pocketStatusUpdater(db, cbw1pocket28Ch, cbw1pocket29Ch, "cbw1pocket28")
	go pocketStatusUpdater(db, cbw1pocket29Ch, cbw1pocket30Ch, "cbw1pocket29")
	go pocketStatusUpdater(db, cbw1pocket30Ch, cbw1pocket31Ch, "cbw1pocket30")
	go pocketStatusUpdater(db, cbw1pocket31Ch, cbw1pocket32Ch, "cbw1pocket31")
	go pocketStatusUpdater(db, cbw1pocket32Ch, dead, "cbw1pocket32")

	go pocketStatusUpdater(db, cbw2pocket1Ch, cbw2pocket2Ch, "cbw2pocket1")
	go pocketStatusUpdater(db, cbw2pocket2Ch, cbw2pocket3Ch, "cbw2pocket2")
	go pocketStatusUpdater(db, cbw2pocket3Ch, cbw2pocket4Ch, "cbw2pocket3")
	go pocketStatusUpdater(db, cbw2pocket4Ch, cbw2pocket5Ch, "cbw2pocket4")
	go pocketStatusUpdater(db, cbw2pocket5Ch, cbw2pocket6Ch, "cbw2pocket5")
	go pocketStatusUpdater(db, cbw2pocket6Ch, cbw2pocket7Ch, "cbw2pocket6")
	go pocketStatusUpdater(db, cbw2pocket7Ch, cbw2pocket8Ch, "cbw2pocket7")
	go pocketStatusUpdater(db, cbw2pocket8Ch, cbw2pocket9Ch, "cbw2pocket8")
	go pocketStatusUpdater(db, cbw2pocket9Ch, cbw2pocket10Ch, "cbw2pocket9")
	go pocketStatusUpdater(db, cbw2pocket10Ch, cbw2pocket11Ch, "cbw2pocket10")
	go pocketStatusUpdater(db, cbw2pocket11Ch, cbw2pocket12Ch, "cbw2pocket11")
	go pocketStatusUpdater(db, cbw2pocket12Ch, cbw2pocket13Ch, "cbw2pocket12")
	go pocketStatusUpdater(db, cbw2pocket13Ch, cbw2pocket14Ch, "cbw2pocket13")
	go pocketStatusUpdater(db, cbw2pocket14Ch, cbw2pocket15Ch, "cbw2pocket14")
	go pocketStatusUpdater(db, cbw2pocket15Ch, cbw2pocket16Ch, "cbw2pocket15")
	go pocketStatusUpdater(db, cbw2pocket16Ch, cbw2pocket17Ch, "cbw2pocket16")
	go pocketStatusUpdater(db, cbw2pocket17Ch, cbw2pocket18Ch, "cbw2pocket17")
	go pocketStatusUpdater(db, cbw2pocket18Ch, cbw2pocket19Ch, "cbw2pocket18")
	go pocketStatusUpdater(db, cbw2pocket19Ch, cbw2pocket20Ch, "cbw2pocket19")
	go pocketStatusUpdater(db, cbw2pocket20Ch, cbw2pocket21Ch, "cbw2pocket20")
	go pocketStatusUpdater(db, cbw2pocket21Ch, cbw2pocket22Ch, "cbw2pocket21")
	go pocketStatusUpdater(db, cbw2pocket22Ch, cbw2pocket23Ch, "cbw2pocket22")
	go pocketStatusUpdater(db, cbw2pocket23Ch, cbw2pocket24Ch, "cbw2pocket23")
	go pocketStatusUpdater(db, cbw2pocket24Ch, cbw2pocket25Ch, "cbw2pocket24")
	go pocketStatusUpdater(db, cbw2pocket25Ch, cbw2pocket26Ch, "cbw2pocket25")
	go pocketStatusUpdater(db, cbw2pocket26Ch, cbw2pocket27Ch, "cbw2pocket26")
	go pocketStatusUpdater(db, cbw2pocket27Ch, cbw2pocket28Ch, "cbw2pocket27")
	go pocketStatusUpdater(db, cbw2pocket28Ch, cbw2pocket29Ch, "cbw2pocket28")
	go pocketStatusUpdater(db, cbw2pocket29Ch, cbw2pocket30Ch, "cbw2pocket29")
	go pocketStatusUpdater(db, cbw2pocket30Ch, cbw2pocket31Ch, "cbw2pocket30")
	go pocketStatusUpdater(db, cbw2pocket31Ch, cbw2pocket32Ch, "cbw2pocket31")
	go pocketStatusUpdater(db, cbw2pocket32Ch, dead, "cbw2pocket32")

	go pocketStatusUpdater(db, cbw3pocket1Ch, cbw3pocket2Ch, "cbw3pocket1")
	go pocketStatusUpdater(db, cbw3pocket2Ch, cbw3pocket3Ch, "cbw3pocket2")
	go pocketStatusUpdater(db, cbw3pocket3Ch, cbw3pocket4Ch, "cbw3pocket3")
	go pocketStatusUpdater(db, cbw3pocket4Ch, cbw3pocket5Ch, "cbw3pocket4")
	go pocketStatusUpdater(db, cbw3pocket5Ch, cbw3pocket6Ch, "cbw3pocket5")
	go pocketStatusUpdater(db, cbw3pocket6Ch, cbw3pocket7Ch, "cbw3pocket6")
	go pocketStatusUpdater(db, cbw3pocket7Ch, cbw3pocket8Ch, "cbw3pocket7")
	go pocketStatusUpdater(db, cbw3pocket8Ch, cbw3pocket9Ch, "cbw3pocket8")
	go pocketStatusUpdater(db, cbw3pocket9Ch, cbw3pocket10Ch, "cbw3pocket9")
	go pocketStatusUpdater(db, cbw3pocket10Ch, cbw3pocket11Ch, "cbw3pocket10")
	go pocketStatusUpdater(db, cbw3pocket11Ch, cbw3pocket12Ch, "cbw3pocket11")
	go pocketStatusUpdater(db, cbw3pocket12Ch, cbw3pocket13Ch, "cbw3pocket12")
	go pocketStatusUpdater(db, cbw3pocket13Ch, cbw3pocket14Ch, "cbw3pocket13")
	go pocketStatusUpdater(db, cbw3pocket14Ch, cbw3pocket15Ch, "cbw3pocket14")
	go pocketStatusUpdater(db, cbw3pocket15Ch, cbw3pocket16Ch, "cbw3pocket15")
	go pocketStatusUpdater(db, cbw3pocket16Ch, cbw3pocket17Ch, "cbw3pocket16")
	go pocketStatusUpdater(db, cbw3pocket17Ch, cbw3pocket18Ch, "cbw3pocket17")
	go pocketStatusUpdater(db, cbw3pocket18Ch, cbw3pocket19Ch, "cbw3pocket18")
	go pocketStatusUpdater(db, cbw3pocket19Ch, cbw3pocket20Ch, "cbw3pocket19")
	go pocketStatusUpdater(db, cbw3pocket20Ch, cbw3pocket21Ch, "cbw3pocket20")
	go pocketStatusUpdater(db, cbw3pocket21Ch, cbw3pocket22Ch, "cbw3pocket21")
	go pocketStatusUpdater(db, cbw3pocket22Ch, cbw3pocket23Ch, "cbw3pocket22")
	go pocketStatusUpdater(db, cbw3pocket23Ch, cbw3pocket24Ch, "cbw3pocket23")
	go pocketStatusUpdater(db, cbw3pocket24Ch, cbw3pocket25Ch, "cbw3pocket24")
	go pocketStatusUpdater(db, cbw3pocket25Ch, cbw3pocket26Ch, "cbw3pocket25")
	go pocketStatusUpdater(db, cbw3pocket26Ch, cbw3pocket27Ch, "cbw3pocket26")
	go pocketStatusUpdater(db, cbw3pocket27Ch, cbw3pocket28Ch, "cbw3pocket27")
	go pocketStatusUpdater(db, cbw3pocket28Ch, cbw3pocket29Ch, "cbw3pocket28")
	go pocketStatusUpdater(db, cbw3pocket29Ch, cbw3pocket30Ch, "cbw3pocket29")
	go pocketStatusUpdater(db, cbw3pocket30Ch, cbw3pocket31Ch, "cbw3pocket30")
	go pocketStatusUpdater(db, cbw3pocket31Ch, cbw3pocket32Ch, "cbw3pocket31")
	go pocketStatusUpdater(db, cbw3pocket32Ch, dead, "cbw3pocket32")
	// Keep running forever
	select {}
}
