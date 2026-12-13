package launcher

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

const (
	installJournalName = "install-journal.jsonl"
	updateJournalName  = "update-journal.jsonl"
)

// journalRecord is one line of a journal. A step is written with "begin" before
// it runs and "done" after it ran. Rollback walks the steps backwards.
// A journal holds paths, image names and flags. It never holds a secret.
type journalRecord struct {
	Seq   int               `json:"seq"`
	Time  time.Time         `json:"time"`
	Event string            `json:"event"` // begin, done, undone, complete, rolledback
	ID    int               `json:"id,omitempty"`
	Op    string            `json:"op,omitempty"`
	Key   string            `json:"key,omitempty"`
	Data  map[string]string `json:"data,omitempty"`
}

// journalStep is a step as rollback sees it.
type journalStep struct {
	ID   int
	Op   string
	Key  string
	Data map[string]string
	Done bool
}

type journal struct {
	path    string
	records []journalRecord
	file    *os.File
	end     int64
	torn    bool
	// after runs after each record is on disk. A test build uses it to stop the
	// process at an exact point (see journalhook_test_build.go).
	after func(seq int, event string)
}

// openJournal reads the journal in home, if there is one. A last line that was
// cut off (a kill during a write) is ignored.
func openJournal(home, name string) (*journal, error) {
	j := &journal{path: filepath.Join(home, name), after: journalAfterHook}
	file, err := os.Open(j.path)
	if err == nil {
		scanner := bufio.NewScanner(file)
		scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
			if i := bytes.IndexByte(data, '\n'); i >= 0 {
				return i + 1, data[:i+1], nil
			}
			if atEOF {
				j.torn = len(data) > 0
				return len(data), nil, nil
			}
			return 0, nil, nil
		})
		scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for scanner.Scan() {
			var record journalRecord
			line := scanner.Bytes()
			if json.Unmarshal(line, &record) != nil || record.Seq != len(j.records)+1 {
				file.Close()
				return nil, errors.New("the journal contains a damaged record")
			}
			j.records = append(j.records, record)
			j.end += int64(len(line))
		}
		file.Close()
		if err := scanner.Err(); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return j, nil
}

func readJournalSnapshot(home, name string) (*journal, error) {
	return readJournalState(home, name, false)
}

func readJournalState(home, name string, recovering bool) (*journal, error) {
	if _, err := os.Lstat(filepath.Join(home, name)); errors.Is(err, os.ErrNotExist) {
		return &journal{}, nil
	}
	lock, err := lockState(home, recovering)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	return openJournal(home, name)
}

func (j *journal) append(record journalRecord) error {
	if j.file == nil {
		if err := os.MkdirAll(filepath.Dir(j.path), 0o700); err != nil {
			return err
		}
		file, err := os.OpenFile(j.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		if j.torn {
			if err := file.Truncate(j.end); err != nil {
				file.Close()
				return err
			}
			j.torn = false
		}
		j.file = file
	}
	record.Seq = len(j.records) + 1
	record.Time = time.Now().UTC()
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if _, err := j.file.Write(append(line, '\n')); err != nil {
		return err
	}
	if err := j.file.Sync(); err != nil {
		return err
	}
	j.records = append(j.records, record)
	if j.after != nil {
		j.after(record.Seq, record.Event)
	}
	return nil
}

// begin records that a step is about to run. When an earlier attempt already
// began the same step and it was not undone, that record is reused, so the
// facts of the first attempt (what existed before) are kept.
func (j *journal) begin(op, key string, data map[string]string) (int, error) {
	for _, step := range j.pending() {
		if step.Op == op && step.Key == key {
			return step.ID, nil
		}
	}
	record := journalRecord{Event: "begin", Op: op, Key: key, Data: data}
	record.ID = len(j.records) + 1
	if err := j.append(record); err != nil {
		return 0, err
	}
	return record.ID, nil
}

func (j *journal) done(id int) error   { return j.append(journalRecord{Event: "done", ID: id}) }
func (j *journal) undone(id int) error { return j.append(journalRecord{Event: "undone", ID: id}) }
func (j *journal) complete() error     { return j.append(journalRecord{Event: "complete"}) }
func (j *journal) rolledBack() error   { return j.append(journalRecord{Event: "rolledback"}) }

// generationStart is the index of the first record of the current attempt: the
// record after the last "complete" or "rolledback". A new attempt on a finished
// install must never undo the finished install.
func (j *journal) generationStart() int {
	for i := len(j.records) - 1; i >= 0; i-- {
		if e := j.records[i].Event; e == "complete" || e == "rolledback" {
			return i + 1
		}
	}
	return 0
}

// pending lists the steps of the current attempt that were begun and not
// undone, oldest first.
func (j *journal) pending() []journalStep { return j.stepsFrom(j.generationStart()) }

// all lists the steps of every attempt that were begun and not undone. When two
// attempts began the same step, the first one is kept: it knows what existed
// before Fartex touched it. Uninstall uses this.
func (j *journal) all() []journalStep {
	var out []journalStep
	seen := map[string]bool{}
	for _, step := range j.stepsFrom(0) {
		key := step.Op + "\x00" + step.Key
		if !seen[key] {
			seen[key] = true
			out = append(out, step)
		}
	}
	return out
}

func (j *journal) stepsFrom(start int) []journalStep {
	var steps []journalStep
	index := map[int]int{}
	for _, record := range j.records[start:] {
		switch record.Event {
		case "begin":
			index[record.ID] = len(steps)
			steps = append(steps, journalStep{ID: record.ID, Op: record.Op, Key: record.Key, Data: record.Data})
		case "done":
			if i, ok := index[record.ID]; ok {
				steps[i].Done = true
			}
		case "undone":
			if i, ok := index[record.ID]; ok {
				steps[i].ID = -steps[i].ID // mark as removed
			}
		case "complete", "rolledback":
			// A new attempt starts a new life of the journal; see reset.
		}
	}
	out := steps[:0]
	for _, step := range steps {
		if step.ID > 0 {
			out = append(out, step)
		}
	}
	return out
}

// incomplete is true when the journal has steps and does not end with a
// "complete" or "rolledback" record.
func (j *journal) incomplete() bool {
	if len(j.records) == 0 {
		return false
	}
	last := j.records[len(j.records)-1].Event
	return last != "complete" && last != "rolledback"
}

func (j *journal) close() {
	if j.file != nil {
		j.file.Close()
		j.file = nil
	}
}

// remove closes and deletes the journal file.
func (j *journal) remove() {
	j.close()
	_ = os.Remove(j.path)
	j.records = nil
}
