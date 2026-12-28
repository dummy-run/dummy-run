package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/dummy-run/dummy-run/internal/safefile"
)

// LogEntry is one line of review-log.jsonl: one decision about one problem, for the records in the
// directory of the log.
type LogEntry struct {
	At          time.Time `json:"at"`
	Reviewer    string    `json:"reviewer"`
	Fingerprint string    `json:"fingerprint"`
	Verdict     string    `json:"verdict"`
	Reason      string    `json:"reason,omitempty"`
	Severity    string    `json:"severity,omitempty"`
	Title       string    `json:"title,omitempty"`
	Applied     []Applied `json:"applied"`
}

// checkLogs refuses a decision before any record changes when the log beside one of the records is a link or
// anything else that isn't a regular file. A run folder can come from someone else, and the reviewer's line must not
// end up in another file.
func checkLogs(paths []string) error {
	for _, p := range paths {
		if err := safefile.Check(filepath.Dir(p), LogName); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("nothing was changed: %w", err)
		}
	}
	return nil
}

// writeLog adds one line to the log in each directory that holds a changed record.
func writeLog(fingerprint string, d Decision, applied []Applied) error {
	byDir := map[string][]Applied{}
	var dirs []string
	for _, a := range applied {
		dir := filepath.Dir(a.File)
		if _, ok := byDir[dir]; !ok {
			dirs = append(dirs, dir)
		}
		a.File = filepath.Base(a.File) // the log sits next to the record, so the name is enough
		byDir[dir] = append(byDir[dir], a)
	}
	for _, dir := range dirs {
		line, err := json.Marshal(LogEntry{At: d.At, Reviewer: d.Reviewer, Fingerprint: fingerprint, Verdict: d.Verdict,
			Reason: d.Reason, Severity: d.Severity, Title: d.Title, Applied: byDir[dir]})
		if err != nil {
			return err
		}
		line = append(bytes.TrimSpace(line), '\n')
		// One write call, so two reviewers on one directory do not interleave a line.
		if err := safefile.Append(dir, LogName, line, 0o640); err != nil {
			return err
		}
	}
	return nil
}
