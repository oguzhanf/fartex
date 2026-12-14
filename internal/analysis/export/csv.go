package export

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/safetext"
)

const (
	maxCSVRows    = 10_000
	maxCSVBytes   = 16 << 20
	maxCSVColumns = 256
	maxCellRunes  = 4096
	maxCellBytes  = maxCellRunes * utf8.UTFMax
)

// ErrLimit is returned when the export would exceed either its row or byte cap.
var ErrLimit = errors.New("CSV export limit exceeded")

// WriteCSV writes a server-owned header and streams records of untrusted text.
// next returns io.EOF at the end. The caller must buffer and authorize the
// complete result before sending it if a partial export would be unusable.
func WriteCSV(ctx context.Context, w io.Writer, header []string, next func(context.Context) ([]string, error), maxRows int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if maxRows < 0 || len(header) == 0 || len(header) > maxCSVColumns {
		return errors.New("invalid CSV dimensions")
	}
	for _, heading := range header {
		first, _ := utf8.DecodeRuneInString(strings.TrimSpace(heading))
		if first == utf8.RuneError || strings.ContainsRune("=+-@＝＋－＠", first) || safetext.Terminal(heading, 512) != heading {
			return errors.New("invalid CSV heading")
		}
	}

	var record bytes.Buffer
	encoder := csv.NewWriter(&record)
	remaining := maxCSVBytes
	write := func(fields []string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		record.Reset()
		if err := encoder.Write(fields); err != nil {
			return err
		}
		encoder.Flush()
		if err := encoder.Error(); err != nil {
			return err
		}
		if record.Len() > remaining {
			return ErrLimit
		}
		n, err := w.Write(record.Bytes())
		if err != nil {
			return err
		}
		if n != record.Len() {
			return io.ErrShortWrite
		}
		remaining -= n
		return nil
	}
	if err := write(header); err != nil {
		return err
	}

	rowLimit := min(maxRows, maxCSVRows)
	cells := make([]string, len(header))
	for rows := 0; ; rows++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		fields, err := next(ctx)
		if errors.Is(err, io.EOF) {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if rows == rowLimit {
			return ErrLimit
		}
		if len(fields) != len(header) {
			return errors.New("CSV record does not match its headings")
		}
		for i, field := range fields {
			value, err := safetext.Project(field, maxCellRunes, maxCellBytes)
			if err != nil {
				return err
			}
			cells[i] = "Text: " + value.String()
		}
		if err := write(cells); err != nil {
			return err
		}
	}
}
