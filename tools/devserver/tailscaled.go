package main

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
)

// devCap is the app capability the dev hub admits tagged nodes by (dev.sh --tagged).
const devCap = "example.com/cap/comebye-dev"

// serveTailscaled serves a fake tailscaled LocalAPI on a unix socket, for
// the dev hub's -ts-socket: WhoIs says every tailnet address is node, a
// tagged node (tag:worker) holding devCap. With node set to a peer's address
// host, a request to the hub carrying Serve's capability header and an
// X-Forwarded-For in 100.64.0.0/10 is that peer's tagged worker, so the
// rules for a tagged worker can be seen without a tailnet.
func serveTailscaled(sock, node string) error {
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /localapi/v0/whois", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"Node":   map[string]any{"Name": node + ".", "Tags": []string{"tag:worker"}},
			"CapMap": map[string]any{devCap: []any{}},
		})
	})
	return http.Serve(l, mux)
}
