package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

const purposeSettingsJSON = `{"host":"wk1","settings":{"default_kind":"claude","kinds":{"claude":{"model":"sonnet","purposes":{"research":{"model":"opus"}},"pin":{"model":"big","until":"2099-01-01T00:00:00Z"}}},"rev":2},
 "effective":{"default_kind":"claude","default_source":"setting","allowed_kinds":[],"allowed_source":"none"},
 "installed_kinds":["claude"],"launch":{"enabled":true}}`

// set keeps a kind's purpose map and pin when another flag changes it, and
// the purpose flags merge into what is there.
func TestSettingsPurposeModels(t *testing.T) {
	e, out, _, reqs := peerEnv(t, map[string]string{"COMEBYE_LOGIN": "me@example.com"}, map[string]answer{
		"GET /api/settings": {200, purposeSettingsJSON},
		"PUT /api/settings": {200, purposeSettingsJSON},
	})
	if code := run(e, "settings"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"claude:", "sonnet", "pinned to big until 2099-01-01 00:00 UTC", "for research: opus"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	type sentBody struct {
		Kinds map[string]apiKindConf `json:"kinds"`
	}
	if code := run(e, "settings", "set", "--model", "claude=haiku"); code != 0 {
		t.Fatalf("exit %d %s", code, out)
	}
	var sent sentBody
	json.Unmarshal([]byte((*reqs)[len(*reqs)-1].body), &sent)
	if k := sent.Kinds["claude"]; k.Model != "haiku" || k.Purposes["research"].Model != "opus" || k.Pin == nil || k.Pin.Model != "big" {
		t.Fatalf("--model dropped the map: %+v", k)
	}
	if code := run(e, "settings", "set", "--purpose-model", "claude:work=sonnet", "--pin", "claude=", "--purpose-model", "claude:research="); code != 0 {
		t.Fatalf("exit %d %s", code, out)
	}
	sent = sentBody{}
	json.Unmarshal([]byte((*reqs)[len(*reqs)-1].body), &sent)
	if k := sent.Kinds["claude"]; k.Purposes["work"].Model != "sonnet" || k.Purposes["research"].Model != "" || k.Pin != nil || k.Model != "sonnet" {
		t.Fatalf("purpose flags: %+v", k)
	}
	if code := run(e, "settings", "set", "--pin", "claude=big", "--pin-until", "2030-06-01"); code != 0 {
		t.Fatalf("exit %d %s", code, out)
	}
	sent = sentBody{}
	json.Unmarshal([]byte((*reqs)[len(*reqs)-1].body), &sent)
	if p := sent.Kinds["claude"].Pin; p == nil || p.Until == nil || p.Until.Format("2006-01-02") != "2030-06-02" {
		t.Fatalf("pin until: %+v", p)
	}
	if code := run(e, "settings", "clear", "--field", "purposes"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	sent = sentBody{}
	json.Unmarshal([]byte((*reqs)[len(*reqs)-1].body), &sent)
	if k := sent.Kinds["claude"]; len(k.Purposes) != 0 || k.Pin == nil || k.Model != "sonnet" {
		t.Fatalf("clear purposes: %+v", k)
	}
	for _, args := range [][]string{
		{"settings", "set", "--purpose-model", "research=opus"},
		{"settings", "set", "--pin-until", "72h"},
		{"settings", "set", "--pin", "claude=x", "--pin-until", "soon"},
	} {
		if code := run(e, args...); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}
