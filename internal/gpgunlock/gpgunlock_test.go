package gpgunlock

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/gpgunlock/nopinentry"
	"github.com/jhjaggars/comebye/internal/passkey"
	"github.com/jhjaggars/comebye/internal/passkey/passkeytest"
)

const testRP = "hub.example.ts.net"

func TestParseKeyInfo(t *testing.T) {
	out := "S KEYINFO 62B4AA - - - 1 P - - -\nS KEYINFO AB12 D - - - - - - -\nOK\nS KEYINFO bad\n"
	got := ParseKeyInfo(out)
	if len(got) != 2 || got[0] != (KeyInfo{"62B4AA", true}) || got[1] != (KeyInfo{"AB12", false}) {
		t.Fatalf("got %+v", got)
	}
}

func TestParseKeygrips(t *testing.T) {
	colons := "sec:u:255:22:AAAA:1:::u:::scESC:::+:::23::0:\nfpr:::::::::AAAA:\ngrp:::::::::GRIPPRIMARY:\n" +
		"ssb:u:255:18:BBBB:1::::::e:::+:::cv25519::\nfpr:::::::::BBBB:\ngrp:::::::::GRIPENC:\n" +
		"ssb:u:255:22:CCCC:1::::::s:::+:::ed25519::\nfpr:::::::::CCCC:\ngrp:::::::::gripsign:\n"
	got := ParseKeygrips(colons)
	if strings.Join(got, ",") != "GRIPPRIMARY,GRIPSIGN" {
		t.Fatalf("got %v", got)
	}
}

func TestSetAgentConf(t *testing.T) {
	got := SetAgentConf("pinentry-program /usr/bin/pinentry-curses\ndefault-cache-ttl 28800\nmax-cache-ttl 100\n", 8*time.Hour)
	want := "pinentry-program /usr/bin/pinentry-curses\ndefault-cache-ttl 28800\nmax-cache-ttl 28800\nallow-preset-passphrase\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
	if again := SetAgentConf(got, 8*time.Hour); again != got {
		t.Fatalf("not idempotent: %q", again)
	}
	if e := SetAgentConf("", time.Hour); e != "allow-preset-passphrase\nmax-cache-ttl 3600\n" {
		t.Fatalf("empty: %q", e)
	}
}

func TestSealOpen(t *testing.T) {
	for _, curve := range []string{CurveP256, CurveX25519} {
		c, _ := curveOf(curve)
		priv, _ := c.GenerateKey(rand.Reader)
		k := make([]byte, 32)
		_, _ = rand.Read(k)
		ch := []byte("challenge-1")
		s, err := Seal(curve, priv.PublicKey().Bytes(), ch, k)
		if err != nil {
			t.Fatal(err)
		}
		got, err := openSealed(curve, priv.Bytes(), ch, s)
		if err != nil || string(got) != string(k) {
			t.Fatalf("%s: open: %v", curve, err)
		}
		if _, err := openSealed(curve, priv.Bytes(), []byte("challenge-2"), s); err == nil {
			t.Fatalf("%s: opened for another request", curve)
		}
		other, _ := c.GenerateKey(rand.Reader)
		if _, err := openSealed(curve, other.Bytes(), ch, s); err == nil {
			t.Fatalf("%s: opened with another key", curve)
		}
		if _, err := openSealed(curve, priv.Bytes(), ch, s[:len(s)-4]); err == nil {
			t.Fatalf("%s: opened a damaged blob", curve)
		}
	}
	if _, err := Seal("P-384", nil, nil, nil); err == nil {
		t.Fatal("unknown curve accepted")
	}
}

func TestBlob(t *testing.T) {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	b, err := EncryptBlob(k, "w1", []string{"A", "B"}, []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.CT, "hunter2") {
		t.Fatal("plaintext in blob")
	}
	p, err := b.Decrypt(k)
	if err != nil || string(p) != "hunter2" {
		t.Fatalf("decrypt: %q %v", p, err)
	}
	k2 := append([]byte(nil), k...)
	k2[0] ^= 1
	if _, err := b.Decrypt(k2); err == nil {
		t.Fatal("another K opened the blob")
	}
	moved := b
	moved.Host = "w2"
	if _, err := moved.Decrypt(k); err == nil {
		t.Fatal("blob opened for another host")
	}
	moved = b
	moved.Keygrips = []string{"A"}
	if _, err := moved.Decrypt(k); err == nil {
		t.Fatal("blob opened for other keys")
	}
	if string(PRFSalt("w1", []string{"A"})) == string(PRFSalt("w2", []string{"A"})) {
		t.Fatal("PRF salt ignores the host")
	}
}

