package launcher

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
)

func composeTail(args []string) []string {
	last := -1
	for i, a := range args {
		if a == "--env-file" {
			last = i
		}
	}
	if last < 0 || last+2 >= len(args) {
		return nil
	}
	return args[last+2:]
}

// RunStream makes fakeEngine a StreamRunner for the data commands of backup and restore.
func (e *fakeEngine) RunStream(_ context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) (string, int, error) {
	name = filepath.Base(name)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, append([]string{name}, args...))
	fail := func(text string) (string, int, error) { return text, 1, errors.New("exit status 1") }
	if !e.have[name] {
		return "", -1, errNotFound
	}
	if !e.daemonUp {
		return fail("Cannot connect to the Docker daemon")
	}
	if len(args) > 0 && args[0] == "run" {
		if text, code, handled := e.evidenceToolRun(args, stdin, stdout); handled {
			if code != 0 {
				return fail(text)
			}
			return "", 0, nil
		}
	}
	tail := composeTail(args)
	if len(tail) == 0 {
		return fail("unexpected")
	}
	switch tail[0] {
	case "exec":
		switch {
		case hasSeq(tail, []string{"pg_dump"}):
			_, _ = io.WriteString(stdout, "DUMP:"+e.db)
			return "", 0, nil
		case hasSeq(tail, []string{"pg_restore"}):
			data, _ := io.ReadAll(stdin)
			if hasSeq(tail, []string{"--list"}) && strings.HasPrefix(string(data), "DUMP:") {
				list := e.dumpListing
				if list == "" {
					list = "1; 1259 100 TABLE public cases fartex\n"
				}
				_, _ = io.WriteString(stdout, list)
				return "", 0, nil
			}
			text, ok := strings.CutPrefix(string(data), "DUMP:")
			if !ok || !hasSeq(tail, []string{"--data-only"}) || !hasSeq(tail, []string{"--file=-"}) {
				return fail("pg_restore: error: input file does not appear to be a valid archive")
			}
			rows := e.dumpRows
			if rows == "" {
				rows = fakeDumpRows(text)
			}
			_, _ = io.WriteString(stdout, rows)
			return "", 0, nil
		case hasSeq(tail, []string{"psql"}):
			// The extraction and load commands stream concurrently.
			e.mu.Unlock()
			script, err := io.ReadAll(stdin)
			e.mu.Lock()
			e.restoreScript = script
			_, rest, found := strings.Cut(string(script), "COPY public.ledger_meta (key, value) FROM stdin;\nfixture\t")
			value, _, end := strings.Cut(rest, "\n\\.\n")
			if err != nil || e.failRestore || !found || !end || !strings.HasSuffix(string(script), "COMMIT;\n") {
				return fail("database load failed")
			}
			e.db = value
			return "", 0, nil
		}
	}
	return fail("unexpected stream command " + strings.Join(tail, " "))
}
