package pimodels

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const prov = "gw"

// models builds a models.json with prov's list holding entries, plus an
// untouched "other" provider.
func models(entries ...string) string {
	return `{
  "providers": {
    "other": {"baseUrl": "http://other.invalid/v1", "models": [{"id": "x", "name": "X"}]},
    "gw": {"baseUrl": "http://gw.invalid/v1", "api": "openai-completions", "apiKey": "GW_KEY", "models": [` + strings.Join(entries, ",") + `]}
  },
  "extra": {"keep": true}
}`
}

const settingsA = `{"defaultProvider": "gw", "defaultModel": "a"}`

func TestRebuild(t *testing.T) {
	many := make([]string, 60)
	for i := range many {
		many[i] = fmt.Sprintf("m%02d", i)
	}
	tests := []struct {
		name     string
		models   string
		settings string
		allowed  []string

		changed, empty, defNotAllowed bool
		want                          []string // ids after
		added, removed, skipped       []string
	}{
		{name: "same list unchanged", models: models(`{"id":"a"}`, `{"id":"b"}`), settings: settingsA,
			allowed: []string{"b", "a"}, want: []string{"a", "b"}},
		{name: "new ids added sorted after kept", models: models(`{"id":"a"}`, `{"id":"b"}`), settings: settingsA,
			allowed: []string{"z", "a", "c", "b"}, changed: true, want: []string{"a", "b", "c", "z"}, added: []string{"c", "z"}},
		{name: "dropped id removed", models: models(`{"id":"a"}`, `{"id":"b"}`, `{"id":"c"}`), settings: settingsA,
			allowed: []string{"a", "c"}, changed: true, want: []string{"a", "c"}, removed: []string{"b"}},
		{name: "default moved first", models: models(`{"id":"b"}`, `{"id":"a"}`), settings: settingsA,
			allowed: []string{"a", "b"}, changed: true, want: []string{"a", "b"}},
		{name: "new default added first", models: models(`{"id":"b"}`), settings: settingsA,
			allowed: []string{"a", "b"}, changed: true, want: []string{"a", "b"}, added: []string{"a"}},
		{name: "default not allowed kept first", models: models(`{"id":"a"}`, `{"id":"b"}`), settings: settingsA,
			allowed: []string{"b", "c"}, changed: true, defNotAllowed: true, want: []string{"a", "b", "c"}, added: []string{"c"}},
		{name: "default of another provider ignored", models: models(`{"id":"b"}`, `{"id":"a"}`),
			settings: `{"defaultProvider": "other", "defaultModel": "a"}`,
			allowed:  []string{"a", "b"}, want: []string{"b", "a"}},
		{name: "no settings", models: models(`{"id":"b"}`, `{"id":"a"}`), allowed: []string{"a", "b", "c"},
			changed: true, want: []string{"b", "a", "c"}, added: []string{"c"}},
		{name: "unreadable settings", models: models(`{"id":"b"}`), settings: `{not json`, allowed: []string{"b"},
			want: []string{"b"}},
		{name: "empty allowed unchanged", models: models(`{"id":"a"}`, `{"id":"b"}`), settings: settingsA,
			empty: true, want: []string{"a", "b"}},
		{name: "all ids bad names unchanged", models: models(`{"id":"a"}`), settings: settingsA,
			allowed: []string{"$(rm -rf ~)", "-x", ""}, empty: true, want: []string{"a"}, skipped: []string{"$(rm -rf ~)", "-x", ""}},
		{name: "bad names skipped", models: models(`{"id":"a"}`), settings: settingsA,
			allowed: []string{"a", "b c", "ok/sub@v1:2"}, changed: true, want: []string{"a", "ok/sub@v1:2"},
			added: []string{"ok/sub@v1:2"}, skipped: []string{"b c"}},
		{name: "duplicate allowed ids", models: models(`{"id":"a"}`), settings: settingsA,
			allowed: []string{"b", "b", "a"}, changed: true, want: []string{"a", "b"}, added: []string{"b"}},
		{name: "duplicate entries collapsed", models: models(`{"id":"a"}`, `{"id":"a","name":"second"}`), settings: settingsA,
			allowed: []string{"a"}, changed: true, want: []string{"a"}},
		{name: "empty models list filled", models: models(), settings: settingsA,
			allowed: []string{"b", "a"}, changed: true, want: []string{"a", "b"}, added: []string{"a", "b"}},
		{name: "capped", models: models(`{"id":"m59"}`), allowed: many, changed: true,
			want: append([]string{"m59"}, many[:MaxModels-1]...), added: many[:MaxModels-1], skipped: many[MaxModels-1 : 59]},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var settings []byte
			if tc.settings != "" {
				settings = []byte(tc.settings)
			}
			out, res, err := Rebuild([]byte(tc.models), settings, prov, tc.allowed)
			if err != nil {
				t.Fatal(err)
			}
			if res.Changed != tc.changed || res.Empty != tc.empty || res.DefaultNotAllowed != tc.defNotAllowed {
				t.Errorf("changed/empty/defNotAllowed = %v/%v/%v, want %v/%v/%v",
					res.Changed, res.Empty, res.DefaultNotAllowed, tc.changed, tc.empty, tc.defNotAllowed)
			}
			if (out != nil) != tc.changed {
				t.Errorf("out = %q, changed %v", out, tc.changed)
			}
			eq := func(what string, got, want []string) {
				if len(got) == 0 && len(want) == 0 {
					return
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s = %q, want %q", what, got, want)
				}
			}
			eq("models", res.Models, tc.want)
			eq("added", res.Added, tc.added)
			eq("removed", res.Removed, tc.removed)
			eq("skipped", res.Skipped, tc.skipped)
			if out != nil {
				eq("file ids", fileIDs(t, out), tc.want)
				checkUntouched(t, []byte(tc.models), out)
			}
		})
	}
}

