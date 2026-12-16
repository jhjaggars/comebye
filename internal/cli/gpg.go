package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/gpgunlock"
	"github.com/jhjaggars/comebye/internal/passkey"
)

// gpgHost is this host's GPG unlock state. The lifetime is fixed at 8 hours;
// COMEBYE_GPG_LIFETIME (a Go duration) exists only so tests can shorten it.
func gpgHost(e *Env) *gpgunlock.Host {
	h := &gpgunlock.Host{Dir: StateDir(e.Getenv), GPG: &gpgunlock.GPG{}}
	if d, err := time.ParseDuration(e.Getenv("COMEBYE_GPG_LIFETIME")); err == nil && d > 0 {
		h.Lifetime = d
	}
	if e.Now != nil {
		h.Now = e.Now
	}
	return h
}

// gpgOpts are gpg's flags (gpgSpec.flags binds them).
type gpgOpts struct {
	key, host, answer, every, passkey, login string
	yes, json, force, once                   bool
}

func (o *gpgOpts) bind(fs *flag.FlagSet) {
	fs.StringVar(&o.key, "key", "", "setup: the GPG key's fingerprint (required)")
	fs.StringVar(&o.host, "host", "", "setup: this host's name (default: the hostname)")
	fs.StringVar(&o.passkey, "passkey", "", "setup on a host already set up: the passkey to add, by name or id (default: the one pinned passkey with no passphrase stored)")
	fs.BoolVar(&o.yes, "yes", false, "setup: pin the hub's passkeys without asking (you compared the fingerprints yourself); reset, remove-passkey: do not ask")
	fs.BoolVar(&o.json, "json", false, "machine-readable output")
	fs.BoolVar(&o.force, "force", false, "unlock: ask even when the key is already unlocked")
	fs.StringVar(&o.answer, "answer", "-", "complete: the answer's JSON: a file, or - for standard input")
	fs.BoolVar(&o.once, "once", false, "watch: ignored (watch is retired; kept so an old unit still starts)")
	fs.StringVar(&o.every, "every", "", "watch: ignored (watch is retired; kept so an old unit still starts)")
	fs.StringVar(&o.login, "login", "", "lock, reset, remove-passkey: as the user, which only the user may (from your own terminal, not an agent's pane; default $COMEBYE_LOGIN outside a herdr pane)")
}

var gpgSpec = &cmdSpec{
	name:         "gpg",
	summary:      "unlock this host's GPG key with a passkey (one that supports PRF): the passphrase is stored only encrypted under a key that exists after the passkey; the host checks the passkey itself against the ones pinned at setup; an unlock lasts a fixed 8 hours; this host only. A worker whose signed commit fails runs unlock",
	flags:        func(fs *flag.FlagSet) { new(gpgOpts).bind(fs) },
	placeholders: map[string]string{"key": "FINGERPRINT", "host": "NAME", "answer": "FILE|-", "every": "DURATION", "passkey": "NAME|ID"},
	examples: []string{
		`comebye gpg unlock`,
		`comebye gpg status --json`,
		`comebye gpg setup --key 0123456789ABCDEF0123456789ABCDEF01234567`,
	},
	verbs: []verbSpec{
		{name: "setup", args: "--key FINGERPRINT", summary: "configure gpg-agent, show the hub's passkeys with fingerprints computed here and pin them once you say they match the app; on a host already set up, file an \"Add passkey\" item instead: type the passphrase once more and approve with the new passkey", flags: []string{"key", "host", "passkey", "yes"},
			examples: []string{`comebye gpg setup --key 0123456789ABCDEF0123456789ABCDEF01234567`, `comebye gpg setup --key 0123456789ABCDEF0123456789ABCDEF01234567 --passkey "Security key"`}},
		{name: "status", summary: "locked or unlocked (and until when), the key and the pinned passkeys", flags: []string{"json"},
			examples: []string{`comebye gpg status`, `comebye gpg status --json`}},
		{name: "unlock", summary: "file one passkey request with the hub (one per host: a request still waiting is reused); approve it in the app, then retry the commit", flags: []string{"force", "json"},
			examples: []string{`comebye gpg unlock`}},
		{name: "lock", summary: "forget the passphrase now (the user's alone: asks the local Comebye first)", flags: []string{"login"},
			examples: []string{`comebye gpg lock`}},
		{name: "remove-passkey", args: "NAME|ID", summary: "stop this host trusting one passkey: delete its stored passphrase blob and unpin it (the hub's list is not changed; the last passkey that unlocks is refused, use reset)", flags: []string{"yes", "login"},
			examples: []string{`comebye gpg remove-passkey "Security key" --yes`}},
		{name: "reset", summary: "delete the stored passphrase blob, the pinned passkeys and the host key, and lock GPG", flags: []string{"yes", "login"},
			examples: []string{`comebye gpg reset --yes`}},
		{name: "complete", args: "REQUEST_ID", summary: "hand the host the app's answer to a request (the hub's relay runs it) and unlock if it checks out", flags: []string{"answer"},
			examples: []string{`comebye gpg complete r0123456789 --answer answer.json`}},
		{name: "watch", summary: "retired: the comebye server runs the GPG watcher itself (-gpg-watch); prints how to remove the old service", flags: []string{"once", "every"},
			examples: []string{`comebye gpg watch`}},
	},
}

