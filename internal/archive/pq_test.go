package archive

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

// pqIdentity returns a new post-quantum (ML-KEM-768 + X25519) identity and
// its recipient, as strings.
func pqIdentity(t *testing.T) (identity, recipient string) {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id.String(), id.Recipient().String()
}

// classicIdentity returns a new classic X25519 identity and its recipient:
// keygen no longer makes them, but existing stores and their keys must keep
// working.
func classicIdentity(t *testing.T) (identity, recipient string) {
	t.Helper()
	id, err := age.GenerateX25519Identity() //nolint:staticcheck // old keys must keep working
	if err != nil {
		t.Fatal(err)
	}
	return id.String(), id.Recipient().String()
}

// stanzaTypes reads a sealed segment's age header (after the 5-byte segment
// prefix) and returns its stanza types.
func stanzaTypes(t *testing.T, seg []byte) []string {
	t.Helper()
	hdr, err := age.ExtractHeader(bytes.NewReader(seg[5:]))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(string(hdr), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "->" {
			out = append(out, f[1])
		}
	}
	return out
}

// sshEd25519Key returns a fresh ssh-ed25519 public key in authorized_keys form.
func sshEd25519Key(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var wire []byte
	for _, f := range [][]byte{[]byte("ssh-ed25519"), pub} {
		wire = binary.BigEndian.AppendUint32(wire, uint32(len(f)))
		wire = append(wire, f...)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(wire)
}

// New keys are post-quantum: they parse as hybrid keys, and seal and open.
func TestGenerateIdentityIsPostQuantum(t *testing.T) {
	ident, rcpt, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rcpt, "age1pq1") || !strings.HasPrefix(ident, "AGE-SECRET-KEY-PQ-1") {
		t.Fatalf("keygen did not make a post-quantum key: %s %s", ident[:22], rcpt[:12])
	}
	if _, err := age.ParseHybridRecipient(rcpt); err != nil {
		t.Fatal(err)
	}
	if _, err := age.ParseHybridIdentity(ident); err != nil {
		t.Fatal(err)
	}
	s, err := NewSealer(rcpt)
	if err != nil {
		t.Fatal(err)
	}
	o, err := NewOpener(ident)
	if err != nil {
		t.Fatal(err)
	}
	seg, err := s.Seal([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := o.Open(seg); err != nil || string(got) != "hello" {
		t.Fatalf("%q %v", got, err)
	}
	if d, err := RecipientsOf(ident); err != nil || d != rcpt {
		t.Fatalf("derived %v", err)
	}
}

// The classic-recipient warning: for X25519 and SSH recipients, not for
// post-quantum ones, nor for a store in mode none or a config with nothing to
// judge.
func TestClassicWarning(t *testing.T) {
	cID, cRcpt := classicIdentity(t)
	pID, pRcpt := pqIdentity(t)
	sshKey := sshEd25519Key(t)
	d := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(d, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"x25519", Config{Encryption: ModeAge, Recipient: cRcpt}, "a classic recipient"},
		{"ssh", Config{Encryption: ModeAge, Recipient: sshKey}, "a classic recipient"},
		{"two classic", Config{Encryption: ModeAge, Recipient: cRcpt + "," + sshKey}, "2 classic recipients"},
		{"classic identity only", Config{Encryption: ModeAge, Identity: write("c.key", cID+"\n")}, "a classic recipient"},
		{"pq", Config{Encryption: ModeAge, Recipient: pRcpt}, ""},
		{"pq file", Config{Encryption: ModeAge, Recipient: write("r.pub", pRcpt+"\n")}, ""},
		{"pq identity only", Config{Encryption: ModeAge, Identity: write("p.key", pID+"\n")}, ""},
		{"combined identity, pq recipient", Config{Encryption: ModeAge, Identity: write("b.key", cID+"\n"+pID+"\n"), Recipient: pRcpt}, ""},
		{"none", Config{Encryption: ModeNone}, ""},
		{"no keys", Config{Encryption: ModeAge}, ""},
		{"bad recipient", Config{Encryption: ModeAge, Recipient: "age1bogus"}, ""},
	} {
		got := tc.cfg.RecipientWarning()
		if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%s: warning %q, want %q", tc.name, got, tc.want)
		}
		if got != "" && !strings.Contains(got, "post-quantum") {
			t.Errorf("%s: warning does not say what to do: %q", tc.name, got)
		}
	}
}