// fileIDs are the ids of prov's models in a models.json.
func fileIDs(t *testing.T, b []byte) []string {
	t.Helper()
	var f struct {
		Providers map[string]struct {
			Models []struct{ ID string } `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	var ids []string
	for _, m := range f.Providers[prov].Models {
		ids = append(ids, m.ID)
	}
	return ids
}

// checkUntouched: apart from prov's models, before and after decode equal.
func checkUntouched(t *testing.T, before, after []byte) {
	t.Helper()
	strip := func(b []byte) map[string]any {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		delete(m["providers"].(map[string]any)[prov].(map[string]any), "models")
		return m
	}
	if a, b := strip(before), strip(after); !reflect.DeepEqual(a, b) {
		t.Errorf("rest of the file changed:\n%v\n%v", a, b)
	}
}

func TestRebuildErrors(t *testing.T) {
	tests := []struct {
		name, models string
		noProvider   bool
	}{
		{name: "not json", models: `{`},
		{name: "not an object", models: `[1]`},
		{name: "null", models: `null`},
		{name: "no providers", models: `{"x":1}`, noProvider: true},
		{name: "providers not an object", models: `{"providers":[]}`},
		{name: "provider missing", models: `{"providers":{"other":{"models":[]}}}`, noProvider: true},
		{name: "provider not an object", models: `{"providers":{"gw":"x"}}`},
		{name: "models not a list", models: `{"providers":{"gw":{"models":{}}}}`},
		{name: "entry not an object", models: `{"providers":{"gw":{"models":["a"]}}}`},
		{name: "entry without id", models: `{"providers":{"gw":{"models":[{"name":"a"}]}}}`},
		{name: "entry with numeric id", models: `{"providers":{"gw":{"models":[{"id":3}]}}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := Rebuild([]byte(tc.models), nil, prov, []string{"a"})
			if err == nil || out != nil {
				t.Fatalf("got %q, %v; want an error", out, err)
			}
			if errors.Is(err, ErrNoProvider) != tc.noProvider {
				t.Errorf("err = %v, ErrNoProvider %v", err, tc.noProvider)
			}
		})
	}
	// A provider with no models list (or null) is an empty list, not an error.
	for _, m := range []string{`{"providers":{"gw":{}}}`, `{"providers":{"gw":{"models":null}}}`} {
		out, res, err := Rebuild([]byte(m), nil, prov, []string{"a"})
		if err != nil || !res.Changed || !reflect.DeepEqual(fileIDs(t, out), []string{"a"}) {
			t.Errorf("%s: %q %+v %v", m, out, res, err)
		}
	}
}

// TestRebuildGolden rebuilds realistic files and compares the bytes with
// testdata/<case>.golden.json.
func TestRebuildGolden(t *testing.T) {
	// What provisioning writes today (tools/worker piConfigFiles), merged
	// into a file that also has a hand-added provider.
	provisioned := `{"providers":{"local":{"baseUrl":"http://local.invalid:11434/v1","api":"openai-completions","apiKey":"none","models":[{"id":"qwen3:8b","contextWindow":32768}]},` +
		`"homelab-gateway":{"baseUrl":"https://gateway.invalid/v1","api":"openai-completions","models":[{"id":"glm-5-3"},{"id":"old-model","name":"Old","reasoning":true,"contextWindow":131072}]}}}`
	settings := `{"defaultProvider":"homelab-gateway","defaultModel":"glm-5-3","defaultThinkingLevel":"medium"}`
	cases := []struct {
		name    string
		allowed []string
	}{
		{"add-and-drop", []string{"qwen-3-6", "glm-5-3", "kimi-k2-7"}},
		{"keep-metadata", []string{"old-model", "glm-5-3", "deepseek-v4"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, res, err := Rebuild([]byte(provisioned), []byte(settings), "homelab-gateway", tc.allowed)
			if err != nil || !res.Changed {
				t.Fatalf("%+v %v", res, err)
			}
			path := filepath.Join("testdata", tc.name+".golden.json")
			if *update {
				if err := os.WriteFile(path, out, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != string(want) {
				t.Errorf("%s differs (run go test -update to rewrite):\n%s", path, out)
			}
			// Rebuilding the result again changes nothing.
			if again, res2, err := Rebuild(out, []byte(settings), "homelab-gateway", tc.allowed); err != nil || res2.Changed || again != nil {
				t.Errorf("second rebuild: %+v %v", res2, err)
			}
		})
	}
}
