package vocab

import "testing"

func TestIsJSONObject(t *testing.T) {
	refused := []string{
		`{"kind": "action", "text": "Run the migration", "detail": "Run:\n\n` + "```" + `sh\nmake migrate\n` + "```" + `\n"}`,
		"  {}\n",
		"{\n  \"a\": 1\n}\n",
	}
	for _, s := range refused {
		if !IsJSONObject(s) {
			t.Errorf("IsJSONObject(%q) = false, want true", s)
		}
	}
	passed := []string{
		"",
		"Plain **Markdown** with a {placeholder}.",
		"The config:\n\n```json\n{\"a\": 1}\n```\n",
		"```go\nfunc f() {\n}\n```",
		"{not json}",
		"{\"a\": 1} and then some words",
		"[1, 2, 3]",
		"\"a JSON string\"",
		"- item\n- {\"a\": 1}",
	}
	for _, s := range passed {
		if IsJSONObject(s) {
			t.Errorf("IsJSONObject(%q) = true, want false", s)
		}
	}
}
