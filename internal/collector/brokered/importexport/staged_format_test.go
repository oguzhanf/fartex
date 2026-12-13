package importexport

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM2ImportStagedFormats(t *testing.T) {
	member := gzipped(t, []byte(safeNative))
	zipBody := zipped(t, "fixture.json", safeNative)
	tarBody := tarred(t, "fixture.json", safeNative)
	for _, tc := range []struct {
		name   string
		format Format
		data   []byte
		want   error
	}{
		{"json_scalar", FormatJSON, []byte(` "a\u2248é" `), nil},
		{"json_composite", FormatJSON, []byte(`[{"a":true}, false, null, 0, -123.45e+7, []]`), nil},
		{"json_long_token", FormatJSON, []byte(`"` + strings.Repeat("x", 256) + "ustar" + strings.Repeat("x", 256<<10) + `"`), nil},
		{"json_grammar", FormatJSON, []byte(`[01]`), reach.ErrDenied},
		{"json_multiple_values", FormatJSON, []byte(`true []`), reach.ErrDenied},
		{"json_plain_text", FormatJSON, []byte("ordinary text"), reach.ErrDenied},
		{"json_invalid_utf8", FormatJSON, []byte{'"', 0xff, '"'}, reach.ErrDenied},
		{"zip", FormatZIP, zipBody, nil},
		{"zip_nested", FormatZIP, zipped(t, "nested.dat", string(tarBody)), reach.ErrDenied},
		{"zip_wrong_format", FormatZIP, []byte(safeNative), reach.ErrDenied},
		{"zip_truncated", FormatZIP, zipBody[:len(zipBody)-1], reach.ErrDenied},
		{"tar", FormatTAR, tarBody, nil},
		{"tar_truncated", FormatTAR, tarBody[:len(tarBody)-512], reach.ErrDenied},
		{"gzip", FormatGZIP, member, nil},
		{"gzip_invalid_content", FormatGZIP, gzipped(t, []byte("ordinary text")), reach.ErrDenied},
		{"gzip_concatenated", FormatGZIP, bytes.Join([][]byte{member, member}, nil), reach.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateStagedFormat(t.Context(), tc.format, bytes.NewReader(tc.data), int64(len(tc.data)))
			if !errors.Is(err, tc.want) {
				t.Fatalf("staged format validation = %v, want %v", err, tc.want)
			}
		})
	}
}
