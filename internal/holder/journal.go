package holder

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"strconv"
	"time"
)

// The journal: every event of one held agent, in order, on disk.
//
// One record per line: the record's CRC-32 (IEEE, eight hex digits), a
// space, and the event as JSON. A record is whole when its line ends, its
// checksum matches and its JSON reads; anything else is damaged. Only the
// holder writes the journal, and it appends: a holder killed mid-write
// leaves at most a torn last line, which the next holder cuts off before it
// writes. A damaged record elsewhere (a disk that lost a page in a crash) is
// skipped and counted, and a reader is told which numbers it cannot have
// (a gap); nothing after it is lost.
//
// Events are numbered from 1 with no holes. A new holder goes on from the
// highest number it finds, so a reader that remembers the last number it saw
// reads on with none lost or repeated, across restarts of the reader, the
// holder and the machine.
//
// The size limit: when the file would pass the limit, it becomes
// <name>.1 (replacing the one before) and a new file starts, so one agent's
// journal never holds much more than twice the limit. A reader that asks for
// events older than the oldest kept is told of the gap.

// DefaultJournalLimit is the most one journal file holds before it rolls
// over (two are kept).
const DefaultJournalLimit = 8 << 20

// maxData is the most one event carries: a longer output line is cut into
// several events (holder.go), and a longer input is refused.
const maxData = 32 << 10

// Event kinds.
const (
	KindStart = "start" // the holder started the agent (Data: why, and its pid)
	KindOut   = "out"   // a line the agent wrote to its standard output
	KindErr   = "err"   // a line it wrote to its standard error
	KindIn    = "in"    // a line sent to its standard input
	// A line longer than one event can carry is journalled in pieces: every
	// piece but the last has the kind with "+" (out+, err+, in+), so a
	// reader joins them back into the line exactly.
	KindOutPart = "out+"
	KindErrPart = "err+"
	KindInPart  = "in+"
	KindExit    = "exit"  // the agent ended (Data: how)
	KindStop    = "stop"  // stopped on request; it is not started again by itself
	KindTaken   = "taken" // a terminal runs the agent now (term.go); the next start is its return
	KindDown    = "down"  // the holder was told to stop (a signal); the agent comes back when the holder is started again
)

// Event is one thing that happened to a held agent.
type Event struct {
	Seq  uint64    `json:"seq"`
	Time time.Time `json:"t"`
	Kind string    `json:"k"`
	Data string    `json:"d,omitempty"`
}

// Journal is one held agent's journal, open for appending. It is not safe
// for concurrent use: the holder serialises it.
type Journal struct {
	path  string
	limit int64
	f     *os.File
	size  int64
	next  uint64
	last  Event // the last event written or found ("" Kind: none)

	// Damaged is how many damaged records were found when it was opened.
	Damaged int
	// Torn is how many bytes of a torn last record were cut off.
	Torn int64
}

// OpenJournal opens path's journal for appending (created mode 0600),
// cutting off a torn last record. limit <= 0 is DefaultJournalLimit.
func OpenJournal(path string, limit int64) (*Journal, error) {
	if limit <= 0 {
		limit = DefaultJournalLimit
	}
	j := &Journal{path: path, limit: limit, next: 1}
	if err := j.repair(); err != nil {
		return nil, err
	}
	for _, p := range []string{path + ".1", path} {
		evs, bad, err := readJournalFile(p)
		if err != nil {
			return nil, err
		}
		j.Damaged += bad
		for _, e := range evs {
			if e.Seq >= j.next {
				j.next, j.last = e.Seq+1, e
			}
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	j.f, j.size = f, st.Size()
	return j, nil
}

// repair cuts a torn last record (a line with no end) off the current file.
func (j *Journal) repair() error {
	b, err := os.ReadFile(j.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(b) == 0 || b[len(b)-1] == '\n' {
		return nil
	}
	keep := bytes.LastIndexByte(b, '\n') + 1
	j.Torn = int64(len(b) - keep)
	return os.Truncate(j.path, int64(keep))
}

// Last is the last event in the journal (Kind "" when it has none).
func (j *Journal) Last() Event { return j.last }

// Next is the number the next event gets.
func (j *Journal) Next() uint64 { return j.next }

// Append writes the next event; data longer than maxData is cut.
func (j *Journal) Append(kind, data string) (Event, error) {
	if len(data) > maxData {
		data = data[:maxData]
	}
	e := Event{Seq: j.next, Time: time.Now().UTC(), Kind: kind, Data: data}
	line := encodeRecord(e)
	if j.size > 0 && j.size+int64(len(line)) > j.limit {
		if err := j.roll(); err != nil {
			return Event{}, err
		}
	}
	n, err := j.f.Write(line)
	j.size += int64(n)
	if err != nil {
		return Event{}, err
	}
	j.next++
	j.last = e
	return e, nil
}

// roll makes the current file the kept one and starts a new one.
func (j *Journal) roll() error {
	if err := j.f.Sync(); err != nil {
		return err
	}
	if err := j.f.Close(); err != nil {
		return err
	}
	if err := os.Rename(j.path, j.path+".1"); err != nil {
		return err
	}
	f, err := os.OpenFile(j.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	j.f, j.size = f, 0
	return nil
}

// Sync flushes the journal to the disk.
func (j *Journal) Sync() error { return j.f.Sync() }

// Close closes it.
func (j *Journal) Close() error {
	_ = j.f.Sync()
	return j.f.Close()
}

func encodeRecord(e Event) []byte {
	b, _ := json.Marshal(e)
	return fmt.Appendf(nil, "%08x %s\n", crc32.ChecksumIEEE(b), b)
}

// decodeRecord reads one line (without its newline); ok is false for a
// damaged record.
func decodeRecord(line []byte) (Event, bool) {
	if len(line) < 10 || line[8] != ' ' {
		return Event{}, false
	}
	sum, err := strconv.ParseUint(string(line[:8]), 16, 32)
	if err != nil || uint32(sum) != crc32.ChecksumIEEE(line[9:]) {
		return Event{}, false
	}
	var e Event
	if json.Unmarshal(line[9:], &e) != nil || e.Seq == 0 {
		return Event{}, false
	}
	return e, true
}

// readJournalFile reads one file's whole records in order, and counts the
// damaged ones (a torn last line among them). A missing file has none.
func readJournalFile(path string) (evs []Event, damaged int, err error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 { // a torn last line
			return evs, damaged + 1, nil
		}
		if e, ok := decodeRecord(b[:i]); ok && (len(evs) == 0 || e.Seq > evs[len(evs)-1].Seq) {
			evs = append(evs, e)
		} else {
			damaged++ // unreadable, or out of order
		}
		b = b[i+1:]
	}
	return evs, damaged, nil
}

// ReadJournal reads the events of the journal at path (its kept file, then
// the current one) numbered after after, in order. first is the oldest
// number kept (0: none); damaged counts the damaged records it skipped.
func ReadJournal(path string, after uint64) (evs []Event, first uint64, damaged int, err error) {
	var top uint64
	for _, p := range []string{path + ".1", path} {
		got, bad, err := readJournalFile(p)
		if err != nil {
			return nil, 0, 0, err
		}
		damaged += bad
		for _, e := range got {
			if e.Seq <= top {
				continue
			}
			top = e.Seq
			if first == 0 {
				first = e.Seq
			}
			if e.Seq > after {
				evs = append(evs, e)
			}
		}
	}
	return evs, first, damaged, nil
}
