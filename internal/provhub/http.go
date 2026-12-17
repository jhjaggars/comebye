package provhub

import (
	"encoding/json"
	"net/http"

	"github.com/jhjaggars/comebye/internal/textclip"
)

// The server's JSON answers, as the routes here write them (the same as
// internal/server's).

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func relErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSONStatus(w, status, map[string]string{"code": code, "message": msg})
}

func oneLine(s string, n int) string { return textclip.OneLine(s, n) }
