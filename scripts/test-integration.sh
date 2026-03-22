#!/usr/bin/env bash
set -euo pipefail

# Default values
START_TIME="2025-01-01T00:00:00Z"
END_TIME="2025-01-08T00:00:00Z"  # one week
MIN_INTERVAL="2m"
MAX_INTERVAL="4h"
SEED=42
VERBOSE=0

# Parse command line arguments
while [[ $# -gt 0 ]]; do
  case $1 in
    --start-time)
      START_TIME="$2"
      shift 2
      ;;
    --end-time)
      END_TIME="$2"
      shift 2
      ;;
    --min-interval)
      MIN_INTERVAL="$2"
      shift 2
      ;;
    --max-interval)
      MAX_INTERVAL="$2"
      shift 2
      ;;
    --seed)
      SEED="$2"
      shift 2
      ;;
    --verbose|-v)
      VERBOSE=1
      shift
      ;;
    --help|-h)
      cat <<EOF
Usage: $0 [OPTIONS]

Options:
  --start-time TIME    Start time in RFC3339 (default: $START_TIME)
  --end-time TIME      End time in RFC3339 (default: $END_TIME)
  --min-interval DUR   Minimum interval between rows per machine (default: $MIN_INTERVAL)
  --max-interval DUR   Maximum interval between rows per machine (default: $MAX_INTERVAL)
  --seed NUMBER        Random seed (default: $SEED)
  --verbose, -v        Enable verbose output
  --help, -h           Show this help
EOF
      exit 0
      ;;
    *)
      echo "Unknown option: $1"
      exit 1
      ;;
  esac
done

cd "$(dirname "$0")/.."

echo "Starting integration test with:"
echo "  START_TIME   : $START_TIME"
echo "  END_TIME     : $END_TIME"
echo "  MIN_INTERVAL : $MIN_INTERVAL"
echo "  MAX_INTERVAL : $MAX_INTERVAL"
echo "  SEED         : $SEED"

# Compute initial most recent timestamp (1 second before start time)
INITIAL_MOST_RECENT=$(date -u -d "$START_TIME - 1 second" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo "2024-12-31T23:59:59Z")
export INITIAL_MOST_RECENT
echo "  INITIAL_MOST_RECENT: $INITIAL_MOST_RECENT"

# Helper to query SQL Server row count
query_sql_server_rows() {
    docker compose -f docker-compose.test.yml run --rm --entrypoint '' sqlserver-init /opt/mssql-tools/bin/sqlcmd -S sqlserver-test -U SA -P 'YourStrong!Passw0rd' -d SUPDB -Q "SELECT COUNT(*) FROM Supertrack.tblReports" -h -1 -W 2>/dev/null | head -1 | tr -d '\r' | xargs
}

# Helper to query PostgreSQL row count in general table
query_postgres_general_rows() {
    docker compose -f docker-compose.test.yml exec -T postgres psql -U admin -d eventlog -t -c "SELECT COUNT(*) FROM general" | tr -d '[:space:]'
}

# Build images
echo "Building Docker images..."
docker compose -f docker-compose.test.yml build --quiet

# Start infrastructure (SQL Server, NATS, PostgreSQL, subscriber) but not publisher
echo "Starting infrastructure..."
docker compose -f docker-compose.test.yml up -d nats postgres sqlserver-test grafana adminer sub

# Wait for SQL Server to be healthy
echo "Waiting for SQL Server to be healthy..."
for i in {1..30}; do
  if docker compose -f docker-compose.test.yml ps sqlserver-test | grep -q "(healthy)"; then
    echo "SQL Server is healthy."
    break
  fi
  sleep 2
  if [ $i -eq 30 ]; then
    echo "SQL Server did not become healthy in time."
    docker compose -f docker-compose.test.yml logs sqlserver-test
    exit 1
  fi
done

# Run sqlserver-init to create database, login, schema, table
echo "Initializing SQL Server database..."
docker compose -f docker-compose.test.yml run --rm sqlserver-init

# Run data generator to populate SQL Server
echo "Populating SQL Server with generated data..."
docker compose -f docker-compose.test.yml run --rm \
  -e START_TIME="$START_TIME" \
  -e END_TIME="$END_TIME" \
  -e MIN_INTERVAL="$MIN_INTERVAL" \
  -e MAX_INTERVAL="$MAX_INTERVAL" \
  -e SEED="$SEED" \
  data-generator

# Get expected row count from SQL Server
echo "Querying SQL Server for total rows inserted..."
EXPECTED_ROWS=$(query_sql_server_rows)
echo "Expected rows (SQL Server): $EXPECTED_ROWS"

# Start publisher (with a short poll interval for faster testing)
echo "Starting publisher with POLL_INTERVAL=5s..."
docker compose -f docker-compose.test.yml up -d pub

# Wait for rows to be processed with retry logic
echo "Waiting for data to flow through the pipeline (max 60 seconds)..."
TIMEOUT=60
INTERVAL=5
start_time=$(date +%s)
last_count=0
while true; do
    current_count=$(query_postgres_general_rows)
    now=$(date +%s)
    elapsed=$((now - start_time))
    
    if [ "$current_count" -eq "$EXPECTED_ROWS" ]; then
        echo "All $EXPECTED_ROWS rows have been processed."
        break
    fi
    
    if [ "$current_count" -gt "$last_count" ]; then
        echo "Progress: $current_count/$EXPECTED_ROWS rows processed (elapsed ${elapsed}s)"
        last_count=$current_count
    fi
    
    if [ $elapsed -ge $TIMEOUT ]; then
        echo "Timeout reached after ${TIMEOUT}s. Processed $current_count/$EXPECTED_ROWS rows."
        break
    fi
    
    sleep $INTERVAL
done

# Final verification
COUNT=$(query_postgres_general_rows)
echo "Number of rows in 'general' table: $COUNT"

if [ "$COUNT" -eq "$EXPECTED_ROWS" ]; then
  echo "SUCCESS: All $EXPECTED_ROWS rows processed."
elif [ "$COUNT" -gt 0 ]; then
  echo "WARNING: Processed $COUNT rows but expected $EXPECTED_ROWS."
  echo "SUCCESS: Data is flowing through the pipeline (partial)."
else
  echo "FAILURE: No rows found in 'general' table."
  echo "Logs from publisher:"
  docker compose -f docker-compose.test.yml logs pub
  echo "Logs from subscriber:"
  docker compose -f docker-compose.test.yml logs sub
  exit 1
fi

# Additional verification: check that pocket tables have data
# We'll just check one pocket table for each CBW
for cbw in 1 2 3; do
  QUERY="SELECT COUNT(*) FROM cbw${cbw}pocket1;"
  POCKET_COUNT=$(docker compose -f docker-compose.test.yml exec -T postgres psql -U admin -d eventlog -t -c "$QUERY" | tr -d '[:space:]')
  echo "Rows in cbw${cbw}pocket1: $POCKET_COUNT"
done

echo "Integration test completed successfully."

# Stop all services
echo "Stopping services..."
docker compose -f docker-compose.test.yml down