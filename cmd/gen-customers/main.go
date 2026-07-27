// Command gen-customers generates a synthetic "name,email" CSV file for
// exercising and benchmarking the email campaign sender.
package main

import (
	"bufio"
	"encoding/csv"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"os"
)

// noiseRate is the approximate fraction of rows that are intentionally
// invalid or duplicate when --with-noise is set.
const noiseRate = 0.03

// recentCap bounds how many prior valid emails are kept in memory to
// source duplicate rows from, so memory stays flat regardless of --count.
const recentCap = 1000

func main() {
	count := flag.Int("count", 1000, "number of customer rows to generate")
	out := flag.String("out", "customers.csv", "output CSV file path")
	withNoise := flag.Bool("with-noise", false, "inject invalid and duplicate rows to exercise filter paths")
	flag.Parse()

	if *count <= 0 {
		log.Fatalf("--count must be positive, got %d", *count)
	}

	f, err := os.Create(*out)
	if err != nil {
		log.Fatalf("create output file: %v", err)
	}
	defer f.Close()

	bw := bufio.NewWriter(f)
	w := csv.NewWriter(bw)

	rng := rand.New(rand.NewSource(42))
	recent := make([]string, 0, recentCap)

	for i := 1; i <= *count; i++ {
		name := fmt.Sprintf("Customer %d", i)
		email := fmt.Sprintf("customer%d@example.com", i)
		row := []string{name, email}

		isNoise := *withNoise && rng.Float64() < noiseRate
		if isNoise {
			if len(recent) == 0 || rng.Intn(2) == 0 {
				// Malformed: missing '@'.
				row[1] = fmt.Sprintf("customer%d.example.com", i)
			} else {
				// Duplicate: reuse a previously written valid email.
				row[1] = recent[rng.Intn(len(recent))]
			}
		} else {
			if len(recent) < recentCap {
				recent = append(recent, email)
			} else {
				recent[rng.Intn(recentCap)] = email
			}
		}

		if err := w.Write(row); err != nil {
			log.Fatalf("write row %d: %v", i, err)
		}
	}

	w.Flush()
	if err := w.Error(); err != nil {
		log.Fatalf("flush csv writer: %v", err)
	}
	if err := bw.Flush(); err != nil {
		log.Fatalf("flush buffered writer: %v", err)
	}

	fmt.Printf("wrote %d rows to %s (with-noise=%v)\n", *count, *out, *withNoise)
}