// cmdGPG is `comebye gpg setup|status|unlock|lock|remove-passkey|reset|complete|watch`.
func cmdGPG(e *Env, args []string) error {
	var o gpgOpts
	fs := flag.NewFlagSet("gpg", flag.ContinueOnError)
	o.bind(fs)
	v, pos, err := parseVerb(e, gpgSpec, fs, args)
	if err != nil {
		return err
	}
	run := map[string]func(*Env, *gpgOpts, []string) error{
		"setup": gpgSetup, "status": gpgStatus, "unlock": gpgUnlock, "complete": gpgComplete,
		"lock": gpgLock, "remove-passkey": gpgRemovePasskey, "reset": gpgReset, "watch": gpgWatch,
	}[v.name]
	return run(e, &o, pos)
}

func needGPG(h *gpgunlock.Host) error {
	if !h.GPG.Available() {
		return errors.New("gpg, gpg-connect-agent and gpgconf are needed on this host")
	}
	return nil
}

type hubPasskeys struct {
	RPID     string `json:"rp_id"`
	Passkeys []struct {
		ID          string     `json:"id"`
		Name        string     `json:"name"`
		PublicKey   string     `json:"public_key"`
		Fingerprint string     `json:"fingerprint"`
		CreatedAt   time.Time  `json:"created_at"`
		LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	} `json:"passkeys"`
}

// gpgSetup: configure the agent, find the key's signing keygrips, show the
// hub's passkeys with fingerprints computed here, and pin them once the user
// says they match what the app shows. The hub's list is never trusted later.
func gpgSetup(e *Env, o *gpgOpts, pos []string) error {
	key, host, yes := &o.key, &o.host, &o.yes
	var err error
	if len(pos) > 0 || *key == "" {
		return usageErr("usage: comebye gpg setup --key FINGERPRINT [--host NAME] [--passkey NAME|ID] [--yes]")
	}
	h := gpgHost(e)
	if err := needGPG(h); err != nil {
		return err
	}
	name := *host
	if name == "" {
		if name, err = e.Hostname(); err != nil {
			return err
		}
		name = strings.ToLower(strings.SplitN(name, ".", 2)[0])
	}
	grips, err := h.GPG.Keygrips(*key)
	if err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	var hp hubPasskeys
	if err := c.call("GET", "/api/passkeys", nil, nil, &hp); err != nil {
		return err
	}
	if len(hp.Passkeys) == 0 || hp.RPID == "" {
		return errors.New("the hub has no passkey yet: add one in the app (Settings, Passkeys), then run setup again")
	}
	fmt.Fprintf(e.Stdout, "The hub's passkeys, for %s:\n", hp.RPID)
	pinned := gpgunlock.Pinned{RPID: hp.RPID}
	for _, p := range hp.Passkeys {
		fp := passkey.Fingerprint(p.PublicKey) // computed here, not the hub's word
		if fp == "" {
			return fmt.Errorf("passkey %q has an unreadable key", p.Name)
		}
		if _, err := passkey.ParsePublicKey(p.PublicKey); err != nil {
			return fmt.Errorf("passkey %q: %v", p.Name, err)
		}
		fmt.Fprintf(e.Stdout, "  %-24s %s\n", p.Name, fp)
		pinned.Passkeys = append(pinned.Passkeys, gpgunlock.PinnedKey{ID: p.ID, Name: p.Name, PublicKey: p.PublicKey})
	}
	if !*yes {
		fmt.Fprint(e.Stdout, "Do these fingerprints match the app (Settings, Passkeys)? This host will trust only these. [y/N] ")
		line, _ := bufio.NewReader(e.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("not confirmed: nothing was changed")
		}
	}
	if err := h.GPG.ConfigureAgent(gpgLifetime(h)); err != nil {
		return err
	}
	if err := h.Setup(gpgunlock.Config{Host: name, FPR: *key, Keygrips: grips}, pinned); err != nil {
		return err
	}
	hfp, _ := h.HostFingerprint()
	fmt.Fprintf(e.Stdout, "Set up GPG unlock on %s for key %s (%d signing keygrip(s)).\nHost key fingerprint: %s\n", name, *key, len(grips), hfp)
	if h.HasBlob() {
		// Set up already: add a passkey. The "Add a passkey" to-do is the
		// set-up card again; only the passkey being added may answer it, and
		// the passphrase typed with it is stored under it alone.
		k, err := h.AddCandidate(o.passkey)
		if err != nil {
			return err
		}
		id, aid, err := gpgFileAdd(h, c, name, *key, k.ID)
		if err != nil {
			fmt.Fprintf(e.Stdout, "The add-passkey item could not be filed (%v). Run `comebye gpg setup` again to file it.\n", err)
			return nil
		}
		fmt.Fprintf(e.Stdout, "Filed \"Add a passkey to GPG unlock on %s\" in To do for passkey %s (approval %s, request %s). Open it in the app, check that the host key fingerprint above matches, type the passphrase once more and approve with that passkey. It waits %d minutes; `comebye gpg setup` files it again.\n", name, gpgKeyName(k), aid, id, int(gpgunlock.SetupTTL.Minutes()))
		return nil
	}
	if o.passkey != "" {
		return usageErr("--passkey is for adding a passkey to a host already set up; the first setup offers every pinned passkey")
	}
	// The "Set up GPG unlock" to-do: the app shows this fingerprint (computed
	// from the request's host key), takes the passphrase and asks for the passkey.
	id, aid, err := gpgFile(e, h, c, name, *key, false)
	if err != nil {
		fmt.Fprintf(e.Stdout, "The set-up item could not be filed (%v). Run `comebye gpg unlock` to file it again.\n", err)
		return nil
	}
	fmt.Fprintf(e.Stdout, "Filed \"Set up GPG unlock on %s\" in To do (approval %s, request %s). Open it in the app, check that the host key fingerprint above matches, type the passphrase and approve with your passkey. It waits %d minutes; `comebye gpg unlock` files it again.\n", name, aid, id, int(gpgunlock.SetupTTL.Minutes()))
	return nil
}

