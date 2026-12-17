package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// A worker may send its report's decisions and its own view of the risk as
// structured fields beside the text (`comebye report --fields FILE`), so
// the hub need not read them from Markdown:
//
//	{
//	  "decisions": [ ... ],   // the form of `comebye todo set create`'s decisions
//	  "risk": {
//	    "undo":             {"level": "low", "why": "one line"},
//	    "blast_radius":     {"level": "medium", "why": "..."},
//	    "new_dependencies": {"level": "low", "why": "..."},
//	    "production":       {"level": "low", "why": "..."},
//	    "sensitive_data":   {"level": "low", "why": "..."}
//	  }
//	}
//
// Either part may be left out. "decisions": [] says there is nothing to
// decide. When decisions are sent as fields they win over the report's
// Markdown "Decisions for the user" section, which then only refers to
// them. The hub validates the decisions (internal/server, as a set's);
// ParseFields checks the rest.

// RiskLevels are a risk item's levels, lowest first.
var RiskLevels = []string{"low", "medium", "high"}

// RiskKinds are the risk part's items, in the order they are shown, with
// the words a chip uses for each.
var RiskKinds = []struct{ Key, Label string }{
	{"undo", "undo"},
	{"blast_radius", "blast radius"},
	{"new_dependencies", "new dependencies"},
	{"production", "production"},
	{"sensitive_data", "sensitive data"},
}

// RiskItem is one item of the risk part: a level and one line why.
type RiskItem struct {
	Level string `json:"level"`
	Why   string `json:"why"`
}

// Risk is the worker's own view of the risk of its work. It is the
// worker's word, not the hub's: whoever shows it says so.
type Risk struct {
	Undo            *RiskItem `json:"undo,omitempty"`
	BlastRadius     *RiskItem `json:"blast_radius,omitempty"`
	NewDependencies *RiskItem `json:"new_dependencies,omitempty"`
	Production      *RiskItem `json:"production,omitempty"`
	SensitiveData   *RiskItem `json:"sensitive_data,omitempty"`
}

// Item is the risk item with the key ("undo", "blast_radius", ...), nil
// when it is not there.
func (r *Risk) Item(key string) *RiskItem {
	if r == nil {
		return nil
	}
	switch key {
	case "undo":
		return r.Undo
	case "blast_radius":
		return r.BlastRadius
	case "new_dependencies":
		return r.NewDependencies
	case "production":
		return r.Production
	case "sensitive_data":
		return r.SensitiveData
	}
	return nil
}

// Fields are a report's structured fields.
type Fields struct {
	// Decisions is the JSON list of decisions as sent, in the form of
	// `comebye todo set create`'s; nil when the file has none (the
	// Markdown section is read then), "[]" when it says there are none.
	Decisions json.RawMessage `json:"decisions,omitempty"`
	Risk      *Risk           `json:"risk,omitempty"`
}

// HasDecisions says whether the fields carry the decisions (a list, maybe
// empty), so the Markdown section is not read.
func (f *Fields) HasDecisions() bool {
	return f != nil && len(bytes.TrimSpace(f.Decisions)) > 0 && !bytes.Equal(bytes.TrimSpace(f.Decisions), []byte("null"))
}

// riskWhyMax caps a risk item's why.
const riskWhyMax = 200

// ParseFields reads and checks a fields file: JSON, no unknown keys,
// decisions a list, and a risk part (when there is one) with every item,
// each one level of RiskLevels and a why of one line. It does not check
// the decisions themselves (the hub does, as a set's). The error says what
// to fix.
func ParseFields(data []byte) (*Fields, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f Fields
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("the fields file is not a JSON object of decisions and risk: %v", err)
	}
	if dec.More() {
		return nil, errors.New("the fields file has more than one JSON value")
	}
	if f.HasDecisions() {
		var list []json.RawMessage
		if err := json.Unmarshal(f.Decisions, &list); err != nil {
			return nil, errors.New(`"decisions" must be a list of decisions, in the form of comebye todo set create's`)
		}
	} else {
		f.Decisions = nil
	}
	if f.Risk != nil {
		if err := f.Risk.check(); err != nil {
			return nil, err
		}
	}
	if !f.HasDecisions() && f.Risk == nil {
		return nil, errors.New(`the fields file has neither "decisions" nor "risk"`)
	}
	return &f, nil
}

func (r *Risk) check() error {
	var missing []string
	for _, k := range RiskKinds {
		it := r.Item(k.Key)
		if it == nil {
			missing = append(missing, k.Key)
			continue
		}
		it.Level = strings.ToLower(strings.TrimSpace(it.Level))
		if !validLevel(it.Level) {
			return fmt.Errorf("risk %s: level is one of %s, got %q", k.Key, strings.Join(RiskLevels, ", "), it.Level)
		}
		it.Why = strings.Join(strings.Fields(it.Why), " ")
		if it.Why == "" {
			return fmt.Errorf("risk %s: say in one line why it is %s", k.Key, it.Level)
		}
		if r := []rune(it.Why); len(r) > riskWhyMax {
			return fmt.Errorf("risk %s: the why is one line of at most %d characters, got %d", k.Key, riskWhyMax, len(r))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the risk part lacks %s: give each of %s a level (low, medium or high) and one line why", strings.Join(missing, ", "), riskKeys())
	}
	return nil
}

func validLevel(l string) bool {
	for _, v := range RiskLevels {
		if l == v {
			return true
		}
	}
	return false
}

func riskKeys() string {
	var ks []string
	for _, k := range RiskKinds {
		ks = append(ks, k.Key)
	}
	return strings.Join(ks, ", ")
}
