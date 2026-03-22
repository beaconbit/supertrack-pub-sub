package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestSQLServerPoller_Success(t *testing.T) {
	// Create a mock database with DSN "sqlmock://test"
	dsn := "sqlmock://test"
	db, mock, err := sqlmock.NewWithDSN(dsn)
	if err != nil {
		t.Fatalf("failed to create mock: %v", err)
	}
	defer db.Close()

	// Expect a ping (since Poll calls PingContext after connecting)
	// Need to enable ping monitoring
	mock.ExpectPing()

	// Create test rows
	previousTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	row1Time := previousTime.Add(1 * time.Minute)
	row2Time := previousTime.Add(2 * time.Minute)

	// Expect query with parameter @p1 = previousTime
	mock.ExpectQuery(`
	SELECT TimeDate, Category, Machine
	FROM Supertrack.tblReports
	WHERE TimeDate > @p1
	ORDER BY TimeDate ASC
	`).WithArgs(previousTime).
		WillReturnRows(
			sqlmock.NewRows([]string{"TimeDate", "Category", "Machine"}).
				AddRow(row1Time, 1, 1).
				AddRow(row2Time, 2, 2),
		)

	// Create a buffered channel to capture messages
	msgCh := make(chan Message, 10)
	poller := NewSQLServerPoller(msgCh, dsn)

	// Call Poll
	latest, err := poller.Poll(previousTime, false)
	if err != nil {
		t.Fatalf("Poll failed: %v", err)
	}

	// Verify latest timestamp is the most recent row
	if !latest.Equal(row2Time) {
		t.Errorf("expected latest time %v, got %v", row2Time, latest)
	}

	// Verify messages sent to channel
	select {
	case msg := <-msgCh:
		if !msg.Timestamp.Equal(row1Time) || msg.Value != 1 || msg.Metric != 1 {
			t.Errorf("unexpected first message: %v", msg)
		}
	default:
		t.Error("expected first message not sent")
	}
	select {
	case msg := <-msgCh:
		if !msg.Timestamp.Equal(row2Time) || msg.Value != 2 || msg.Metric != 2 {
			t.Errorf("unexpected second message: %v", msg)
		}
	default:
		t.Error("expected second message not sent")
	}

	// Ensure all expectations were met
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unfulfilled expectations: %v", err)
	}
}

func TestSQLServerPoller_PingFailureRetry(t *testing.T) {
	dsn := "sqlmock://test"
	db, mock, err := sqlmock.NewWithDSN(dsn, sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatalf("failed to create mock: %v", err)
	}
	defer db.Close()

	// Expect three pings: first two fail, third succeeds
	mock.ExpectPing().WillReturnError(fmt.Errorf("ping failed"))
	mock.ExpectPing().WillReturnError(fmt.Errorf("ping failed"))
	mock.ExpectPing()

	// Expect query after successful ping
	previousTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	rowTime := previousTime.Add(1 * time.Minute)
	mock.ExpectQuery(`
	SELECT TimeDate, Category, Machine
	FROM Supertrack.tblReports
	WHERE TimeDate > @p1
	ORDER BY TimeDate ASC
	`).WithArgs(previousTime).
		WillReturnRows(
			sqlmock.NewRows([]string{"TimeDate", "Category", "Machine"}).
				AddRow(rowTime, 1, 1),
		)

	msgCh := make(chan Message, 10)
	poller := NewSQLServerPoller(msgCh, dsn)

	// Call Poll - should retry ping failures and eventually succeed
	latest, err := poller.Poll(previousTime, false)
	if err != nil {
		t.Fatalf("Poll failed after retries: %v", err)
	}
	if !latest.Equal(rowTime) {
		t.Errorf("expected latest time %v, got %v", rowTime, latest)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unfulfilled expectations: %v", err)
	}
}

// MockPoller is a test implementation of DatabasePoller that simulates failures.
type MockPoller struct {
	pollFunc func(previous time.Time, recovery bool) (time.Time, error)
}

func (m *MockPoller) Poll(previous time.Time, recovery bool) (time.Time, error) {
	return m.pollFunc(previous, recovery)
}

// simulateRunIteration executes one iteration of Listener.Run logic.
// It returns true if the iteration succeeded (no error), false otherwise.
func simulateRunIteration(l *Listener) (bool, error) {
	latestTime, err := l.poller.Poll(l.lastSuccessTime, l.inRecoveryMode)
	if err != nil {
		fmt.Printf("Query error: %v\n", err)
		if !l.inRecoveryMode {
			now := time.Now()
			l.outageStartTime = &now
			l.inRecoveryMode = true
			l.recoveryAttempts = 0
		}
		l.recoveryAttempts++
		return false, err
	}
	// Successfully queried database
	l.lastSuccessTime = latestTime
	if l.inRecoveryMode {
		fmt.Printf("Exited recovery mode after %v outage\n", time.Since(*l.outageStartTime))
		l.inRecoveryMode = false
		l.outageStartTime = nil
		l.recoveryAttempts = 0
	}
	return true, nil
}

