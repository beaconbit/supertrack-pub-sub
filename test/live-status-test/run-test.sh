#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

echo "=== Live Status Publishing Test ==="

# Clean up any existing containers
echo "Cleaning up existing containers..."
docker compose -f docker-compose.test.yml down 2>/dev/null || true

# Build subscriber image if needed
echo "Building subscriber image..."
docker compose -f docker-compose.test.yml build sub --quiet

# Start required services: NATS, PostgreSQL, and subscriber
echo "Starting NATS, PostgreSQL, and subscriber..."
docker compose -f docker-compose.test.yml up -d nats postgres sub

echo "Waiting for services to be ready..."
# Wait for PostgreSQL
for i in {1..30}; do
  if docker compose -f docker-compose.test.yml ps postgres | grep -q "(healthy)"; then
    echo "PostgreSQL is healthy."
    break
  fi
  sleep 2
  if [ $i -eq 30 ]; then
    echo "PostgreSQL did not become healthy in time."
    docker compose -f docker-compose.test.yml logs postgres
    exit 1
  fi
done

# Wait for subscriber to start (check logs for connection messages)
echo "Waiting for subscriber to start..."
for i in {1..30}; do
  if docker compose -f docker-compose.test.yml logs sub 2>&1 | grep -q "Connected to NATS"; then
    echo "Subscriber is connected to NATS."
    break
  fi
  sleep 2
  if [ $i -eq 30 ]; then
    echo "Subscriber did not start properly."
    docker compose -f docker-compose.test.yml logs sub
    exit 1
  fi
done

# Give subscriber a bit more time to initialize all goroutines
sleep 3

echo "=== Running live status test program ==="
cd test/live-status-test
./live-status-test

EXIT_CODE=$?

echo "=== Test completed with exit code: $EXIT_CODE ==="

# Clean up
echo "Cleaning up containers..."
cd ../..
docker compose -f docker-compose.test.yml down

exit $EXIT_CODE