// gpgFile makes a request for this host and files it with the hub: a setup
// request (the passphrase is not stored yet) as action gpg-setup, otherwise
// gpg-unlock. It returns the request's id and the approval's.
func gpgFile(e *Env, h *gpgunlock.Host, c *client, host, fpr string, auto bool) (reqID, approvalID string, err error) {
	setup := !h.HasBlob()
	id, req, err := h.NewRequest(h.Pinned().RPID, setup)
	if err != nil {
		return "", "", err
	}
	action, subject := "gpg-unlock", "Unlock GPG key "+fpr
	if setup {
		action, subject = "gpg-setup", "Set up GPG unlock for key "+fpr
	}
	var out struct {
		Approval struct {
			ID string `json:"id"`
		} `json:"approval"`
		Snoozed bool      `json:"snoozed"`
		Until   time.Time `json:"until"`
	}
	body := map[string]any{"action": action, "host": host, "subject": subject, "request": json.RawMessage(req)}
	if auto {
		body["auto"] = true // the watcher: the hub may answer "snoozed" after a "Not now"
	}
	err = c.call("POST", "/api/approvals", nil, body, &out)
	if err == nil && out.Snoozed {
		h.DropPending(id)
		return id, "", &gpgunlock.SnoozedError{Until: out.Until}
	}
	if err == nil {
		// Remembered so a second ask (a worker's, the watcher's) does not
		// replace the request the user may have open.
		_ = h.RecordFiled(out.Approval.ID, id, setup)
	}
	return id, out.Approval.ID, err
}

// gpgFileAdd files an "Add a passkey" request: a setup request (the
// passphrase is typed once more) that names only the passkey being added.
// It is not recorded as the host's filed request: that record is the
// standing unlock item's, which the watcher keeps.
func gpgFileAdd(h *gpgunlock.Host, c *client, host, fpr, credID string) (reqID, approvalID string, err error) {
	id, req, err := h.NewAddRequest(h.Pinned().RPID, credID)
	if err != nil {
		return "", "", err
	}
	var out struct {
		Approval struct {
			ID string `json:"id"`
		} `json:"approval"`
	}
	body := map[string]any{"action": "gpg-add-passkey", "host": host, "subject": "Add a passkey to GPG unlock for key " + fpr, "request": json.RawMessage(req)}
	if err := c.call("POST", "/api/approvals", nil, body, &out); err != nil {
		h.DropPending(id)
		return id, "", err
	}
	return id, out.Approval.ID, nil
}

