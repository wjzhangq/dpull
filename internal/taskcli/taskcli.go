// Package taskcli prints and removes the download tasks of a store. dpull
// and mpull share it and differ only in the columns they pass.
package taskcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/docker/go-units"
	"github.com/wjzhangq/dpull/internal/store"
)

// Column is one column of a task or blob table. Width is the minimum width;
// values longer than MaxWidth are cut with "...". Right aligns the cell right.
type Column[T any] struct {
	Header   string
	Width    int
	MaxWidth int
	Right    bool
	Value    func(T) string
}

// TaskColumn is a column of the task list.
type TaskColumn = Column[*store.TaskState]

// BlobColumn is a column of a task's blob table.
type BlobColumn = Column[Blob]

// Blob is one row of a task's blob table.
type Blob struct {
	Index int
	store.BlobState
}

// PrintTable writes a header, a rule and one line per row. A column grows to
// its widest cell. The last column is not padded.
func PrintTable[T any](w io.Writer, rows []T, cols []Column[T]) {
	cols = append([]Column[T](nil), cols...)
	cells := make([][]string, len(rows))
	for r, row := range rows {
		cells[r] = make([]string, len(cols))
		for c := range cols {
			v := Truncate(cols[c].Value(row), cols[c].MaxWidth)
			cells[r][c] = v
			cols[c].Width = max(cols[c].Width, len(v))
		}
	}
	line := func(values []string) string {
		var b strings.Builder
		for c, col := range cols {
			if c > 0 {
				b.WriteString("  ")
			}
			v := values[c]
			if c == len(cols)-1 && !col.Right {
				b.WriteString(v)
				continue
			}
			pad := strings.Repeat(" ", max(0, col.Width-len(v)))
			if col.Right {
				b.WriteString(pad + v)
			} else {
				b.WriteString(v + pad)
			}
		}
		return strings.TrimRight(b.String(), " ")
	}
	headers := make([]string, len(cols))
	rule := 0
	for c, col := range cols {
		headers[c] = col.Header
		rule += max(col.Width, len(col.Header)) + 2
	}
	fmt.Fprintln(w, line(headers))
	fmt.Fprintln(w, strings.Repeat("-", max(0, rule-2)))
	for _, row := range cells {
		fmt.Fprintln(w, line(row))
	}
}

// PrintTasks writes the task list, or a note when there are no tasks.
func PrintTasks(w io.Writer, tasks []*store.TaskState, cols []TaskColumn) {
	if len(tasks) == 0 {
		fmt.Fprintln(w, "No tasks found.")
		return
	}
	PrintTable(w, tasks, cols)
}

// PrintBlobs writes one row per blob of task, or a note when it has none.
func PrintBlobs(w io.Writer, task *store.TaskState, empty string, cols []BlobColumn) {
	if len(task.Blobs) == 0 {
		fmt.Fprintln(w, empty)
		return
	}
	rows := make([]Blob, len(task.Blobs))
	for i, b := range task.Blobs {
		rows[i] = Blob{Index: i + 1, BlobState: b}
	}
	PrintTable(w, rows, cols)
}

// Truncate cuts s to n bytes, ending in "...". n <= 0 keeps s.
func Truncate(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	if n <= 3 {
		return s[:n]
	}
	return s[:n-3] + "..."
}

// OrDash returns s, or "-" when s is empty.
func OrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Counts counts the blobs of task that are complete and verified.
func Counts(task *store.TaskState) (done, total int) {
	for _, b := range task.Blobs {
		if b.State == "complete" && b.Verified {
			done++
		}
	}
	return done, len(task.Blobs)
}

// Columns shared by dpull and mpull.
var (
	IDColumn = TaskColumn{Header: "TASK ID", Width: 18, Value: func(t *store.TaskState) string { return t.TaskID }}

	SizeColumn = TaskColumn{Header: "SIZE", Width: 10, Right: true, Value: func(t *store.TaskState) string {
		return units.HumanSize(float64(t.TotalSize))
	}}

	ProgressColumn = TaskColumn{Header: "PROGRESS", Width: 8, Right: true, Value: func(t *store.TaskState) string {
		return Percent(t)
	}}

	UpdatedColumn = TaskColumn{Header: "UPDATED", Value: func(t *store.TaskState) string {
		return t.UpdatedAt.Format("2006-01-02 15:04")
	}}

	BlobIndexColumn = BlobColumn{Header: "#", Width: 3, Right: true, Value: func(b Blob) string { return fmt.Sprint(b.Index) }}

	BlobSizeColumn = BlobColumn{Header: "SIZE", Width: 10, Right: true, Value: func(b Blob) string {
		return units.HumanSize(float64(b.Size))
	}}

	BlobStatusColumn = BlobColumn{Header: "STATUS", Value: func(b Blob) string { return BlobStatus(b.BlobState) }}
)

