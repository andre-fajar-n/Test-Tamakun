// Package csvstream streams customer records from a CSV file without
// buffering the whole file in memory, so multi-million row inputs can be
// processed with bounded memory.
package csvstream

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"

	"emailcampaign/internal/model"
)

// Stream reads the CSV file at path row-by-row and emits model.Customer
// values on the returned channel. Each row must have exactly two columns
// (name, email); malformed rows are logged and skipped, and do not abort
// the stream. Both returned channels are closed when the stream ends,
// whether due to EOF, a fatal error (e.g. failure to open the file), or
// context cancellation.
//
// The first row is treated as a header and skipped only if its second
// column does not look like an email address (i.e. does not contain "@");
// otherwise every row, including the first, is treated as data.
func Stream(ctx context.Context, path string) (<-chan model.Customer, <-chan error) {
	customers := make(chan model.Customer)
	errs := make(chan error, 1)

	go func() {
		defer close(customers)
		defer close(errs)

		f, err := os.Open(path)
		if err != nil {
			errs <- err
			return
		}
		defer f.Close()

		r := csv.NewReader(f)
		r.FieldsPerRecord = -1

		first := true
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}

			record, err := r.Read()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				slog.Warn("csvstream: skipping malformed row", "path", path, "error", err)
				continue
			}

			if first {
				first = false
				if len(record) >= 2 && !strings.Contains(record[1], "@") {
					continue
				}
			}

			if len(record) != 2 {
				slog.Warn("csvstream: skipping row with unexpected column count", "path", path, "columns", len(record))
				continue
			}

			customer := model.Customer{Name: record[0], Email: record[1]}

			select {
			case customers <- customer:
			case <-ctx.Done():
				return
			}
		}
	}()

	return customers, errs
}