// gpgKeyName is how the CLI names a pinned passkey: its name, else its id.
func gpgKeyName(k gpgunlock.PinnedKey) string {
	if k.Name != "" {
		return fmt.Sprintf("%q", k.Name)
	}
	return k.ID
}

func gpgLifetime(h *gpgunlock.Host) time.Duration {
	if h.Lifetime > 0 {
		return h.Lifetime
	}
	return gpgunlock.DefaultLifetime
}

func gpgStatus(e *Env, o *gpgOpts, pos []string) error {
	asJSON := &o.json
	if len(pos) > 0 {
		return usageErr("unexpected argument %q", pos[0])
	}
	h := gpgHost(e)
	if err := needGPG(h); err != nil {
		return err
	}
	st, err := h.Status()
	if errors.Is(err, gpgunlock.ErrNotSetUp) {
		if *asJSON {
			return jsonOut(e, st)
		}
		fmt.Fprintln(e.Stdout, "GPG unlock is not set up on this host (comebye gpg setup --key FINGERPRINT).")
		return nil
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return jsonOut(e, st)
	}
	state := "locked"
	if !st.Locked {
		state = "unlocked"
		if st.UnlockedTo != nil {
			state += " until " + st.UnlockedTo.Local().Format("15:04")
		}
	}
	fmt.Fprintf(e.Stdout, "GPG on %s: %s\nkey %s, %d passkey(s) pinned, passphrase %s\n", st.Host, state, st.Key, st.Passkeys,
		map[bool]string{true: "stored (sealed)", false: "not stored yet"}[st.HasBlob])
	for _, k := range st.PasskeyBlobs {
		name := k.Name
		if name == "" {
			name = k.ID
		}
		has := "no passphrase stored for it"
		if k.HasBlob {
			has = "unlocks"
		}
		fmt.Fprintf(e.Stdout, "  passkey %s: %s\n", name, has)
	}
	if st.LegacyBlob {
		fmt.Fprintln(e.Stdout, "  passphrase stored by an earlier version: the next unlock records which passkey opens it")
	}
	return nil
}

// gpgUnlock files the request with the hub and says where to approve it. The
// answer comes back through `comebye gpg complete` (the hub relay, a later
// slice, calls it).
func gpgUnlock(e *Env, o *gpgOpts, pos []string) error {
	force, asJSON := &o.force, &o.json
	if len(pos) > 0 {
		return usageErr("unexpected argument %q", pos[0])
	}
	h := gpgHost(e)
	if err := needGPG(h); err != nil {
		return err
	}
	cfg, err := h.Config()
	if err != nil {
		return err
	}
	if !*force {
		if locked, err := h.GPG.Locked(cfg.Keygrips); err == nil && !locked {
			fmt.Fprintln(e.Stdout, "GPG is already unlocked.")
			return nil
		}
	}
	if w, ok := h.Waiting(); ok && !*force {
		// One item per host: the request that waits is still good.
		left := int(w.Exp.Sub(e.Now()).Seconds())
		if *asJSON {
			return jsonOut(e, map[string]any{"request": w.Request, "approval": w.Approval, "already_asked": true})
		}
		fmt.Fprintf(e.Stdout, "Already asked for a passkey on %s: approval %s (request %s), %d s left. Approve it in the app (To do); no second item was filed. Then retry the commit.\n", cfg.Host, w.Approval, w.Request, left)
		return nil
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	id, aid, err := gpgFile(e, h, c, cfg.Host, cfg.FPR, false)
	if err != nil {
		return err
	}
	if *asJSON {
		return jsonOut(e, map[string]any{"request": id, "approval": aid})
	}
	wait := gpgunlock.RequestTTL
	if !h.HasBlob() {
		wait = gpgunlock.SetupTTL
	}
	fmt.Fprintf(e.Stdout, "Asked for a passkey on %s: approval %s (request %s). It is valid for %d s. Approve it in the app (To do), then retry the commit.\n", cfg.Host, aid, id, int(wait.Seconds()))
	return nil
}

// gpgComplete hands the host the app's answer to a request (JSON, from a
// file or stdin) and unlocks if it checks out.
func gpgComplete(e *Env, o *gpgOpts, pos []string) error {
	answer := &o.answer
	if len(pos) != 1 {
		return usageErr("usage: comebye gpg complete REQUEST_ID [--answer FILE|-]")
	}
	var r io.Reader = e.Stdin
	if *answer != "-" {
		f, err := os.Open(*answer)
		if err != nil {
			return err
		}
		defer f.Close()
		r = f
	}
	var a gpgunlock.Answer
	if err := json.NewDecoder(io.LimitReader(r, 64<<10)).Decode(&a); err != nil {
		return fmt.Errorf("the answer is not valid JSON: %v", err)
	}
	h := gpgHost(e)
	if err := needGPG(h); err != nil {
		return err
	}
	st, err := h.Complete(pos[0], a)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "Unlocked until %s.\n", st.ExpiresAt.Local().Format("15:04"))
	return nil
}

