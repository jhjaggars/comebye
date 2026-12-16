package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

// ---- peer ----

// peerLogin is who the user-only calls are made as: --login, else, in the
// user's own terminal (no herdr pane), COMEBYE_LOGIN or the first of the
// server's allowlist (COMEBYE_TS_ALLOW_LOGIN) when this shell has it. Inside
// a pane only --login counts: those defaults are the user's terminal's, and
// an agent's pane inherits them.
func peerLogin(e *Env, flagVal string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v
	}
	if e.Getenv("HERDR_PANE_ID") != "" {
		return ""
	}
	if v := strings.TrimSpace(e.Getenv("COMEBYE_LOGIN")); v != "" {
		return v
	}
	first, _, _ := strings.Cut(e.Getenv("COMEBYE_TS_ALLOW_LOGIN"), ",")
	return strings.TrimSpace(first)
}

type apiPeer struct {
	Name    string     `json:"name"`
	URLs    []string   `json:"urls"`
	Source  string     `json:"source"`
	AddedBy string     `json:"added_by"`
	AddedAt *time.Time `json:"added_at"`
	Tag     string     `json:"tag"`
	Status  string     `json:"status"`
	Error   string     `json:"error"`
	Class   string     `json:"class"`
	Agents  int        `json:"agents"`
	Version string     `json:"version"`

	VersionMismatch bool   `json:"version_mismatch"`
	VersionSkew     string `json:"version_skew"` // "newer", "older" or "differs" (version.SkewOf)
}

// peerOpts are peer's flags (peerSpec.flags binds them).
type peerOpts struct {
	asJSON     bool
	login, tag string
	out        outOpts
}

func (o *peerOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.login, "login", "", "the Tailscale login to act as (one of the hub's -ts-allow-login; default $COMEBYE_LOGIN, else the first of $COMEBYE_TS_ALLOW_LOGIN)")
	fs.StringVar(&o.tag, "tag", "", "add: the tailnet tag the peer is expected to carry (tag:worker); recorded only")
	o.out.bindOut(fs)
}

// peerList is peer list's items: the hub's peers (peerView in
// internal/server/peers.go).
var peerList = &listSpec{
	cmd:      "peer list",
	noun:     "peers",
	defaults: []string{"name", "status", "agents", "version", "version_mismatch", "source"},
	fields:   []string{"name", "status", "agents", "version", "source", "urls", "added_by", "added_at", "tag", "error", "class", "version_mismatch", "version_skew"},
	extras:   []string{"version"},
	next:     []string{"`comebye peer show NAME` prints one peer with its agent kinds, models and settings"},
}

var peerSpec = &cmdSpec{
	name:         "peer",
	flags:        func(fs *flag.FlagSet) { new(peerOpts).bind(fs) },
	summary:      "(hub, the user's alone) the hub's peers: list them with their status and version, add one live, or remove a dynamic one; peers set with -peers are listed but only changed by editing the hub's environment",
	common:       []string{"json", "login"},
	placeholders: map[string]string{"login": "LOGIN", "tag": "TAG", "fields": "a,b|all", "limit": "N"},
	examples: []string{
		`comebye peer list --login you@example.com`,
		`comebye peer add myhost https://myhost.example.ts.net --login you@example.com`,
		`comebye peer remove myhost --login you@example.com`,
	},
	verbs: []verbSpec{
		{name: "list", summary: "every peer with its status, agents and version", flags: []string{"fields", "limit", "full"}, list: peerList,
			examples: []string{`comebye peer list --login you@example.com`}},
		{name: "show", args: "NAME", summary: "one peer",
			examples: []string{`comebye peer show myhost --login you@example.com`}},
		{name: "add", args: "NAME URL[|URL...]", summary: "add a peer live (a dynamic one)", flags: []string{"tag"},
			examples: []string{`comebye peer add myhost https://myhost.example.ts.net --tag tag:worker --login you@example.com`}},
		{name: "remove", args: "NAME", summary: "remove a dynamic peer",
			examples: []string{`comebye peer remove myhost --login you@example.com`}},
	},
}

