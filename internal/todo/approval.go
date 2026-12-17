package todo

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Approval states.
const (
	ApPending  = "pending"
	ApApproved = "approved"
	ApDenied   = "denied"
	ApExpired  = "expired"
)

const (
	// ApprovalTTL is how long a request waits for Face ID.
	ApprovalTTL = 120 * time.Second
	// ApprovalMaxTries is the failed assertions that kill a request.
	ApprovalMaxTries = 3
	// approvalKeep is how long a settled request is kept (for hosts and the
	// audit trail), and AddUse how long an approved passkey-add stays usable.
	approvalKeep       = time.Hour
	AddUse             = 5 * time.Minute
	MaxApprovalRequest = 4 << 10
	MaxApprovalSealed  = 2 << 10
	MaxApprovalSubject = 200
)

// TodoApproval is the public part of a kind "approval" item: what is asked,
// of whom, and where it stands. The secrets of the exchange are not here.
type TodoApproval struct {
	ID          string    `json:"id"`
	Action      string    `json:"action"`
	Host        string    `json:"host"`
	Subject     string    `json:"subject,omitempty"`
	RequestedBy string    `json:"requested_by,omitempty"`
	State       string    `json:"state"`
	ExpiresAt   time.Time `json:"expires_at"`
	// Note is why the host refused an answer (state denied): the item stays
	// open so the user can read it, and a new request from that host reuses it.
	Note string `json:"note,omitempty"`
}

type ApAssertion struct {
	ClientDataJSON    string `json:"client_data_json"`
	AuthenticatorData string `json:"authenticator_data"`
	Signature         string `json:"signature"`
}

type Approval struct {
	ID          string          `json:"id"`
	Action      string          `json:"action"`
	Host        string          `json:"host"`
	Subject     string          `json:"subject,omitempty"`
	RequestedBy string          `json:"requested_by,omitempty"`
	State       string          `json:"state"`
	CreatedAt   time.Time       `json:"created_at"`
	ExpiresAt   time.Time       `json:"expires_at"`
	DecidedAt   *time.Time      `json:"decided_at,omitempty"`
	Request     json.RawMessage `json:"request"`
	Challenge   string          `json:"challenge"` // base64url
	Tries       int             `json:"tries,omitempty"`
	TodoID      string          `json:"todo_id,omitempty"`
	Credential  string          `json:"credential,omitempty"`
	Assertion   *ApAssertion    `json:"assertion,omitempty"`
	Sealed      string          `json:"sealed,omitempty"`
	Used        bool            `json:"used,omitempty"` // a passkey-add approval was spent
	Relaying    bool            `json:"-"`              // the host is checking the answer now (not saved)
	Note        string          `json:"note,omitempty"`
}

func (a *Approval) TodoView() *TodoApproval {
	return &TodoApproval{ID: a.ID, Action: a.Action, Host: a.Host, Subject: a.Subject, RequestedBy: a.RequestedBy, State: a.State, ExpiresAt: a.ExpiresAt, Note: HostRefusal(a)}
}

// HostRefusal is the host's reason when it refused the answer, for the item.
func HostRefusal(a *Approval) string {
	if a.State == ApDenied && strings.HasPrefix(a.Note, HostRefusedPrefix) {
		return strings.TrimPrefix(a.Note, HostRefusedPrefix)
	}
	return ""
}

const HostRefusedPrefix = "the host refused: "

type ApprovalStore struct {
	Mu    sync.Mutex
	path  string
	Items []*Approval
	Now   func() time.Time
	// Snooze: host+action -> until when the host's own refiling is quiet,
	// after the user closed its item with "Not now" (memory only).
	Snooze map[string]time.Time
	// OnSave is told of each write, with the lock held (changed.go).
	OnSave func()
}

// ApprovalSnooze is how long the watcher's refiling stays quiet after "Not now".
const ApprovalSnooze = 10 * time.Minute

func SnoozeKey(host, action string) string { return strings.ToLower(host) + "|" + action }

func ApprovalsPath(dir string) string { return filepath.Join(dir, "approvals.json") }

func OpenApprovals(path string) (*ApprovalStore, error) {
	st := &ApprovalStore{path: path, Now: time.Now}
	if path == "" {
		return st, nil
	}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return st, nil
	case err != nil:
		return nil, err
	}
	var f struct {
		Items []*Approval `json:"items"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	st.Items = f.Items
	return st, nil
}

func (st *ApprovalStore) SaveLocked() error {
	if st.OnSave != nil {
		defer st.OnSave()
	}
	if st.path == "" {
		return nil
	}
	return writeFileAtomic(st.path, map[string]any{"version": 1, "items": st.Items})
}

func NewApprovalID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return "ap" + hex.EncodeToString(b)
}

// ExpireLocked settles requests past their time and forgets old settled
// ones; it returns the ones that just expired.
func (st *ApprovalStore) ExpireLocked() (expired []*Approval) {
	now := st.Now()
	keep := st.Items[:0]
	for _, a := range st.Items {
		if a.State == ApPending && !now.Before(a.ExpiresAt) {
			a.State, a.DecidedAt = ApExpired, &now
			expired = append(expired, a)
		}
		if a.State != ApPending && a.DecidedAt != nil && now.Sub(*a.DecidedAt) > approvalKeep {
			continue
		}
		keep = append(keep, a)
	}
	st.Items = keep
	return expired
}

func (st *ApprovalStore) Find(id string) *Approval {
	for _, a := range st.Items {
		if a.ID == id {
			return a
		}
	}
	return nil
}

type ApprovalView struct {
	ID          string          `json:"id"`
	Action      string          `json:"action"`
	Host        string          `json:"host"`
	Subject     string          `json:"subject,omitempty"`
	RequestedBy string          `json:"requested_by,omitempty"`
	State       string          `json:"state"`
	ExpiresAt   time.Time       `json:"expires_at"`
	DecidedAt   *time.Time      `json:"decided_at,omitempty"`
	Todo        string          `json:"todo,omitempty"`
	Request     json.RawMessage `json:"request"`
	Note        string          `json:"note,omitempty"`
}

func (a *Approval) View() ApprovalView {
	return ApprovalView{ID: a.ID, Action: a.Action, Host: a.Host, Subject: a.Subject, RequestedBy: a.RequestedBy, State: a.State,
		ExpiresAt: a.ExpiresAt, DecidedAt: a.DecidedAt, Todo: a.TodoID, Request: a.Request, Note: a.Note}
}

func RemoveApproval(in []*Approval, id string) []*Approval {
	out := in[:0]
	for _, a := range in {
		if a.ID != id {
			out = append(out, a)
		}
	}
	return out
}
