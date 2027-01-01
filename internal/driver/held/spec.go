package held

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
)

// EditSpec changes id's spec on disk and the driver's copy; change says
// whether there is anything to write.
func (d *Driver) EditSpec(id string, change func(*holder.Spec) bool) error {
	d.specMu.Lock()
	defer d.specMu.Unlock()
	s, err := holder.ReadSpec(d.Dir, id)
	if err == nil && change(&s) {
		err = holder.WriteSpec(d.Dir, s)
	}
	if err != nil {
		return driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
	}
	d.Mu.Lock()
	if t := d.Agents[id]; t != nil {
		t.Spec = s
	}
	d.Mu.Unlock()
	return nil
}

// ToSession puts s on session sid, the one before it among the earlier ones.
func ToSession(p Proto, s *holder.Spec, sid string) error {
	old := s.Labels[LabelSession]
	if err := p.ToSession(s, sid); err != nil {
		return err
	}
	earlier := slices.DeleteFunc(strings.Fields(s.Labels[LabelEarlier]), func(e string) bool { return e == sid || e == old })
	earlier = append(earlier, old)
	s.Labels[LabelEarlier] = strings.Join(earlier[max(0, len(earlier)-maxEarlier):], " ")
	s.Labels[LabelSession] = sid
	return nil
}

// Quiet reaches id's holder once its program is between turns with nothing to
// do. what names what is refused otherwise. The caller holds id's write lock.
func (d *Driver) Quiet(ctx context.Context, id, what string) (*holder.Conn, error) {
	if holder.TermHeld(d.Dir, id) {
		return nil, ErrTaken(id, what)
	}
	c, err := d.dialNext(ctx, id, comeBackWait)
	if err != nil {
		return nil, driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s's holder does not answer: %v", id, err)
	}
	if st := c.Status(); st == nil || !d.ReadTo(ctx, id, st.Last) {
		c.Close()
		return nil, driver.Errorf(http.StatusServiceUnavailable, "agent_not_read", "%s's journal is still being read: try again", id)
	}
	s, _ := d.Session(id)
	switch doing := d.Busy(id); {
	case s.Taken:
		err = ErrTaken(id, what)
	case !s.Running:
		err = driver.Errorf(http.StatusConflict, "agent_not_running", "%s is not running", id)
	case len(doing) > 0:
		err = driver.Errorf(http.StatusConflict, CodeBusy, "the agent is busy: %s", strings.Join(doing, "; "))
	default:
		return c, nil
	}
	c.Close()
	return nil, err
}

// CaughtUp reports whether id's journal was read up to what its holder has.
func (d *Driver) CaughtUp(ctx context.Context, id string) bool {
	c, err := holder.Dial(d.Dir, id, 2*time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	st := c.Status()
	return st != nil && d.ReadTo(ctx, id, st.Last)
}

// OrText is s, or def when it is empty.
func OrText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// FlagArg is the value argv gives flag, "" for none.
func FlagArg(argv []string, flag string) (v string) {
	for i, a := range argv {
		if x, ok := strings.CutPrefix(a, flag+"="); ok {
			v = x
		} else if a == flag && i+1 < len(argv) {
			v = argv[i+1]
		}
	}
	return v
}

// WithFlag is argv with flag v, in place of the one it has, else right after
// the value of one of the flags after (a list argument, such as claude's
// --allowedTools, takes in what follows it).
func WithFlag(argv []string, flag, v string, after ...string) []string {
	if len(argv) == 0 {
		return argv
	}
	out, had, at := make([]string, 0, len(argv)+2), false, 0
	for i := 0; i < len(argv); i++ {
		switch a := argv[i]; {
		case a == flag && i+1 < len(argv):
			i++
			out, had = append(out, a, v), true
		case strings.HasPrefix(a, flag+"="):
			out, had = append(out, flag, v), true
		default:
			out = append(out, a)
			if at == 0 && i > 0 && slices.Contains(after, argv[i-1]) {
				at = len(out)
			}
		}
	}
	if !had && at > 0 {
		out = slices.Insert(out, at, flag, v)
	}
	return out
}