// CountColumn shows complete/total blobs under header, such as LAYERS.
func CountColumn(header string) TaskColumn {
	return TaskColumn{Header: header, Width: 8, Right: true, Value: func(t *store.TaskState) string {
		done, total := Counts(t)
		return fmt.Sprintf("%d/%d", done, total)
	}}
}

// Percent formats the task's progress. A finished task is 100% even when
// Progress falls short, as it does for image tasks.
func Percent(t *store.TaskState) string {
	p := t.Progress()
	if t.Done() {
		p = 1
	}
	return fmt.Sprintf("%.1f%%", p*100)
}

// BlobStatus describes the download state of one blob.
func BlobStatus(blob store.BlobState) string {
	if blob.State == "complete" && blob.Verified {
		return "complete"
	}
	if blob.Pieces > 0 {
		done := 0
		if blob.Bitfield != "" {
			bf := store.NewBitfield(blob.Pieces)
			if err := bf.FromHex(blob.Bitfield); err == nil {
				done = bf.Count()
			}
		}
		got := units.HumanSize(float64(blob.BytesDownloaded()))
		return fmt.Sprintf("%s %s (%d/%d pieces)", blob.State, got, done, blob.Pieces)
	}
	if blob.State == "" {
		return "pending"
	}
	return blob.State
}

// Lookup finds a task by id, or else the single task for which match
// reports true. Several matches are an error that lists their ids.
func Lookup(st *store.Store, key string, match func(*store.TaskState, string) bool) (*store.TaskState, error) {
	if st.TaskExists(key) {
		task, err := store.LoadTask(st.TaskPath(key))
		if err != nil {
			return nil, fmt.Errorf("load task: %w", err)
		}
		return task, nil
	}
	tasks, err := st.ListTasks()
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	var found []*store.TaskState
	for _, task := range tasks {
		if task.TaskID == key || match(task, key) {
			found = append(found, task)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("task not found: %s", key)
	case 1:
		return found[0], nil
	}
	ids := make([]string, len(found))
	for i, t := range found {
		ids[i] = t.TaskID
	}
	return nil, fmt.Errorf("%s matches %d tasks (%s); pass a task ID", key, len(found), strings.Join(ids, ", "))
}

// RemoveOptions selects the tasks Remove deletes.
// Keep limits --all to the tasks it accepts; nil keeps every task.
// Name labels a task in the output.
type RemoveOptions struct {
	IDs    []string
	All    bool
	Keep   func(*store.TaskState) bool
	Name   func(*store.TaskState) string
	Stdout io.Writer
	Stderr io.Writer
}

// Remove releases the selected tasks. Blobs another task still references
// stay in the cache. A missing or unreadable task is a warning.
func Remove(st *store.Store, opt RemoveOptions) error {
	ids := opt.IDs
	if opt.All {
		tasks, err := st.ListTasks()
		if err != nil {
			return fmt.Errorf("list tasks: %w", err)
		}
		ids = nil
		for _, task := range tasks {
			if opt.Keep == nil || opt.Keep(task) {
				ids = append(ids, task.TaskID)
			}
		}
		if len(ids) == 0 {
			fmt.Fprintln(opt.Stdout, "No tasks to remove.")
			return nil
		}
	} else if len(ids) == 0 {
		return fmt.Errorf("task ID required (use --all to remove all tasks)")
	}

	for _, id := range ids {
		task, err := store.LoadTask(st.TaskPath(id))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(opt.Stderr, "warn: task not found: %s\n", id)
			} else {
				fmt.Fprintf(opt.Stderr, "warn: load task %s: %v\n", id, err)
			}
			continue
		}
		freed, err := st.ReleaseTask(id)
		if err != nil {
			return fmt.Errorf("remove task %s: %w", id, err)
		}
		name := task.Canonical
		if opt.Name != nil {
			name = opt.Name(task)
		}
		fmt.Fprintf(opt.Stdout, "Removed task: %s (%s), freed %s\n", id, name, units.HumanSize(float64(freed)))
	}
	return nil
}