// rig is a throwaway GNUPGHOME with a key, never the user's own.
type rig struct {
	g    *GPG
	fpr  string
	pass string
	h    *Host
	auth *passkeytest.Authenticator
	now  *fakeClock
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newRig(t *testing.T, lifetime time.Duration) *rig {
	t.Helper()
	g := &GPG{}
	if !g.Available() {
		t.Skip("gpg is not installed")
	}
	if _, err := (&GPG{}).presetTool(); err != nil {
		t.Skip(err.Error())
	}
	home, err := os.MkdirTemp("", "gu")
	if err != nil {
		t.Fatal(err)
	}
	g.Home = home
	t.Cleanup(func() {
		_, _ = g.run(nil, "gpgconf", "--kill", "gpg-agent")
		os.RemoveAll(home)
	})
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	// Never the host's pinentry: it would open a prompt on the desktop.
	nopinentry.Install(t, home)
	if err := g.ConfigureAgent(lifetime); err != nil {
		t.Fatal(err)
	}
	r := &rig{g: g, pass: "correct horse battery"}
	cmd := exec.Command("gpg", "--batch", "--pinentry-mode", "loopback", "--passphrase", r.pass, "--quick-gen-key", "Test <t@example.invalid>", "ed25519", "sign", "never")
	cmd.Env = append(os.Environ(), "GNUPGHOME="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make the throwaway key: %v\n%s", err, out)
	}
	out, err := g.run(nil, "gpg", "--batch", "--list-secret-keys", "--with-colons")
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range strings.Split(string(out), "\n") {
		if f := strings.Split(ln, ":"); f[0] == "fpr" {
			r.fpr = f[9]
			break
		}
	}
	r.now = &fakeClock{t: time.Now()}
	r.h = &Host{Dir: t.TempDir(), GPG: g, Lifetime: lifetime, Now: r.now.Now}
	r.auth = passkeytest.New(testRP)
	return r
}

// setup pins the test passkey (and any others given) and makes the config,
// as `gpg setup` does.
func (r *rig) setup(t *testing.T, more ...*passkeytest.Authenticator) {
	t.Helper()
	grips, err := r.g.Keygrips(r.fpr)
	if err != nil {
		t.Fatal(err)
	}
	var keys []PinnedKey
	for i, a := range append([]*passkeytest.Authenticator{r.auth}, more...) {
		ccd, att := a.Create([]byte("reg-challenge"))
		reg, err := passkey.VerifyRegistration(passkey.Options{RPID: testRP}, []byte("reg-challenge"), ccd, att)
		if err != nil {
			t.Fatal(err)
		}
		pk := PinnedKey{ID: reg.ID, PublicKey: reg.PublicKey}
		if i > 0 {
			pk.Name = fmt.Sprintf("key%d", i+1)
		}
		keys = append(keys, pk)
	}
	err = r.h.Setup(Config{Host: "w1", FPR: r.fpr, Keygrips: grips}, Pinned{RPID: testRP, Passkeys: keys})
	if err != nil {
		t.Fatal(err)
	}
}

func (r *rig) locked(t *testing.T) bool {
	t.Helper()
	c, _ := r.h.Config()
	l, err := r.g.Locked(c.Keygrips)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// answer plays the browser: assertion over the request's challenge, K from a
// PRF output, K sealed to the request's key, and the blob when setting up.
func (r *rig) answer(t *testing.T, id string, req []byte, pass string, k []byte, setup bool) Answer {
	t.Helper()
	return r.answerWith(t, r.auth, req, pass, k, setup)
}

// answerWith is answer for a given authenticator.
func (r *rig) answerWith(t *testing.T, auth *passkeytest.Authenticator, req []byte, pass string, k []byte, setup bool) Answer {
	t.Helper()
	var o struct {
		Curve string `json:"curve"`
		Pub   string `json:"pub"`
		Host  string `json:"host"`
	}
	_ = json.Unmarshal(req, &o)
	ch := passkey.ApprovalChallenge(req)
	cd, ad, sig := auth.Get(ch)
	pub, _ := passkey.UnB64(o.Pub)
	sealed, err := Seal(o.Curve, pub, ch, k)
	if err != nil {
		t.Fatal(err)
	}
	a := Answer{CredentialID: auth.ID(), ClientDataJSON: passkey.B64(cd), AuthenticatorData: passkey.B64(ad), Signature: passkey.B64(sig), Sealed: sealed}
	if setup {
		c, _ := r.h.Config()
		b, _ := EncryptBlob(k, o.Host, c.Keygrips, []byte(pass))
		a.Blob = &b
	}
	return a
}

func newK(t *testing.T) []byte {
	prf := make([]byte, 32)
	_, _ = rand.Read(prf)
	k, err := DeriveK(prf)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func (r *rig) doSetup(t *testing.T, k []byte, pass string) (State, error) {
	id, req, err := r.h.NewRequest(testRP, true)
	if err != nil {
		t.Fatal(err)
	}
	return r.h.Complete(id, r.answer(t, id, req, pass, k, true))
}

func TestGPGPresetSignExpiryRestart(t *testing.T) {
	const life = 8 * time.Hour
	r := newRig(t, life)
	r.setup(t)
	if !r.locked(t) {
		t.Fatal("fresh key should be locked")
	}
	if err := r.g.TestSign(r.fpr); err == nil {
		t.Fatal("signed while locked")
	}
	k := newK(t)
	st, err := r.doSetup(t, k, r.pass)
	if err != nil {
		t.Fatal(err)
	}
	if r.locked(t) {
		t.Fatal("still locked after setup")
	}
	if err := r.g.TestSign(r.fpr); err != nil {
		t.Fatalf("cannot sign after unlock: %v", err)
	}
	if want := r.now.Now().Add(life); !st.ExpiresAt.Equal(want) {
		t.Fatalf("expires %v want %v", st.ExpiresAt, want)
	}
	if !r.h.HasBlob() {
		t.Fatal("blob not stored")
	}
	raw, _ := os.ReadFile(filepath.Join(r.h.Dir, fileBlobs))
	if strings.Contains(string(raw), r.pass) {
		t.Fatal("passphrase in blob file")
	}
	s, err := r.h.Status()
	if err != nil || s.Locked || s.UnlockedTo == nil || len(s.Keys) == 0 {
		t.Fatalf("status %+v %v", s, err)
	}

	// Lock now, then unlock from the stored blob (no passphrase in the answer).
	if err := r.h.Lock(); err != nil {
		t.Fatal(err)
	}
	if !r.locked(t) || r.g.TestSign(r.fpr) == nil {
		t.Fatal("Lock did not lock")
	}
	id, req, _ := r.h.NewRequest(testRP, false)
	if _, err := r.h.Complete(id, r.answer(t, id, req, "", k, false)); err != nil {
		t.Fatalf("unlock from blob: %v", err)
	}
	if err := r.g.TestSign(r.fpr); err != nil {
		t.Fatal(err)
	}
	// A request is good for one try.
	if _, err := r.h.Complete(id, r.answer(t, id, req, "", k, false)); err == nil {
		t.Fatal("a used request worked again")
	}

	// Not yet expired: sweep leaves it. Past the expiry: sweep forgets.
	if ended, _ := r.h.Sweep(); ended || r.locked(t) {
		t.Fatal("swept too early")
	}
	r.now.Add(life + time.Second)
	if ended, err := r.h.Sweep(); !ended || err != nil {
		t.Fatalf("sweep at expiry: %v %v", ended, err)
	}
	if !r.locked(t) || r.g.TestSign(r.fpr) == nil {
		t.Fatal("still unlocked after expiry")
	}

	// Restart after expiry: unlock, then "restart" with the clock past the
	// expiry; a fresh Host's Run forgets at once and does not extend it.
	id, req, _ = r.h.NewRequest(testRP, false)
	if _, err := r.h.Complete(id, r.answer(t, id, req, "", k, false)); err != nil {
		t.Fatal(err)
	}
	r.now.Add(life + time.Minute)
	h2 := &Host{Dir: r.h.Dir, GPG: r.g, Lifetime: life, Now: r.now.Now}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { (&Watcher{Host: h2}).Run(ctx, nil, func(err error) { t.Error(err) }); close(done) }()
	waitFor(t, func() bool { return r.locked(t) })
	cancel()
	<-done
	if _, ok := h2.Unlocked(); ok {
		t.Fatal("state file still says unlocked")
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

// A shortened lifetime really ends at the agent: the timer forgets, in real time.
func TestGPGRealTimeExpiry(t *testing.T) {
	r := newRig(t, 2*time.Second)
	r.h.Now = nil
	r.setup(t)
	if _, err := r.doSetup(t, newK(t), r.pass); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go (&Watcher{Host: r.h}).Run(ctx, nil, nil)
	if r.locked(t) {
		t.Fatal("locked right after unlock")
	}
	waitFor(t, func() bool { return r.locked(t) })
	if err := r.g.TestSign(r.fpr); err == nil {
		t.Fatal("signed after the lifetime")
	}
}

func TestGPGWrongPassphraseStoresNothing(t *testing.T) {
	r := newRig(t, time.Hour)
	r.setup(t)
	_, err := r.doSetup(t, newK(t), "not the passphrase")
	if err != ErrBadPassphrase {
		t.Fatalf("err %v", err)
	}
	if r.h.HasBlob() {
		t.Fatal("blob stored for a wrong passphrase")
	}
	if _, ok := r.h.Unlocked(); ok {
		t.Fatal("state file written")
	}
	if !r.locked(t) || r.g.TestSign(r.fpr) == nil {
		t.Fatal("key left unlocked by a wrong passphrase")
	}
}

func TestCompleteRefusals(t *testing.T) {
	r := newRig(t, time.Hour)
	r.setup(t)
	k := newK(t)

	// A passkey the host did not pin.
	other := passkeytest.New(testRP)
	id, req, _ := r.h.NewRequest(testRP, true)
	a := r.answer(t, id, req, r.pass, k, true)
	cd, ad, sig := other.Get(passkey.ApprovalChallenge(req))
	a.CredentialID, a.ClientDataJSON, a.AuthenticatorData, a.Signature = other.ID(), passkey.B64(cd), passkey.B64(ad), passkey.B64(sig)
	if _, err := r.h.Complete(id, a); err == nil || !strings.Contains(err.Error(), "not one this host trusts") {
		t.Fatalf("unpinned passkey: %v", err)
	}

	// An assertion made for another request's challenge.
	id, req, _ = r.h.NewRequest(testRP, true)
	_, req2, _ := r.h.NewRequest(testRP, true)
	a = r.answer(t, id, req2, r.pass, k, true)
	if _, err := r.h.Complete(id, a); err != passkey.ErrChallenge {
		t.Fatalf("other request's assertion: %v", err)
	}

	// Without the user verification flag.
	id, req, _ = r.h.NewRequest(testRP, true)
	r.auth.Flags = passkey.FlagUP
	a = r.answer(t, id, req, r.pass, k, true)
	r.auth.Flags = passkey.FlagUP | passkey.FlagUV
	if _, err := r.h.Complete(id, a); err != passkey.ErrFlags {
		t.Fatalf("no UV: %v", err)
	}

	// K sealed to another request's key does not open.
	id, req, _ = r.h.NewRequest(testRP, true)
	other2, _ := ecdh.P256().GenerateKey(rand.Reader)
	a = r.answer(t, id, req, r.pass, k, true)
	a.Sealed, _ = Seal(CurveP256, other2.PublicKey().Bytes(), passkey.ApprovalChallenge(req), k)
	if _, err := r.h.Complete(id, a); err == nil {
		t.Fatal("sealed to another key opened")
	}

	// An expired request.
	id, req, _ = r.h.NewRequest(testRP, true)
	a = r.answer(t, id, req, r.pass, k, true)
	r.now.Add(SetupTTL + time.Second)
	if _, err := r.h.Complete(id, a); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired: %v", err)
	}

	// A blob for another host.
	id, req, _ = r.h.NewRequest(testRP, true)
	a = r.answer(t, id, req, r.pass, k, true)
	a.Blob.Host = "w2"
	if _, err := r.h.Complete(id, a); err == nil {
		t.Fatal("blob for another host accepted")
	}

	// Unknown and traversing ids.
	for _, bad := range []string{"gu_none", "../x", "gu_../../etc"} {
		if _, err := r.h.Complete(bad, a); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if r.h.HasBlob() || !r.locked(t) {
		t.Fatal("a refused answer left state behind")
	}
}

func TestRequestShape(t *testing.T) {
	r := newRig(t, time.Hour)
	r.setup(t)
	_, req, err := r.h.NewRequest(testRP, false)
	if err != nil {
		t.Fatal(err)
	}
	var o map[string]any
	if err := json.Unmarshal(req, &o); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"v", "action", "id", "host", "rp", "keygrips", "nonce", "exp", "pub", "curve", "host_key", "sig", "creds"} {
		if o[f] == nil {
			t.Errorf("request lacks %s", f)
		}
	}
	if o["action"] != "gpg-unlock" || o["host"] != "w1" {
		t.Errorf("request %v", o)
	}
	// The signature verifies under the host key.
	sig := o["sig"].(string)
	delete(o, "sig")
	unsigned, _ := json.Marshal(o)
	hk, _ := r.h.hostKey()
	raw, _ := passkey.UnB64(sig)
	if !verifyEd(hk.Public(), unsigned, raw) {
		t.Fatal("host signature does not verify")
	}
	if fp, _ := r.h.HostFingerprint(); fp == "" {
		t.Fatal("no host fingerprint")
	}
}

func TestReset(t *testing.T) {
	r := newRig(t, time.Hour)
	r.setup(t)
	if _, err := r.doSetup(t, newK(t), r.pass); err != nil {
		t.Fatal(err)
	}
	if err := r.h.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Config(); err != ErrNotSetUp {
		t.Fatalf("config after reset: %v", err)
	}
	if r.h.HasBlob() || len(r.h.Pinned().Passkeys) != 0 {
		t.Fatal("reset left the blob or pinned keys")
	}
	if r.g.TestSign(r.fpr) == nil {
		t.Fatal("reset left the key unlocked")
	}
}

func TestParseMaxCacheTTL(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"max-cache-ttl:24:2:set maximum PIN cache lifetime to N seconds:3:3:N:7200::\n":      2 * time.Hour,
		"max-cache-ttl:24:2:set maximum PIN cache lifetime to N seconds:3:3:N:7200::28800\n": 8 * time.Hour,
		"max-cache-ttl-ssh:24:2:x:3:3:N:7200::99\nmax-cache-ttl:24:2:x:3:3:N:7200::86400\n":  24 * time.Hour,
	} {
		got, err := parseMaxCacheTTL(in)
		if err != nil || got != want {
			t.Errorf("%q = %v %v, want %v", in, got, err, want)
		}
	}
	if _, err := parseMaxCacheTTL("default-cache-ttl:24:2:x:3:3:N:600::\n"); err == nil {
		t.Error("no max-cache-ttl line, no error")
	}
}

// unlockWith files an unlock request and answers it with one passkey's K.
func (r *rig) unlockWith(t *testing.T, auth *passkeytest.Authenticator, k []byte) error {
	t.Helper()
	id, req, err := r.h.NewRequest(testRP, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.h.Complete(id, r.answerWith(t, auth, req, "", k, false))
	return err
}

// Two passkeys, each with its own PRF and so its own K: each stores and
// opens its own blob, neither opens the other's, and a third pinned passkey
// with no blob is refused with a message that says what to do.
func TestGPGOneBlobPerPasskey(t *testing.T) {
	r := newRig(t, time.Hour)
	second, third := passkeytest.New(testRP), passkeytest.New(testRP)
	r.setup(t, second, third)
	k1, k2 := newK(t), newK(t)
	if _, err := r.doSetup(t, k1, r.pass); err != nil {
		t.Fatal(err)
	}
	if !r.h.HasBlobFor(r.auth.ID()) || r.h.HasBlobFor(second.ID()) {
		t.Fatal("first setup stored the wrong blobs")
	}
	// The second passkey adds its own blob (a setup request answered by it).
	id, req, _ := r.h.NewRequest(testRP, true)
	if _, err := r.h.Complete(id, r.answerWith(t, second, req, r.pass, k2, true)); err != nil {
		t.Fatalf("second passkey's setup: %v", err)
	}
	if got := r.h.BlobCreds(); len(got) != 2 || !r.h.HasBlobFor(r.auth.ID()) || !r.h.HasBlobFor(second.ID()) {
		t.Fatalf("blobs %v", got)
	}
	if _, err := os.Stat(filepath.Join(r.h.Dir, fileBlob)); err == nil {
		t.Fatal("a legacy gpg-blob.json was written")
	}

	for _, c := range []struct {
		name string
		auth *passkeytest.Authenticator
		k    []byte
	}{{"first", r.auth, k1}, {"second", second, k2}} {
		if err := r.h.Lock(); err != nil {
			t.Fatal(err)
		}
		if err := r.unlockWith(t, c.auth, c.k); err != nil {
			t.Fatalf("%s passkey: %v", c.name, err)
		}
		if r.locked(t) || r.g.TestSign(r.fpr) != nil {
			t.Fatalf("%s passkey did not unlock", c.name)
		}
	}

	// Each K opens only its own passkey's blob.
	_ = r.h.Lock()
	if err := r.unlockWith(t, second, k1); err == nil || !strings.Contains(err.Error(), "does not open") {
		t.Fatalf("first K with the second passkey: %v", err)
	}
	if err := r.unlockWith(t, r.auth, k2); err == nil || !strings.Contains(err.Error(), "does not open") {
		t.Fatalf("second K with the first passkey: %v", err)
	}
	// Pinned, but no blob: refused, and the message names it and the fix.
	err := r.unlockWith(t, third, newK(t))
	if err == nil || !strings.Contains(err.Error(), `passkey "key3" has no passphrase stored on w1`) || !strings.Contains(err.Error(), "comebye gpg setup") {
		t.Fatalf("pinned passkey without a blob: %v", err)
	}
	if !r.locked(t) {
		t.Fatal("a refused answer unlocked")
	}

	s, err := r.h.Status()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.PasskeyBlobs) != 3 || !s.PasskeyBlobs[0].HasBlob || !s.PasskeyBlobs[1].HasBlob || s.PasskeyBlobs[2].HasBlob || s.PasskeyBlobs[2].Name != "key3" || s.LegacyBlob || !s.HasBlob {
		t.Fatalf("status %+v", s)
	}

	// Reset drops every blob.
	if err := r.h.Reset(); err != nil {
		t.Fatal(err)
	}
	if r.h.HasBlob() || len(r.h.BlobCreds()) != 0 {
		t.Fatal("reset left blobs")
	}
}

// A host set up before one blob per passkey has a single gpg-blob.json. A
// pinned passkey whose K does not open it changes nothing; the first unlock
// that opens it records it under that passkey and removes the old file.
func TestGPGLegacyBlobMigrates(t *testing.T) {
	r := newRig(t, time.Hour)
	second := passkeytest.New(testRP)
	r.setup(t, second)
	cfg, _ := r.h.Config()
	k1 := newK(t)
	old, err := EncryptBlob(k1, cfg.Host, cfg.Keygrips, []byte(r.pass))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.h.writeJSON(fileBlob, old); err != nil {
		t.Fatal(err)
	}
	if !r.h.HasBlob() || len(r.h.BlobCreds()) != 0 {
		t.Fatal("the legacy blob does not count as stored")
	}
	if s, _ := r.h.Status(); !s.LegacyBlob || !s.HasBlob || s.PasskeyBlobs[0].HasBlob {
		t.Fatalf("status before migration %+v", s)
	}

	// The other passkey's K does not open it: nothing moves.
	if err := r.unlockWith(t, second, newK(t)); err == nil || !strings.Contains(err.Error(), "does not open") {
		t.Fatalf("other passkey on the legacy blob: %v", err)
	}
	if _, ok := r.h.legacyBlob(); !ok || len(r.h.BlobCreds()) != 0 {
		t.Fatal("a failed unlock moved the legacy blob")
	}

	// Its own passkey opens it, and it becomes that passkey's blob.
	if err := r.unlockWith(t, r.auth, k1); err != nil {
		t.Fatalf("unlock from the legacy blob: %v", err)
	}
	if r.locked(t) {
		t.Fatal("still locked")
	}
	if _, ok := r.h.legacyBlob(); ok {
		t.Fatal("gpg-blob.json not removed")
	}
	m, _ := r.h.blobs()
	if got, ok := m[r.auth.ID()]; !ok || got.CT != old.CT || got.IV != old.IV {
		t.Fatalf("blobs after migration %v", m)
	}
	if s, _ := r.h.Status(); s.LegacyBlob || !s.PasskeyBlobs[0].HasBlob || s.PasskeyBlobs[1].HasBlob {
		t.Fatalf("status after migration %+v", s)
	}

	// From now on: the blob is looked up by passkey, as for a new host.
	_ = r.h.Lock()
	if err := r.unlockWith(t, r.auth, k1); err != nil {
		t.Fatalf("unlock after migration: %v", err)
	}
	_ = r.h.Lock()
	if err := r.unlockWith(t, second, newK(t)); err == nil || !strings.Contains(err.Error(), "has no passphrase stored") {
		t.Fatalf("second passkey after migration: %v", err)
	}
}

// requestCredsOf reads a request's signed creds.
func requestCredsOf(t *testing.T, req []byte) []string {
	t.Helper()
	var o struct {
		Creds []string `json:"creds"`
	}
	if err := json.Unmarshal(req, &o); err != nil {
		t.Fatal(err)
	}
	return o.Creds
}

func sameSet(a []string, b ...string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[string]bool{}
	for _, x := range a {
		seen[x] = true
	}
	for _, x := range b {
		if !seen[x] {
			return false
		}
	}
	return true
}

// The request names the passkeys that can answer it (creds): for an unlock
// those with a blob here, for a setup those without one, every pinned one
// for a host with only the old single blob. The list is signed and hashed
// into the challenge, so a hub that widens it breaks both; and the host
// refuses a passkey its request did not name, whatever the hub offered.
func TestRequestCreds(t *testing.T) {
	r := newRig(t, time.Hour)
	second, third := passkeytest.New(testRP), passkeytest.New(testRP)
	r.setup(t, second, third)
	all := []string{r.auth.ID(), second.ID(), third.ID()}

	_, req, _ := r.h.NewRequest(testRP, true)
	if got := requestCredsOf(t, req); !sameSet(got, all...) {
		t.Fatalf("first setup offers %v, want every pinned passkey", got)
	}
	k1 := newK(t)
	if _, err := r.doSetup(t, k1, r.pass); err != nil {
		t.Fatal(err)
	}
	_, req, _ = r.h.NewRequest(testRP, false)
	if got := requestCredsOf(t, req); !sameSet(got, r.auth.ID()) {
		t.Fatalf("unlock offers %v, want the passkey with a blob only", got)
	}
	_, req, _ = r.h.NewRequest(testRP, true)
	if got := requestCredsOf(t, req); !sameSet(got, second.ID(), third.ID()) {
		t.Fatalf("setup offers %v, want the passkeys without a blob", got)
	}

	// A hub that widens an unlock request's creds.
	_ = r.h.Lock()
	id, req, _ := r.h.NewRequest(testRP, false)
	var o map[string]any
	_ = json.Unmarshal(req, &o)
	o["creds"] = all
	widened, _ := json.Marshal(o)
	// The host key's signature no longer holds (the page checks it).
	sig, _ := passkey.UnB64(o["sig"].(string))
	delete(o, "sig")
	unsigned, _ := json.Marshal(o)
	hk, _ := r.h.hostKey()
	if verifyEd(hk.Public(), unsigned, sig) {
		t.Fatal("the host signature holds over widened creds")
	}
	// The challenge is another (the page refuses the hub's; the host its assertion).
	if string(passkey.ApprovalChallenge(widened)) == string(passkey.ApprovalChallenge(req)) {
		t.Fatal("widened creds give the same challenge")
	}
	// Even the named passkey's assertion over them is refused.
	if _, err := r.h.Complete(id, r.answerWith(t, r.auth, widened, "", k1, false)); err != passkey.ErrChallenge {
		t.Fatalf("assertion over widened creds: %v", err)
	}
	// A pinned passkey outside creds, over the real challenge: refused,
	// with the reason (no blob here) when that is it.
	id, req, _ = r.h.NewRequest(testRP, false)
	if _, err := r.h.Complete(id, r.answerWith(t, third, req, "", newK(t), false)); err == nil || !strings.Contains(err.Error(), `passkey "key3" has no passphrase stored on w1`) {
		t.Fatalf("passkey without a blob, outside creds: %v", err)
	}
	// A setup answered by a passkey it did not name (one that has its blob).
	id, req, _ = r.h.NewRequest(testRP, true)
	if _, err := r.h.Complete(id, r.answerWith(t, r.auth, req, r.pass, k1, true)); err == nil || !strings.Contains(err.Error(), "not one this request asked for") {
		t.Fatalf("setup answered outside creds: %v", err)
	}
	if !r.locked(t) {
		t.Fatal("a refused answer unlocked")
	}
	// The named passkey still unlocks.
	if err := r.unlockWith(t, r.auth, k1); err != nil {
		t.Fatalf("unlock with the named passkey: %v", err)
	}

	// A host with only the old single blob cannot name its passkey: every
	// pinned one is offered until the first unlock records it.
	r2 := newRig(t, time.Hour)
	b2 := passkeytest.New(testRP)
	r2.setup(t, b2)
	cfg, _ := r2.h.Config()
	k := newK(t)
	old, _ := EncryptBlob(k, cfg.Host, cfg.Keygrips, []byte(r2.pass))
	if err := r2.h.writeJSON(fileBlob, old); err != nil {
		t.Fatal(err)
	}
	_, req, _ = r2.h.NewRequest(testRP, false)
	if got := requestCredsOf(t, req); !sameSet(got, r2.auth.ID(), b2.ID()) {
		t.Fatalf("legacy host offers %v, want every pinned passkey", got)
	}
	if err := r2.unlockWith(t, r2.auth, k); err != nil {
		t.Fatalf("legacy unlock: %v", err)
	}
	_, req, _ = r2.h.NewRequest(testRP, false)
	if got := requestCredsOf(t, req); !sameSet(got, r2.auth.ID()) {
		t.Fatalf("after migration offers %v", got)
	}

	// A request from before creds (none in it) still allows any pinned passkey.
	if !requestAllows([]byte(`{"id":"gu_1"}`), "x") || requestAllows([]byte(`{"creds":[]}`), "x") || !requestAllows([]byte(`{"creds":["x"]}`), "x") {
		t.Fatal("requestAllows")
	}
}

// Locking (Forget) must not open a prompt on the host's desktop. gpg-agent
// starts the pinentry for CLEAR_PASSPHRASE whatever the pinentry mode, and
// pinentry-gnome3 opens a GCR prompt as it starts: so the test plays a
// desktop session (display, Wayland socket, session bus in the environment,
// which gpg-connect-agent would hand the agent) and checks that no pinentry
// started with any of them, and that the passphrase is gone all the same.
func TestForgetReachesNoDesktop(t *testing.T) {
	t.Setenv("DISPLAY", ":99")
	t.Setenv("WAYLAND_DISPLAY", "wayland-99")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/bus")
	r := newRig(t, time.Hour)
	grips, err := r.g.Keygrips(r.fpr)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range grips {
		if err := r.g.Preset(g, []byte(r.pass)); err != nil {
			t.Fatal(err)
		}
	}
	if l, err := r.g.Locked(grips); err != nil || l {
		t.Fatalf("after the preset: locked %v, %v", l, err)
	}
	if err := r.g.ForgetAll(grips); err != nil {
		t.Fatal(err)
	}
	if l, err := r.g.Locked(grips); err != nil || !l {
		t.Fatalf("after Forget: locked %v, %v; want locked", l, err)
	}
	if bad := nopinentry.Reached(nopinentry.Log(r.g.Home)); len(bad) > 0 {
		t.Fatalf("Forget started a pinentry that could reach the desktop:\n%s", strings.Join(bad, "\n"))
	}
}