func TestPostQuantumRoundTrip(t *testing.T) {
	ident, rcpt := pqIdentity(t)
	rs, err := ParseRecipients(rcpt)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rs[0].(*age.HybridRecipient); !ok || len(rs) != 1 {
		t.Fatalf("not parsed as post-quantum: %T", rs[0])
	}
	s, err := NewSealer(rcpt)
	if err != nil {
		t.Fatal(err)
	}
	o, err := NewOpener(ident)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := s.Seal([]byte("hello pq"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blob[:200]), "mlkem768x25519") {
		t.Fatalf("not sealed post-quantum: %q", blob[:80])
	}
	if got, err := o.Open(blob); err != nil || string(got) != "hello pq" {
		t.Fatalf("%q %v", got, err)
	}
	// From a file, with a comment, as recipient.pub would be.
	f := filepath.Join(t.TempDir(), "recipient.pub")
	os.WriteFile(f, []byte("# pq\n"+rcpt+"\n"), 0o644)
	if rs, err := ParseRecipients(f); err != nil || len(rs) != 1 {
		t.Fatalf("%v %d", err, len(rs))
	}
	// Two post-quantum recipients may be listed together.
	_, rcpt2 := pqIdentity(t)
	if rs, err := ParseRecipients(rcpt + "," + rcpt2); err != nil || len(rs) != 2 {
		t.Fatalf("%v", err)
	}
	if _, err := ParseRecipients("age1pq1notakey"); err == nil || !strings.Contains(err.Error(), "post-quantum") {
		t.Fatalf("bad pq recipient: %v", err)
	}
}

func TestRecipientsOfPostQuantumIdentity(t *testing.T) {
	ident, rcpt := pqIdentity(t)
	got, err := RecipientsOf(ident)
	if err != nil || got != rcpt {
		t.Fatalf("%v %.20s", err, got)
	}
	// A config with only the identity seals post-quantum.
	d := t.TempDir()
	idf := filepath.Join(d, "identity.key")
	os.WriteFile(idf, []byte("# comment\n"+ident+"\n"), 0o600)
	a, err := Config{Encryption: ModeAge, Dir: filepath.Join(d, "store"), Identity: idf, Host: "lab"}.Open()
	if err != nil {
		t.Fatal(err)
	}
	seg, err := encodeSegment(a.S, "lab", "claude", "x.jsonl", 0, []byte("abc\n"))
	if err != nil {
		t.Fatal(err)
	}
	if ts := stanzaTypes(t, seg); len(ts) != 1 || ts[0] != "mlkem768x25519" {
		t.Fatalf("stanzas %v", ts)
	}
}

func TestMixedRecipientListRefused(t *testing.T) {
	_, pq := pqIdentity(t)
	_, classic := classicIdentity(t)
	sshKey := sshEd25519Key(t)
	for name, spec := range map[string]string{"x25519": pq + "," + classic, "ssh": sshKey + "\n" + pq} {
		_, err := ParseRecipients(spec)
		if err == nil || !strings.Contains(err.Error(), "cannot encrypt to both") {
			t.Fatalf("%s: mixed list accepted: %v", name, err)
		}
		// Refused when the archive is opened, before anything is sealed.
		d := t.TempDir()
		if _, err := (Config{Encryption: ModeAge, Dir: filepath.Join(d, "s"), Recipient: spec}).Open(); err == nil {
			t.Fatalf("%s: Open accepted a mixed list", name)
		}
	}
	// Classic with SSH stays fine, as before.
	if rs, err := ParseRecipients(classic + "," + sshKey); err != nil || len(rs) != 2 {
		t.Fatal(err)
	}
}

