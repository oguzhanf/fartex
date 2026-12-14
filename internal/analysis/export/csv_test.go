package export

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestM3CSVFormulaAndTerminal(t *testing.T) {
	t.Run("formula prefix and CSV quoting", func(t *testing.T) {
		input := []string{"=1+1", "+1", "-1", "@A1", "＝1", "＋1", "－1", "＠A1", "  =1", "\t=1", "=\"a,b;c\"\r\n", "\x1b\u009b\xff", "", "[U+001B]"}
		header := []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L", "M", "N"}
		want := []string{"Text: =1+1", "Text: +1", "Text: -1", "Text: @A1", "Text: ＝1", "Text: ＋1", "Text: －1", "Text: ＠A1", "Text:   =1", "Text: [U+0009]=1", "Text: =\"a,b;c\"[U+000D][U+000A]", "Text: [U+001B][U+009B][INVALID-FF]", "Text: ", "Text: [U+001B]"}
		var out bytes.Buffer
		if err := WriteCSV(t.Context(), &out, header, csvRows(input), 1); err != nil {
			t.Fatal(err)
		}
		if !utf8.Valid(out.Bytes()) || strings.Count(out.String(), "\n") != 2 {
			t.Fatalf("invalid UTF-8 or row delimiters: %q", out.String())
		}
		rows, err := csv.NewReader(&out).ReadAll()
		if err != nil || !reflect.DeepEqual(rows, [][]string{header, want}) {
			t.Fatalf("round trip = %#v, %v", rows, err)
		}
	})
	t.Run("long cell and record caps", func(t *testing.T) {
		var out bytes.Buffer
		if err := WriteCSV(t.Context(), &out, []string{"Cell"}, csvRows([]string{strings.Repeat("🙂", 5000)}), 1); err != nil {
			t.Fatal(err)
		}
		rows, err := csv.NewReader(&out).ReadAll()
		if err != nil || len(rows) != 2 || !utf8.ValidString(rows[1][0]) || !strings.HasSuffix(rows[1][0], "…") || len(rows[1][0]) > 6+4096*4 {
			t.Fatalf("capped cell: %d rows, %v", len(rows), err)
		}
		if err := WriteCSV(t.Context(), &out, []string{"Cell"}, csvRows([]string{"first"}, []string{"extra"}), 1); !errors.Is(err, ErrLimit) || strings.Contains(out.String(), "extra") {
			t.Fatalf("row overflow: %q, %v", out.String(), err)
		}
	})
	t.Run("global byte cap", func(t *testing.T) {
		var out bytes.Buffer
		row := []string{strings.Repeat(`"`, 4096)}
		err := WriteCSV(t.Context(), &out, []string{"Cell"}, func(context.Context) ([]string, error) { return row, nil }, 10000)
		if !errors.Is(err, ErrLimit) || out.Len() > 16<<20 || out.Len() < (16<<20)-(16<<10) {
			t.Fatalf("byte overflow: %d bytes, %v", out.Len(), err)
		}
		if _, err := csv.NewReader(&out).ReadAll(); err != nil {
			t.Fatalf("CSV limit split a record: %v", err)
		}
	})
	t.Run("header, width and cancellation", func(t *testing.T) {
		var out bytes.Buffer
		if err := WriteCSV(t.Context(), &out, []string{"bad\nheading"}, csvRows(), 1); err == nil || out.Len() != 0 {
			t.Fatalf("accepted malformed heading: %q, %v", out.String(), err)
		}
		if err := WriteCSV(t.Context(), &out, []string{"Cell"}, csvRows([]string{"x", "y"}), 1); err == nil || out.String() != "Cell\n" {
			t.Fatalf("accepted mismatched row: %q, %v", out.String(), err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := WriteCSV(ctx, &out, []string{"Cell"}, csvRows(), 1); !errors.Is(err, context.Canceled) || out.String() != "Cell\n" {
			t.Fatalf("canceled export: %q, %v", out.String(), err)
		}
	})
}

func csvRows(rows ...[]string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) {
		if len(rows) == 0 {
			return nil, io.EOF
		}
		row := rows[0]
		rows = rows[1:]
		return row, nil
	}
}
