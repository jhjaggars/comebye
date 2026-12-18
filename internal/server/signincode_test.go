package server

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

// Regression (2026-12-18): the user ran /login on a Claude agent from the
// app, opened the link, signed in and pasted the code into the chat box. The
// prompt guard saw Claude's "Paste code here if prompted" screen as a setup
// screen and refused every text with dialog_open, forced or not, and the app
// offers no "Send anyway" for dialog_open: the code could never reach the
// pane. The code the screen asks for, from the user, is typed into it.

func signinScreen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../dialog/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const testSigninCode = "Ab3_dE-f9.x~Yz#st4te"

func TestSigninCodeFromTheUserIsTyped(t *testing.T) {
	s, fh, _ := coordServer(t)
	showScreen(fh, "w1:p1", signinScreen(t, "claude_setup_paste_code.txt"))
	w := do(s, "POST", "/api/agents/coordinator/prompt", userHdr, `{"text":"  `+testSigninCode+`\n"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("code at the sign-in screen = %d %s, want 200", w.Code, w.Body)
	}
	st := fh.call("pane.send_text")
	if st == nil || st.Params["pane_id"] != "w1:p1" || st.Params["text"] != testSigninCode {
		t.Fatalf("send_text = %+v, want the trimmed code typed into w1:p1", st)
	}
	k := fh.call("agent.send_keys")
	if k == nil || k.Params["target"] != "w1:p1" || len(k.Params["keys"].([]any)) != 1 || k.Params["keys"].([]any)[0] != "enter" {
		t.Fatalf("send_keys = %+v, want enter on w1:p1", k)
	}
	if fh.call("agent.prompt") != nil {
		t.Fatal("the code went through agent.prompt (herdr refuses a blocked agent's prompt)")
	}
	if strings.Contains(w.Body.String(), testSigninCode) {
		t.Fatal("the answer echoes the code")
	}
}

func TestSigninScreenRefusesOtherText(t *testing.T) {
	s, fh, _ := coordServer(t)
	showScreen(fh, "w1:p1", signinScreen(t, "claude_setup_paste_code.txt"))
	// Not a code: a sentence would be typed into the code field.
	w := do(s, "POST", "/api/agents/coordinator/prompt", userHdr, `{"text":"please carry on","force":true}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "signin_code") {
		t.Fatalf("sentence at the sign-in screen = %d %s, want 409 signin_code", w.Code, w.Body)
	}
	// An agent's prompt is not a code the user pasted.
	w = do(s, "POST", "/api/agents/coordinator/prompt", agentHdr("w2:p1"), `{"text":"`+testSigninCode+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "dialog_open") {
		t.Fatalf("agent's text at the sign-in screen = %d %s, want 409 dialog_open", w.Code, w.Body)
	}
	if fh.call("pane.send_text") != nil || fh.call("agent.prompt") != nil {
		t.Fatal("text was typed into the sign-in screen")
	}
	// Another setup screen (the login method) still refuses a code-shaped word.
	showScreen(fh, "w1:p1", signinScreen(t, "claude_setup_login.txt"))
	w = do(s, "POST", "/api/agents/coordinator/prompt", userHdr, `{"text":"`+testSigninCode+`"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "dialog_open") || fh.call("pane.send_text") != nil {
		t.Fatalf("code at the login-method screen = %d %s, want 409 dialog_open", w.Code, w.Body)
	}
}

func TestDialogReportsTheSigninLink(t *testing.T) {
	s, fh, _ := coordServer(t)
	showScreen(fh, "w1:p1", signinScreen(t, "claude_setup_paste_code.txt"))
	w := do(s, "GET", "/api/agents/coordinator/dialog", userHdr, "")
	var got struct {
		Signin *struct {
			URL string `json:"url"`
		} `json:"signin"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK || got.Signin == nil || got.Signin.URL != "https://claude.ai/oauth/authorize?code=true&client_id=EXAMPLE&state=EXAMPLE" {
		t.Fatalf("dialog = %d %s, want the sign-in link", w.Code, w.Body)
	}
	// A link Claude wraps over several lines is joined whole.
	wrapped := strings.Replace(signinScreen(t, "claude_setup_paste_code.txt"), "?code=true&client_id=EX", "?code=true&cli\nent_id=EX", 1)
	showScreen(fh, "w1:p1", wrapped)
	w = do(s, "GET", "/api/agents/coordinator/dialog", userHdr, "")
	got.Signin = nil
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Signin == nil || got.Signin.URL != "https://claude.ai/oauth/authorize?code=true&client_id=EXAMPLE&state=EXAMPLE" {
		t.Fatalf("wrapped link: dialog = %s", w.Body)
	}
	// Any other screen carries no link.
	showScreen(fh, "w1:p1", "● Done.\n\n❯ \n")
	if w = do(s, "GET", "/api/agents/coordinator/dialog", userHdr, ""); strings.Contains(w.Body.String(), "signin") {
		t.Fatalf("idle screen: dialog = %s", w.Body)
	}
}
