package generator

import (
	"math/rand"
	"sort"
	"time"
)

// Row matches the Supertrack.tblReports schema used in the publisher.
type Row struct {
	TimeDate time.Time
	Category int
	Machine  int
}

// Config holds parameters for data generation.
type Config struct {
	Start       time.Time
	End         time.Time
	MinInterval time.Duration // minimum time between rows for a given machine
	MaxInterval time.Duration // maximum time between rows for a given machine
	Machines    []int         // list of machine IDs (e.g., 1, 2, 5)
	CategoryMin int
	CategoryMax int
	Seed        int64 // random seed, 0 for random
}

// DefaultConfig returns a reasonable default configuration.
func DefaultConfig() Config {
	now := time.Now()
	return Config{
		Start:       now.Add(-7 * 24 * time.Hour), // one week ago
		End:         now,
		MinInterval: 2 * time.Minute,
		MaxInterval: 4 * time.Hour,
		Machines:    []int{1, 2, 5},
		CategoryMin: 1,
		CategoryMax: 100,
		Seed:        0,
	}
}

// GenerateRows produces a slice of rows sorted by TimeDate ascending.
func (c *Config) GenerateRows() []Row {
	if c.Seed == 0 {
		c.Seed = time.Now().UnixNano()
	}
	rng := rand.New(rand.NewSource(c.Seed))

	rows := make([]Row, 0)
	for _, machine := range c.Machines {
		t := c.Start
		for t.Before(c.End) {
			// pick a random category
			category := c.CategoryMin + rng.Intn(c.CategoryMax-c.CategoryMin+1)
			rows = append(rows, Row{
				TimeDate: t,
				Category: category,
				Machine:  machine,
			})
			// advance by a random interval
			interval := c.MinInterval + time.Duration(rng.Int63n(int64(c.MaxInterval-c.MinInterval)))
			t = t.Add(interval)
		}
	}

	// sort by time (machines are interleaved)
	sort.Slice(rows, func(i, j int) bool {
		return rows[i].TimeDate.Before(rows[j].TimeDate)
	})
	return rows
}