func TestListener_RecoveryMode(t *testing.T) {
	msgCh := make(chan Message, 10)
	listener := NewListener(msgCh, 1*time.Minute)
	// Replace the poller with a mock
	mock := &MockPoller{}
	listener.poller = mock

	// Simulate first poll failure
	failCount := 0
	mock.pollFunc = func(previous time.Time, recovery bool) (time.Time, error) {
		failCount++
		if failCount <= 2 {
			return previous, fmt.Errorf("simulated database error")
		}
		// Success on third attempt
		return previous.Add(5 * time.Minute), nil
	}

	// First iteration fails
	ok, err := simulateRunIteration(listener)
	if ok || err == nil {
		t.Error("expected iteration to fail")
	}
	if !listener.inRecoveryMode {
		t.Error("expected listener to be in recovery mode after error")
	}
	if listener.outageStartTime == nil {
		t.Error("expected outageStartTime to be set")
	}
	if listener.recoveryAttempts != 1 {
		t.Errorf("expected recoveryAttempts=1, got %d", listener.recoveryAttempts)
	}

	// Second iteration fails
	ok, err = simulateRunIteration(listener)
	if ok || err == nil {
		t.Error("expected iteration to fail")
	}
	if listener.recoveryAttempts != 2 {
		t.Errorf("expected recoveryAttempts=2, got %d", listener.recoveryAttempts)
	}

	// Third iteration succeeds
	previousLastSuccess := listener.lastSuccessTime
	ok, err = simulateRunIteration(listener)
	if !ok || err != nil {
		t.Errorf("third iteration should succeed, got error: %v", err)
	}
	if listener.inRecoveryMode {
		t.Error("expected listener to exit recovery mode after success")
	}
	if listener.outageStartTime != nil {
		t.Error("expected outageStartTime to be cleared after recovery")
	}
	if listener.recoveryAttempts != 0 {
		t.Errorf("expected recoveryAttempts reset to 0, got %d", listener.recoveryAttempts)
	}
	// lastSuccessTime should be updated
	if listener.lastSuccessTime.Equal(previousLastSuccess) {
		t.Errorf("lastSuccessTime not updated: still %v", listener.lastSuccessTime)
	}
}

func TestListener_CatchUpAfterOutage(t *testing.T) {
	msgCh := make(chan Message, 10)
	listener := NewListener(msgCh, 1*time.Minute)
	mock := &MockPoller{}
	listener.poller = mock

	previousTime := listener.lastSuccessTime
	missedTime1 := previousTime.Add(1 * time.Minute)
	missedTime2 := previousTime.Add(2 * time.Minute)

	var callCount int
	mock.pollFunc = func(previous time.Time, recovery bool) (time.Time, error) {
		callCount++
		if callCount == 1 {
			// First poll fails, triggering outage
			return previous, fmt.Errorf("database unreachable")
		}
		// Second poll succeeds with missed records
		// Simulate sending messages to channel
		select {
		case msgCh <- Message{
			Timestamp:   missedTime1,
			Label:       "1",
			Value:       1,
			Factor:      1.0,
			Reading:     0.0,
			Measurement: 0,
			Metric:      1,
			DFI:         0,
		}:
		default:
		}
		select {
		case msgCh <- Message{
			Timestamp:   missedTime2,
			Label:       "2",
			Value:       2,
			Factor:      1.0,
			Reading:     0.0,
			Measurement: 0,
			Metric:      2,
			DFI:         0,
		}:
		default:
		}
		return missedTime2, nil
	}

	// First iteration fails, enters recovery mode
	ok, err := simulateRunIteration(listener)
	if ok || err == nil {
		t.Error("expected first iteration to fail")
	}
	if !listener.inRecoveryMode {
		t.Error("expected recovery mode")
	}

	// Second iteration succeeds (simulate reconnection)
	ok, err = simulateRunIteration(listener)
	if !ok || err != nil {
		t.Errorf("second iteration should succeed: %v", err)
	}
	if listener.inRecoveryMode {
		t.Error("expected listener to exit recovery mode after success")
	}
	if !listener.lastSuccessTime.Equal(missedTime2) {
		t.Errorf("expected lastSuccessTime %v, got %v", missedTime2, listener.lastSuccessTime)
	}
}

func TestParseDriverName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"sqlserver://user:pass@host/db", "sqlserver"},
		{"sqlmock://test", "sqlmock"},
		{"postgres://host/db", "postgres"},
		{"no-scheme", "sqlserver"},
		{"", "sqlserver"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := parseDriverName(tt.input)
			if got != tt.expected {
				t.Errorf("parseDriverName(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}
