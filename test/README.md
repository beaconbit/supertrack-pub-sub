# Integration Testing Suite

This directory contains tools for integration testing the pub‑sub IIoT pipeline with a mock SUPDB SQL‑Server instance.

## Overview

The test suite:
- Spins up a real SQL‑Server container pre‑populated with synthetic `Supertrack.tblReports` rows.
- Starts the full stack (NATS, PostgreSQL, Grafana, subscriber, publisher) with configurable parameters.
- Verifies that events flow from SQL‑Server → publisher → NATS → subscriber → PostgreSQL.

## Components

### 1. Data Generator (`data-generator/`)

A Go library and CLI that produces realistic `tblReports` rows with tunable:
- Time span (`START_TIME`, `END_TIME`)
- Minimum and maximum intervals between rows for a given machine (`MIN_INTERVAL`, `MAX_INTERVAL`)
- Machine IDs (default: 1,2,5)
- Category (product) value range
- Random seed for reproducibility

The generator can insert rows directly into a SQL‑Server database (set `INSERT_TO_DB=1`).

### 2. SQL‑Server Initialization (`test/scripts/sqlserver-init.sql`)

Creates the `SUPDB` database, login `SUP` (password `1234`), schema `Supertrack`, and table `tblReports`. This script runs automatically when the SQL‑Server container starts for the first time (via `docker‑entrypoint‑initdb.d`).

### 3. Docker‑Compose Test Stack (`docker‑compose.test.yml`)

Extends the production `docker‑compose.yml` with:

- `sqlserver‑test`: Microsoft SQL‑Server 2022 with init script.
- `sqlserver‑init`: One‑off service that ensures the database and login are created (runs after SQL‑Server is healthy).
- `data‑generator`: Populates `tblReports` with generated data.
- `pub`: Publisher with environment‑variable configuration (DSN, poll interval, NATS URL, initial most‑recent timestamp).
- `sub`, `nats`, `postgres`, `grafana`, `adminer`: same as production.

Port mappings are shifted to avoid conflicts with a running production stack:

- SQL‑Server: host `1434` → container `1433`
- PostgreSQL: host `5433` → container `5432`
- NATS: host `4223` → container `4222` (client), `8223` → `8222` (monitoring)

### 4. Integration Test Script (`scripts/test‑integration.sh`)

A bash script that orchestrates the entire test run with command‑line arguments:

```bash
./scripts/test-integration.sh \
  --start-time "2025-01-01T00:00:00Z" \
  --end-time "2025-01-08T00:00:00Z" \
  --min-interval 2m \
  --max-interval 4h \
  --seed 42
```

The script:
1. Builds the required Docker images.
2. Starts infrastructure (SQL‑Server, NATS, PostgreSQL, subscriber).
3. Initializes SQL‑Server (creates database, login, table).
4. Populates `tblReports` with generated data.
5. Starts the publisher with a short poll interval (5 s) and an `INITIAL_MOST_RECENT` timestamp just before the data start.
6. Waits for the pipeline to process rows.
7. Queries PostgreSQL to verify that events appear in the `general` table and pocket tables.
8. Stops all services and cleans up.

### 5. Makefile Targets

- `make integration‑test` – runs the test with default parameters (one week of data).
- `make integration‑test‑custom` – runs with environment variables `START_TIME`, `END_TIME`, etc.
- `make load‑test` – runs a month‑long load test (31 days) with the same interval settings.
- `make clean‑test` – stops the test stack and removes volumes.

## Running a Test

### Prerequisites

- Docker and Docker Compose (v2 recommended)
- GNU `date` (for timestamp manipulation)

### Quick Start

```bash
cd /root/supertrack-pub-sub
make integration-test
```

### Customising the Test

Set environment variables or pass arguments to the script:

```bash
export START_TIME="2025-01-01T00:00:00Z"
export END_TIME="2025-01-02T00:00:00Z"
export MIN_INTERVAL="2m"
export MAX_INTERVAL="4h"
export SEED=12345

make integration-test-custom
```

Or use the script directly:

```bash
./scripts/test-integration.sh \
  --start-time "2025-01-01T00:00:00Z" \
  --end-time "2025-01-01T12:00:00Z" \
  --min-interval 5m \
  --max-interval 1h \
  --seed 999
```

## How It Works

1. **SQL‑Server container** starts and runs the init script (creates `SUPDB`, login `SUP`, table).
2. **Data‑generator container** connects to SQL‑Server and inserts rows with timestamps spread uniformly over the specified interval, respecting the minimum/maximum gap per machine.
3. **Publisher** polls SQL‑Server every `POLL_INTERVAL` (default 5 s in tests) and publishes each new row as a NATS message on subject `eventstream.<machine>`.
4. **Subscriber** listens to `eventstream.>`, stores the raw event in the `general` table, and routes each load through a chain of 32 pockets per CBW, recording entry/exit times.
5. The test queries PostgreSQL to confirm that rows appear in the `general` table and that pocket tables receive data.

## Validation Details

The integration test script now performs comprehensive validation:

- **Row count matching**: After inserting synthetic data into SQL Server, the script queries the total number of rows and waits for the same count to appear in PostgreSQL’s `general` table.
- **Retry logic**: Instead of a fixed sleep, the script polls the `general` table every 5 s (up to 60 s) until the expected row count is reached or a timeout occurs.
- **Pocket table verification**: For each CBW (1,2,3) the script checks that at least the first pocket table (`cbwNpocket1`) contains rows, confirming that the subscriber’s routing logic is working.

If the row counts do not match within the timeout, the test fails and logs from the publisher and subscriber are printed.

## Troubleshooting

- **SQL‑Server login fails**: Ensure the init script ran (check container logs). The `sqlserver‑init` service will re‑run the script.
- **No rows appear in PostgreSQL**: Check publisher logs for “returned row count”. If zero, verify that `INITIAL_MOST_RECENT` is earlier than the first row’s timestamp and that the rows are indeed present in `tblReports`.
- **Port conflicts**: The test stack uses host ports 1434, 5433, 4223, 8223. Stop any other containers using those ports.

## Extending

- **Add new machine IDs**: Modify `internal/generator/generator.go` `DefaultConfig().Machines`.
- **Change data distribution**: Adjust the generation algorithm in `internal/generator/generator.go`.
- **Add more validation steps**: Extend `scripts/test‑integration.sh` with additional PostgreSQL queries or NATS subscriptions.

## CI/CD Integration

A GitHub Actions workflow (`.github/workflows/integration-test.yml`) is included that runs the integration test on every push to the `main` branch and on pull requests.

The workflow:
1. Checks out the code.
2. Sets up Docker Compose using the official `docker/compose-action`.
3. Runs `make integration-test` (which invokes `scripts/test-integration.sh` with default parameters).
4. Cleans up test containers even if the test fails.

To customize the CI test (e.g., use a different time span), set environment variables in the workflow file or add a separate job with custom parameters.