func cmdPeer(e *Env, args []string) error {
	var o peerOpts
	fs := flag.NewFlagSet("peer", flag.ContinueOnError)
	o.bind(fs)
	v, rest, err := parseVerb(e, peerSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, login := &o.asJSON, &o.login
	tag := &o.tag
	pos := append([]string{v.name}, rest...)
	c, err := newClient(e)
	if err != nil {
		return err
	}
	// The registry is the user's alone: an agent token is refused, so the
	// calls go out as the user's Tailscale login instead.
	c.user = peerLogin(e, *login)
	if c.user == "" {
		return usageErr("peer needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN); it must be one of the hub's -ts-allow-login")
	}
	switch pos[0] {
	case "list":
		if len(pos) != 1 {
			return usageErr("peer list takes no arguments")
		}
		o.out.asJSON = *asJSON
		if err := o.out.check(); err != nil {
			return err
		}
		data, err := c.raw("GET", "/api/peers", nil, nil)
		if err != nil {
			return err
		}
		var r struct {
			Peers   []apiPeer `json:"peers"`
			Version string    `json:"version"`
		}
		var raw struct {
			Peers []json.RawMessage `json:"peers"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return fmt.Errorf("unexpected answer: %v", err)
		}
		l := listOut[apiPeer]{items: r.Peers, extra: map[string]any{"version": r.Version}, searched: "are known to the hub",
			hints: []string{"`comebye peer add NAME https://NAME.tailnet.ts.net` adds one"}}
		if json.Unmarshal(data, &raw) == nil && len(raw.Peers) == len(r.Peers) {
			l.raw = raw.Peers
		}
		return emitList(e, &o.out, peerList, l, func(peers []apiPeer, total string) error {
			return printPeers(e, c, &o.out, r.Version, peers, total)
		})
	case "show":
		if len(pos) != 2 {
			return usageErr("want peer show NAME")
		}
		return peerShow(e, c, pos[1], *asJSON)
	case "add":
		if len(pos) != 3 {
			return usageErr("want peer add NAME URL[|URL...]")
		}
		var urls []string
		for _, u := range strings.Split(pos[2], "|") {
			if u = strings.TrimSpace(u); u != "" {
				urls = append(urls, u)
			}
		}
		data, err := gatedRaw(e, c, "POST", "/api/peers", nil, map[string]any{"name": pos[1], "urls": urls, "tag": *tag})
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		fmt.Fprintf(e.Stdout, "Peer %s added at %s; the hub is connecting to it now (`comebye peer list` shows its status).\n", pos[1], strings.Join(urls, " | "))
		return nil
	case "remove":
		if len(pos) != 2 {
			return usageErr("want peer remove NAME")
		}
		if _, err := gatedRaw(e, c, "DELETE", "/api/peers/"+url.PathEscape(pos[1]), nil, nil); err != nil {
			return err
		}
		if *asJSON {
			return jsonOut(e, map[string]any{"removed": pos[1]})
		}
		fmt.Fprintf(e.Stdout, "Peer %s removed.\n", pos[1])
		return nil
	}
	return usageErr("unknown peer command %q (want list, show, add or remove)", pos[0])
}

// peerDefaults reads each reachable peer's settings, in parallel, for the
// DEFAULT column: "-" no default set, "?" the peer did not answer (down, or
// too old to have settings).
func peerDefaults(c *client, peers []apiPeer) map[string]string {
	out := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, p := range peers {
		if p.Status != "ok" {
			mu.Lock()
			out[p.Name] = "?"
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			label := defaultLabel(fetchSettings(c, name))
			mu.Lock()
			out[name] = label
			mu.Unlock()
		}(p.Name)
	}
	wg.Wait()
	return out
}

// peerShow prints one peer: how the hub sees it, and what it can start.
func peerShow(e *Env, c *client, name string, asJSON bool) error {
	data, err := c.raw("GET", "/api/peers", nil, nil)
	if err != nil {
		return err
	}
	var r struct {
		Peers   []apiPeer `json:"peers"`
		Version string    `json:"version"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("unexpected answer: %v", err)
	}
	var p *apiPeer
	for i := range r.Peers {
		if r.Peers[i].Name == name {
			p = &r.Peers[i]
		}
	}
	if p == nil {
		return fmt.Errorf("no peer named %s; `comebye peer list` lists them", name)
	}
	var set *apiSettings
	var catalogs []apiCatalog
	if p.Status == "ok" {
		set = fetchSettings(c, name)
		var m struct {
			Catalogs []apiCatalog `json:"catalogs"`
		}
		if c.call("GET", "/api/hosts/"+url.PathEscape(name)+"/models", nil, nil, &m) == nil {
			catalogs = m.Catalogs
		}
	}
	if asJSON {
		return jsonOut(e, map[string]any{"peer": p, "settings": set, "models": catalogs, "hub_version": r.Version})
	}
	w := e.Stdout
	ver := dash(p.Version)
	if p.VersionMismatch {
		ver += " (" + skewText(p.VersionSkew, r.Version) + ")"
	}
	fmt.Fprintf(w, "Peer %s (%s)\n  status:   %s, %d agents\n  version:  %s\n  address:  %s\n", p.Name, p.Source, p.Status, p.Agents, ver, strings.Join(p.URLs, " | "))
	if p.Error != "" {
		fmt.Fprintf(w, "  error:    %s\n", p.Error)
	}
	switch {
	case p.Status != "ok":
		fmt.Fprintln(w, "  (settings and models are read from the peer itself, which is not answering)")
	case set == nil:
		fmt.Fprintln(w, "  settings: not available: this peer is too old to have host settings (upgrade it)")
	default:
		printSettings(e, *set)
	}
	for _, ct := range catalogs {
		def := "the agent's own default"
		if ct.Default != "" {
			def = ct.Default
		}
		fmt.Fprintf(w, "  %s models: %d (default %s)\n", ct.Kind, len(ct.Models), def)
	}
	return nil
}

// skewText says how a host's version stands against the hub's: newer or
// older when the two can be ordered, else that it differs. A hub too old to
// send the skew gives "", which reads as differs.
func skewText(skew, hubVersion string) string {
	switch skew {
	case "newer", "older":
		return skew + " than the hub's " + hubVersion
	}
	return "differs from the hub's " + hubVersion
}

// printPeers is peer list's table, then the peers that are down.
func printPeers(e *Env, c *client, o *outOpts, hubVersion string, peers []apiPeer, total string) error {
	if len(peers) == 0 {
		fmt.Fprintln(e.Stdout, total)
		return nil
	}
	tw := tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSOURCE\tSTATUS\tAGENTS\tVERSION\tDEFAULT\tADDRESS\tADDED")
	defaults := peerDefaults(c, peers)
	for _, p := range peers {
		ver := p.Version
		switch {
		case ver == "":
			ver = "unknown"
		case p.VersionMismatch:
			ver += " (" + skewText(p.VersionSkew, hubVersion) + ")"
		}
		added := "-"
		if p.AddedBy != "" || p.AddedAt != nil {
			added = strings.TrimSpace(p.AddedBy)
			if p.AddedAt != nil {
				added = strings.TrimSpace(added + " " + p.AddedAt.Format("2006-01-02"))
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", p.Name, p.Source, p.Status, p.Agents, ver, defaults[p.Name], o.cell(strings.Join(p.URLs, " | ")), added)
	}
	tw.Flush()
	fmt.Fprintln(e.Stdout, total)
	for _, p := range peers {
		if p.Status == "down" && p.Error != "" {
			fmt.Fprintf(e.Stdout, "peer %s is down: %s\n", p.Name, p.Error)
		}
	}
	return nil
}