func gpgLock(e *Env, o *gpgOpts, pos []string) error {
	if len(pos) > 0 {
		return usageErr("unexpected argument %q", pos[0])
	}
	if err := askGPGChange(e, o, "lock"); err != nil {
		return err
	}
	h := gpgHost(e)
	if err := needGPG(h); err != nil {
		return err
	}
	if err := h.Lock(); err != nil {
		return err
	}
	fmt.Fprintln(e.Stdout, "GPG is locked.")
	return nil
}

// gpgRemovePasskey stops this host trusting one passkey: its blob is
// deleted and it is unpinned. GPG stays as it is (an unlock in force lasts).
func gpgRemovePasskey(e *Env, o *gpgOpts, pos []string) error {
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return usageErr("usage: comebye gpg remove-passkey NAME|ID [--yes]")
	}
	if err := askGPGChange(e, o, "remove-passkey"); err != nil {
		return err
	}
	h := gpgHost(e)
	if err := needGPG(h); err != nil {
		return err
	}
	cfg, err := h.Config()
	if err != nil {
		return err
	}
	if !o.yes {
		fmt.Fprintf(e.Stdout, "Stop %s trusting passkey %q for GPG unlock (its stored passphrase blob is deleted)? The app keeps the passkey. [y/N] ", cfg.Host, pos[0])
		line, _ := bufio.NewReader(e.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("not confirmed: nothing was changed")
		}
	}
	k, err := h.RemovePasskey(pos[0])
	if err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "Passkey %s no longer unlocks GPG on %s (its passphrase blob is deleted and it is unpinned). `comebye gpg setup` pins it again.\n", gpgKeyName(k), cfg.Host)
	return nil
}

func gpgReset(e *Env, o *gpgOpts, pos []string) error {
	yes := &o.yes
	if len(pos) > 0 {
		return usageErr("unexpected argument %q", pos[0])
	}
	if err := askGPGChange(e, o, "reset"); err != nil {
		return err
	}
	h := gpgHost(e)
	if err := needGPG(h); err != nil {
		return err
	}
	if !*yes {
		fmt.Fprint(e.Stdout, "Delete the stored passphrase blob, the pinned passkeys and the host key, and lock GPG? You still know the passphrase; run setup again after. [y/N] ")
		line, _ := bufio.NewReader(e.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("not confirmed: nothing was changed")
		}
	}
	if err := h.Reset(); err != nil {
		return err
	}
	fmt.Fprintln(e.Stdout, "GPG unlock is reset on this host.")
	return nil
}

// askGPGChange asks the local Comebye before gpg lock, reset or
// remove-passkey changes this host's GPG unlock: that is the user's alone
// (server/deploygate.go), refused from an agent's pane.
func askGPGChange(e *Env, o *gpgOpts, verb string) error {
	return askUserAlone(e, "/api/gpg/permit", map[string]string{"verb": verb}, o.login, "", "comebye gpg "+verb,
		"Start it, or (as the user) make the change with gpg itself: gpgconf --reload gpg-agent forgets the passphrase")
}

// gpgWatch is retired: the comebye server runs the GPG watcher itself
// (-gpg-watch), driven by its own agents instead of a 30 s look at
// /api/agents. It says so, with the steps to remove the old service, and
// exits 0 so a unit that still runs it does not restart in a loop.
func gpgWatch(e *Env, _ *gpgOpts, _ []string) error {
	fmt.Fprint(e.Stdout, `comebye gpg watch is no longer needed: the comebye server runs the GPG watcher itself.
Turn it on and remove the old service:
  1. add COMEBYE_GPG_WATCH=1 to ~/.config/comebye/env (or pass -gpg-watch) and run: systemctl --user restart comebye
  2. systemctl --user disable --now comebye-gpg-watch.service
  3. rm ~/.config/systemd/user/comebye-gpg-watch.service && systemctl --user daemon-reload
`)
	return nil
}