// A store written first for an X25519 key and then for a post-quantum one
// opens with one file holding both identities; the X25519 key alone reads
// only the older segments.
func TestCombinedKeyFileOpensMixedStore(t *testing.T) {
	r := newRig(t) // classic X25519
	r.fixture()
	if _, err := r.a.Run(r.sources()); err != nil {
		t.Fatal(err)
	}
	pqID, pqRcpt := pqIdentity(t)
	s, err := NewSealer(pqRcpt)
	if err != nil {
		t.Fatal(err)
	}
	r.a.S = s
	mainA := filepath.Join(r.claude, "-proj", sidA+".jsonl")
	r.write(mainA, claudeLine("user", "user", "after the switch", "2026-10-04T10:00:00Z"), true)
	r.old(mainA)
	if _, err := r.a.Run(r.sources()); err != nil {
		t.Fatal(err)
	}
	stream := "-proj/" + sidA + ".jsonl"
	keys, _ := r.a.B.List("v1/lab/claude/" + stream + "/")
	if len(keys) < 2 {
		t.Fatalf("want an old and a new segment: %v", keys)
	}
	kinds := map[string]bool{}
	for _, k := range keys {
		b, _ := r.a.B.Get(k)
		for _, ty := range stanzaTypes(t, b) {
			kinds[ty] = true
		}
	}
	if !kinds["X25519"] || !kinds["mlkem768x25519"] {
		t.Fatalf("not a mixed store: %v", kinds)
	}
	both, err := NewOpener(r.identity + "\n" + pqID + "\n")
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if _, err := StreamTo(&b, r.a.B, both, "lab", "claude", stream); err != nil || !strings.Contains(b.String(), "after the switch") || !strings.Contains(b.String(), "kubevirt") {
		t.Fatalf("combined key: %v", err)
	}
	if _, err := StreamTo(&bytes.Buffer{}, r.a.B, r.op, "lab", "claude", stream); err == nil {
		t.Fatal("the X25519 key alone read a post-quantum segment")
	}
	// The combined file derives a mixed list, so a writer must name its
	// recipient; the message says so.
	idf := filepath.Join(r.dir, "both.key")
	os.WriteFile(idf, []byte(r.identity+"\n"+pqID+"\n"), 0o600)
	if _, err := (Config{Encryption: ModeAge, Dir: filepath.Join(r.dir, "store"), Identity: idf, Host: "lab"}).Open(); err == nil || !strings.Contains(err.Error(), "COMEBYE_ARCHIVE_RECIPIENT") {
		t.Fatalf("combined identity without a recipient: %v", err)
	}
	if _, err := (Config{Encryption: ModeAge, Dir: filepath.Join(r.dir, "store"), Identity: idf, Recipient: pqRcpt, Host: "lab"}).Open(); err != nil {
		t.Fatal(err)
	}
}

// Reading needs the identity only: no recipient, or one this build cannot
// use, does not stop it, and the reader refuses to seal.
func TestOpenReadNeedsNoRecipient(t *testing.T) {
	r := newRig(t)
	r.fixture()
	if _, err := r.a.Run(r.sources()); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(r.dir, "store")
	sshOnly := "-----BEGIN OPENSSH PRIVATE KEY-----\nnot really\n-----END OPENSSH PRIVATE KEY-----\n"
	for name, c := range map[string]Config{
		"no recipient":      {Encryption: ModeAge, Dir: store, Host: "lab"},
		"bad recipient":     {Encryption: ModeAge, Dir: store, Host: "lab", Recipient: "age1-bogus,more"},
		"underivable ident": {Encryption: ModeAge, Dir: store, Host: "lab", Identity: sshOnly},
	} {
		if _, err := c.Open(); err == nil {
			t.Fatalf("%s: Open (a writer) accepted it", name)
		}
		a, err := c.OpenRead()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if a.S.Mode() != ModeAge {
			t.Fatalf("%s: mode %s", name, a.S.Mode())
		}
		vr, err := a.Verify(r.op, r.sources())
		if err != nil || vr.Matched != 4 || vr.Mismatched != 0 {
			t.Fatalf("%s: %+v %v", name, vr, err)
		}
		if _, err := a.S.Seal([]byte("x")); err == nil {
			t.Fatalf("%s: the reader sealed", name)
		}
		if err := a.SetSummary("claude", sidA, "nope", "t"); err == nil {
			t.Fatalf("%s: the reader wrote a note", name)
		}
	}
	// The mode is still checked.
	if _, err := (Config{Encryption: ModeNone, Dir: store, Host: "lab"}).OpenRead(); err == nil {
		t.Fatal("OpenRead ignored the recorded mode")
	}
}
