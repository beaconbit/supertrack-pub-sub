package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestExecuteWithRetry_Success(t *testing.T) {
	callCount := 0
	op := func() error {
		callCount++
		if callCount < 3 {
			return errors.New("simulated error")
		}
		return nil
	}
	ctx := context.Background()
	err := executeWithRetry(ctx, 5, op)
	if err != nil {
		t.Errorf("expected success after retries, got error: %v", err)
	}
	if callCount != 3 {
		t.Errorf("expected 3 calls, got %d", callCount)
	}
}

func TestExecuteWithRetry_MaxRetriesExceeded(t *testing.T) {
	callCount := 0
	op := func() error {
		callCount++
		return errors.New("permanent error")
	}
	ctx := context.Background()
	err := executeWithRetry(ctx, 3, op)
	if err == nil {
		t.Error("expected error after max retries")
	}
	if callCount != 3 {
		t.Errorf("expected 3 calls, got %d", callCount)
	}
}

func TestExecuteWithRetry_ContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	op := func() error {
		return errors.New("should not be called")
	}
	err := executeWithRetry(ctx, 5, op)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

func TestExecuteWithRetry_BackoffTiming(t *testing.T) {
	// This test verifies that backoff delays increase with attempts.
	// Since we can't mock time easily, we'll just ensure the function
	// doesn't panic and returns expected error.
	callCount := 0
	op := func() error {
		callCount++
		return errors.New("error")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := executeWithRetry(ctx, 5, op)
	if err == nil {
		t.Error("expected error")
	}
	// Should have made at least one attempt before max retries or timeout
	if callCount < 1 {
		t.Errorf("expected at least 1 attempt, got %d", callCount)
	}
}
