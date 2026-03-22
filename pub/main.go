package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/microsoft/go-mssqldb"
	"github.com/nats-io/nats.go"
)

func getConnectionString() string {
	if dsn := os.Getenv("SUPERTRACK_DB_DSN"); dsn != "" {
		return dsn
	}
	return "sqlserver://SUP:1234@10.8.4.220:1433?database=SUPDB"
}

func getPollInterval() time.Duration {
	if intervalStr := os.Getenv("POLL_INTERVAL"); intervalStr != "" {
		if d, err := time.ParseDuration(intervalStr); err == nil {
			return d
		}
		// Try parsing as integer seconds
		if sec, err := strconv.Atoi(intervalStr); err == nil {
			return time.Duration(sec) * time.Second
		}
	}
	return 1 * time.Minute
}

func getNATSURL() string {
	if url := os.Getenv("NATS_URL"); url != "" {
		return url
	}
	return "nats://localhost:4222"
}

func getInitialMostRecent() time.Time {
	if tstr := os.Getenv("INITIAL_MOST_RECENT"); tstr != "" {
		if t, err := time.Parse(time.RFC3339, tstr); err == nil {
			return t
		}
	}
	return time.Now()
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Message is what gets sent back to the main goroutine.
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

// Listener periodically polls an HTTP endpoint and
// sends a message to msgCh if some condition is met.
type Listener struct {
	msgCh            chan<- Message // send-only channel to main program
	poller           DatabasePoller // database poller implementation
	activeInterface  string
	interval         time.Duration // poll interval
	errorCount       int
	lastSuccessTime  time.Time  // last successful query time
	outageStartTime  *time.Time // when current outage started (nil if no outage)
	recoveryAttempts int        // number of recovery attempts
	inRecoveryMode   bool       // true if in recovery mode
}

type Row struct {
	TimeDate time.Time
	Category int
	Machine  int
}

// DatabasePoller defines the interface for polling database for new records.
type DatabasePoller interface {
	Poll(previous time.Time, recovery bool) (latest time.Time, err error)
}

func parseDriverName(connectionString string) string {
	if idx := strings.Index(connectionString, "://"); idx != -1 {
		return connectionString[:idx]
	}
	return "sqlserver"
}

// SQLServerPoller implements DatabasePoller for SQL Server.
type SQLServerPoller struct {
	msgCh            chan<- Message
	connectionString string
}

// NewSQLServerPoller creates a new SQLServerPoller.
func NewSQLServerPoller(msgCh chan<- Message, connectionString string) *SQLServerPoller {
	return &SQLServerPoller{msgCh: msgCh, connectionString: connectionString}
}

// Poll queries the SQL Server database for records newer than previous.
func (p *SQLServerPoller) Poll(previous time.Time, recovery bool) (time.Time, error) {
	connectionString := p.connectionString

	// Try to connect with retry
	var db *sql.DB
	var err error
	maxRetries := 3

	for attempt := 1; attempt <= maxRetries; attempt++ {
		db, err = sql.Open(parseDriverName(connectionString), connectionString)
		if err != nil {
			log.Printf("SQL Server connection attempt %d failed: %v", attempt, err)
			if attempt < maxRetries {
				time.Sleep(time.Duration(attempt) * time.Second)
				continue
			}
			return previous, fmt.Errorf("failed to connect to SQL Server after %d attempts: %v", maxRetries, err)
		}

		// Test connection
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = db.PingContext(ctx)
		cancel()

		if err != nil {
			db.Close()
			log.Printf("SQL Server ping attempt %d failed: %v", attempt, err)
			if attempt < maxRetries {
				time.Sleep(time.Duration(attempt) * time.Second)
				continue
			}
			return previous, fmt.Errorf("failed to ping SQL Server after %d attempts: %v", maxRetries, err)
		}
		break
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	rows, err := db.QueryContext(ctx, `
	SELECT TimeDate, Category, Machine
	FROM Supertrack.tblReports
	WHERE TimeDate > @p1
	ORDER BY TimeDate ASC
	`,
		previous,
	)
	if err != nil {
		return previous, fmt.Errorf("query failed: %v", err)
	}
	defer rows.Close()

	latest := previous // in case no rows are returned
	count := 0
	for rows.Next() {
		count++
		var r Row
		if err := rows.Scan(&r.TimeDate, &r.Category, &r.Machine); err != nil {
			log.Printf("Row scan error: %v", err)
			continue // Skip malformed row but continue processing others
		}
		latest = r.TimeDate
		if recovery { // Recovery mode detection
			fmt.Printf("[Recovery] Processing missed record: %v\n", r)
		}
		select {
		case p.msgCh <- Message{
			Timestamp:   r.TimeDate,
			Label:       fmt.Sprintf("%d", r.Machine),
			Value:       r.Category,
			Factor:      1.0,
			Reading:     0.0,
			Measurement: 0,
			Metric:      r.Machine,
			DFI:         0,
		}:
			// Message sent successfully
		default:
			log.Printf("Warning: message channel full, dropping record: %v", r)
		}
	}

	if count > 0 {
		fmt.Printf("Processed %d records, latest time: %v\n", count, latest)
		// Recovery logging handled by Listener
	}

	return latest, nil
}

// NewListener constructs a Listener.
// msgCh: channel to send messages on
// ipAddress: address to poll (e.g. "http://192.168.1.50/status")
// label: identifying label for this listener
func NewListener(
	msgCh chan<- Message,
	interval time.Duration) *Listener {
	return &Listener{
		msgCh:            msgCh,
		poller:           NewSQLServerPoller(msgCh, getConnectionString()),
		interval:         interval,
		errorCount:       0,
		lastSuccessTime:  getInitialMostRecent(),
		outageStartTime:  nil,
		recoveryAttempts: 0,
		inRecoveryMode:   false,
	}
}

// Run starts the polling loop.
// Call this in a goroutine:  go listener.Run()
// All the logic for handling strange count behaviour from the iot device, and starting from 0 regardless of the current count from last session
func (l *Listener) Run() {
	for {
		latestTime, err := l.QueryDatabase(l.lastSuccessTime)
		if err != nil {
			fmt.Printf("Query error: %v\n", err)
			if !l.inRecoveryMode {
				now := time.Now()
				l.outageStartTime = &now
				l.inRecoveryMode = true
				l.recoveryAttempts = 0
				fmt.Printf("Entering recovery mode at %v\n", now)
			}
			l.recoveryAttempts++

			// Exponential backoff in recovery mode
			backoff := time.Duration(minInt(l.recoveryAttempts, 10)) * l.interval
			if backoff > 5*time.Minute {
				backoff = 5 * time.Minute
			}
			fmt.Printf("Recovery attempt %d, sleeping %v before retry\n", l.recoveryAttempts, backoff)
			time.Sleep(backoff)
			continue
		}

		// Successfully queried database
		l.lastSuccessTime = latestTime
		if l.inRecoveryMode {
			fmt.Printf("Exited recovery mode after %v outage\n", time.Since(*l.outageStartTime))
			l.inRecoveryMode = false
			l.outageStartTime = nil
			l.recoveryAttempts = 0
		}

		time.Sleep(l.interval)
	}
}

func (l *Listener) QueryDatabase(previous time.Time) (time.Time, error) {
	latest, err := l.poller.Poll(previous, l.inRecoveryMode)
	if err != nil {
		return previous, err
	}
	// Log recovery outage if applicable
	if l.inRecoveryMode && l.outageStartTime != nil {
		fmt.Printf("Recovered records from %v outage\n", time.Since(*l.outageStartTime))
	}
	return latest, nil
}

func main() {
	msgCh := make(chan Message, 6)
	//username := "SUP"
	//password := "1234"

	interval := getPollInterval()
	listener := NewListener(msgCh, interval)
	fmt.Printf("listeners created")

	go listener.Run()

	fmt.Printf("listeners started")

	// graceful shutdown on SIGINT/SIGTERM
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		var nc *nats.Conn
		var natsErr error
		var natsOutageStart *time.Time

		// Function to connect to NATS with retry
		connectNATS := func() error {
			maxRetries := 5
			for attempt := 1; attempt <= maxRetries; attempt++ {
				nc, natsErr = nats.Connect(getNATSURL(),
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
					log.Println("Connected to NATS")
					return nil
				}
				log.Printf("NATS connection attempt %d failed: %v", attempt, natsErr)
				if attempt < maxRetries {
					time.Sleep(time.Duration(attempt) * time.Second)
				}
			}
			return fmt.Errorf("failed to connect to NATS after retries: %v", natsErr)
		}

		// Initial connection
		if err := connectNATS(); err != nil {
			log.Printf("Initial NATS connection failed: %v", err)
			// Keep trying in background
			go func() {
				for {
					time.Sleep(10 * time.Second)
					if err := connectNATS(); err == nil {
						break
					}
				}
			}()
		}

		// Buffer for messages when NATS is disconnected
		messageBuffer := make([]Message, 0, 100)

		for {
			select {
			case msg := <-msgCh:
				// Add to buffer if NATS is not connected
				if nc == nil || !nc.IsConnected() {
					if len(messageBuffer) < cap(messageBuffer) {
						messageBuffer = append(messageBuffer, msg)
						if len(messageBuffer) == 1 {
							log.Printf("NATS not connected, buffering message (buffer size: %d)", len(messageBuffer))
						}
					} else {
						log.Printf("NATS buffer full, dropping message: %v", msg)
					}
					continue
				}

				// Try to send any buffered messages first
				if len(messageBuffer) > 0 {
					log.Printf("NATS reconnected, sending %d buffered messages", len(messageBuffer))
					for i, bufferedMsg := range messageBuffer {
						subject := fmt.Sprintf("eventstream.%s", bufferedMsg.Label)
						data, _ := json.Marshal(bufferedMsg)
						if err := nc.Publish(subject, data); err != nil {
							log.Printf("Failed to send buffered message %d: %v", i, err)
							// Keep remaining messages in buffer
							messageBuffer = messageBuffer[i:]
							break
						}
					}
					// Clear buffer if all sent successfully
					messageBuffer = messageBuffer[:0]
				}

				// Send current message
				subject := fmt.Sprintf("eventstream.%s", msg.Label)
				data, _ := json.Marshal(msg)
				if err := nc.Publish(subject, data); err != nil {
					log.Printf("Failed to publish message to NATS: %v", err)
					// Add to buffer for retry
					if len(messageBuffer) < cap(messageBuffer) {
						messageBuffer = append(messageBuffer, msg)
					}
				}
			}
		}
	}()

	<-sigs
	fmt.Println("shutting down...")
	fmt.Println("done")
}
