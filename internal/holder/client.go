package holder

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrUnsupported: the holder runs an older comebye that has no such op.
var ErrUnsupported = errors.New("the holder's comebye is too old for this; it is still read and sent to")

// ErrBehind: a following reader fell too far behind and was let go; it
// reads on from the last event it saw.
var ErrBehind = errors.New("fell behind")

// Conn is a connection to one holder.
type Conn struct {
	c   net.Conn
	dec *json.Decoder
	// Hello is the holder's answer to hello.
	Hello Answer
}

// Dial connects to id's holder in dir and says hello.
func Dial(dir, id string, timeout time.Duration) (*Conn, error) {
	return DialPath(SocketPath(dir, id), timeout)
}

// DialPath connects to the holder at socket path.
func DialPath(sock string, timeout time.Duration) (*Conn, error) {
	c, err := net.DialTimeout("unix", sock, timeout)
	if err != nil {
		return nil, err
	}
	hc := &Conn{c: c, dec: json.NewDecoder(bufio.NewReader(c))}
	_ = c.SetDeadline(time.Now().Add(timeout))
	a, err := hc.call(Request{Op: "hello"})
	_ = c.SetDeadline(time.Time{})
	if err != nil {
		c.Close()
		return nil, err
	}
	if a.Proto < MinProto {
		c.Close()
		return nil, fmt.Errorf("the holder speaks protocol %d; this comebye needs %d or later", a.Proto, MinProto)
	}
	hc.Hello = a
	return hc, nil
}

// Close hangs up.
func (c *Conn) Close() error { return c.c.Close() }

// Status is what the holder said of itself (nil when it said nothing).
func (c *Conn) Status() *Status { return c.Hello.Status }

func (c *Conn) has(op string) bool { return slices.Contains(c.Hello.Ops, op) }

func (c *Conn) write(r Request) error {
	r.V = Proto
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = c.c.Write(append(b, '\n'))
	return err
}

func (c *Conn) next() (Answer, error) {
	var a Answer
	err := c.dec.Decode(&a)
	return a, err
}

func (c *Conn) call(r Request) (Answer, error) {
	if err := c.write(r); err != nil {
		return Answer{}, err
	}
	a, err := c.next()
	if err != nil {
		return Answer{}, err
	}
	if !a.OK {
		if a.Code == "unsupported" {
			return a, ErrUnsupported
		}
		return a, fmt.Errorf("holder: %s (%s)", a.Error, a.Code)
	}
	return a, nil
}

// Send sends text to the agent's standard input; seq is its event's number.
func (c *Conn) Send(text string) (seq uint64, err error) {
	if !c.has("send") {
		return 0, ErrUnsupported
	}
	a, err := c.call(Request{Op: "send", Text: text})
	return a.Seq, err
}

// SendLine sends text, which may be longer than one event, as one line to
// the agent's standard input: one send when it fits, else write's pieces
// (a holder that lists no write op is older: ErrUnsupported). seq is
// the last piece's number.
func (c *Conn) SendLine(text string) (seq uint64, err error) {
	if len(text) <= maxData {
		return c.Send(text)
	}
	if !c.has("write") {
		return 0, ErrUnsupported
	}
	for len(text) > 0 {
		n := min(len(text), maxData)
		// Cut on a rune boundary: each piece is journalled as JSON text.
		for n < len(text) && n > 0 && !utf8.RuneStart(text[n]) {
			n--
		}
		a, err := c.call(Request{Op: "write", Text: text[:n], More: n < len(text)})
		if err != nil {
			return 0, err
		}
		seq, text = a.Seq, text[n:]
	}
	return seq, nil
}

// Stop stops the agent for good.
func (c *Conn) Stop() error {
	if !c.has("stop") {
		return ErrUnsupported
	}
	_, err := c.call(Request{Op: "stop"})
	return err
}

// Halt stops the agent with op, "park" or "restart" (proto.go), if nothing
// happened since event after (else ErrMoved), or whatever happened with force.
// It returns once the agent has ended. ErrUnsupported: the holder is older.
func (c *Conn) Halt(op string, after uint64, force bool) error {
	if !c.has(op) {
		return ErrUnsupported
	}
	a, err := c.call(Request{Op: op, After: after, Force: force})
	if a.Code == "moved" {
		return ErrMoved
	}
	return err
}

// ErrMoved: the agent did something since the event take was asked after.
var ErrMoved = errors.New("the agent has moved on")

// Take stops the agent for the terminal that holds its lock (LockTerm), if
// nothing happened since event after (else ErrMoved), and answers the
// environment it ran in, with the program it will start the agent on again
// when that is not the spec's ("" from a holder that moves nothing).
func (c *Conn) Take(after uint64) (env []string, program string, err error) {
	if !c.has("take") {
		return nil, "", ErrUnsupported
	}
	a, err := c.call(Request{Op: "take", After: after})
	if a.Code == "moved" {
		return nil, "", ErrMoved
	}
	return a.Env, a.Program, err
}

// Read reads the events after after, handing each event or gap to fn, to
// the end of the journal, or with follow for as long as the agent runs. A
// following read the holder let go for falling behind is ErrBehind.
func (c *Conn) Read(after uint64, follow bool, fn func(Answer) error) error {
	if !c.has("read") {
		return ErrUnsupported
	}
	if _, err := c.call(Request{Op: "read", After: after, Follow: follow}); err != nil {
		return err
	}
	for {
		a, err := c.next()
		if err != nil {
			if follow {
				return nil // the holder ended
			}
			return err
		}
		switch {
		case a.End:
			return nil
		case a.Code == "behind":
			return ErrBehind
		case a.Code != "":
			return fmt.Errorf("holder: %s (%s)", a.Error, a.Code)
		case a.Ev != nil || a.Gap != nil:
			if err := fn(a); err != nil {
				return err
			}
		}
	}
}

// Cursor is where a reader keeps the number of the last event it took, so
// that after a restart it reads on with none lost or repeated.
type Cursor struct{ Path string }

// Load is the last number taken (0: none yet).
func (c Cursor) Load() (uint64, error) {
	b, err := os.ReadFile(c.Path)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}

// Save records n as taken.
func (c Cursor) Save(n uint64) error {
	if err := os.MkdirAll(filepath.Dir(c.Path), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(c.Path, []byte(strconv.FormatUint(n, 10)+"\n"))
}

// ReadOn reads id's events after the cursor's, handing each to fn and moving
// the cursor past it once fn took it. A gap moves the cursor too, after
// gap is told. With follow it reads on for as long as the agent runs, and
// again after falling behind.
func ReadOn(dir, id string, cur Cursor, follow bool, fn func(Event) error, gap func(Gap)) error {
	for {
		after, err := cur.Load()
		if err != nil {
			return err
		}
		c, err := Dial(dir, id, 5*time.Second)
		if err != nil {
			return err
		}
		err = c.Read(after, follow, func(a Answer) error {
			if a.Gap != nil {
				if gap != nil {
					gap(*a.Gap)
				}
				return cur.Save(a.Gap.To)
			}
			if err := fn(*a.Ev); err != nil {
				return err
			}
			return cur.Save(a.Ev.Seq)
		})
		c.Close()
		if errors.Is(err, ErrBehind) {
			continue
		}
		return err
	}
}
