package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"time"

	"data-generator/internal/generator"

	"github.com/joho/godotenv"
	_ "github.com/microsoft/go-mssqldb"
)

func main() {
	// Load environment variables from .env file
	if err := godotenv.Load(); err != nil {
		log.Printf("No .env file found: %v", err)
	}
	cfg := generator.DefaultConfig()

	// Override via environment variables
	if startStr := os.Getenv("START_TIME"); startStr != "" {
		if t, err := time.Parse(time.RFC3339, startStr); err == nil {
			cfg.Start = t
		} else {
			log.Printf("Invalid START_TIME, using default: %v", err)
		}
	}
	if endStr := os.Getenv("END_TIME"); endStr != "" {
		if t, err := time.Parse(time.RFC3339, endStr); err == nil {
			cfg.End = t
		} else {
			log.Printf("Invalid END_TIME, using default: %v", err)
		}
	}
	if minInt := os.Getenv("MIN_INTERVAL"); minInt != "" {
		if d, err := time.ParseDuration(minInt); err == nil {
			cfg.MinInterval = d
		}
	}
	if maxInt := os.Getenv("MAX_INTERVAL"); maxInt != "" {
		if d, err := time.ParseDuration(maxInt); err == nil {
			cfg.MaxInterval = d
		}
	}
	if seedStr := os.Getenv("SEED"); seedStr != "" {
		var seed int64
		if _, err := fmt.Sscanf(seedStr, "%d", &seed); err == nil {
			cfg.Seed = seed
		}
	}

	rows := cfg.GenerateRows()
	fmt.Printf("Generated %d rows between %s and %s\n", len(rows), cfg.Start.Format(time.RFC3339), cfg.End.Format(time.RFC3339))

	// Print first 5 rows as sample
	for i := 0; i < len(rows) && i < 5; i++ {
		r := rows[i]
		fmt.Printf("  %s machine=%d category=%d\n", r.TimeDate.Format(time.RFC3339), r.Machine, r.Category)
	}

	// If INSERT_TO_DB is set, insert rows into SQL Server
	if os.Getenv("INSERT_TO_DB") == "1" {
		if err := insertRows(rows); err != nil {
			log.Fatal(err)
		}
		fmt.Println("Rows inserted into SQL Server")
	}
}

func insertRows(rows []generator.Row) error {
	dsn := os.Getenv("SUPERTRACK_DB_DSN")
	if dsn == "" {
		return fmt.Errorf("SUPERTRACK_DB_DSN not set")
	}
	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}
	defer db.Close()

	ctx := context.Background()

	// Ensure database exists and table exists
	// We'll assume the database already exists (created by container)
	// Create schema and table if not exists
	_, err = db.ExecContext(ctx, `
		IF NOT EXISTS (SELECT 1 FROM sys.schemas WHERE name = 'Supertrack')
		BEGIN
			EXEC('CREATE SCHEMA Supertrack')
		END
	`)
	if err != nil {
		return fmt.Errorf("failed to create schema: %w", err)
	}

	_, err = db.ExecContext(ctx, `
		IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='tblReports' AND xtype='U')
		CREATE TABLE Supertrack.tblReports (
			TimeDate datetime NOT NULL,
			Category int NOT NULL,
			Machine int NOT NULL
		)
	`)
	if err != nil {
		return fmt.Errorf("failed to create table: %w", err)
	}

	// Insert rows
	for _, row := range rows {
		_, err := db.ExecContext(ctx,
			"INSERT INTO Supertrack.tblReports (TimeDate, Category, Machine) VALUES (@p1, @p2, @p3)",
			row.TimeDate, row.Category, row.Machine,
		)
		if err != nil {
			return fmt.Errorf("failed to insert row: %w", err)
		}
	}
	return nil
}
