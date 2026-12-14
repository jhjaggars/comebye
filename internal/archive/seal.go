package archive

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"filippo.io/age"
	"filippo.io/age/agessh"
)

// Segments are encrypted with age (filippo.io/age): each segment is an age
// file, so `age -d -i identity.key` can read one after the 5-byte segment
// prefix is stripped, and the archive is not tied to a Comebye-only format.
//
// Recipients: any number, of three kinds: post-quantum age keys
// ("age1pq1...", ML-KEM-768 + X25519), classic age keys ("age1...") and SSH
// public keys ("ssh-ed25519 ...", "ssh-rsa ..."). age refuses to encrypt to
// a post-quantum key alongside a classic or SSH one, so a list mixing them
// is refused when it is parsed (ParseRecipients). A segment is
// decryptable by the identity of any one recipient it was written for. To
// add a recipient later (for example a shared homelab identity), add it to
// the recipient list: only segments written afterwards include it; older
// segments stay readable with the original identity, or can be re-wrapped
// with `comebye archive rewrap` (see docs/archive.md).
//
// Identities: native age identities ("AGE-SECRET-KEY-PQ-1..." or
// "AGE-SECRET-KEY-1...", one or many in a file, so old and new can sit side
// by side and a store holding both kinds of segment opens with one file) or an unencrypted OpenSSH
// private key. Passphrase-protected SSH keys and plugin identities
// (age-plugin-yubikey, ...) are not wired in yet.

// Encryption modes. The mode is chosen explicitly in the configuration and
// recorded in the archive (see EnsureMode); an archive is never silently a
// mixture.
const (
	ModeAge  = "age"  // every segment is an age file
	ModeNone = "none" // segments are zstd only: the archive must live only where something else encrypts it
)

// Sealer encrypts a segment's bytes.
type Sealer interface {
	Seal(plain []byte) ([]byte, error)
	// Mode is ModeAge or ModeNone; it picks the segment magic.
	Mode() string
}

// Opener decrypts them.
type Opener interface {
	Open(sealed []byte) ([]byte, error)
	Mode() string
}

// NoneSealer is the no-encryption mode: segments hold the same header and
// zstd bytes, without the age layer.
type NoneSealer struct{}

func (NoneSealer) Seal(plain []byte) ([]byte, error) { return plain, nil }
func (NoneSealer) Open(b []byte) ([]byte, error)     { return b, nil }
func (NoneSealer) Mode() string                      { return ModeNone }

// GenerateIdentity returns a new post-quantum age identity (secret,
// "AGE-SECRET-KEY-PQ-1...": ML-KEM-768 + X25519) and its recipient (public,
// "age1pq1..."). age 1.3 and later, and every Comebye release, can decrypt
// what it seals.
func GenerateIdentity() (identity, recipient string, err error) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return "", "", err
	}
	return id.String(), id.Recipient().String(), nil
}

// ParseRecipients reads recipients from a literal list (comma or newline
// separated) or, when spec names a file, from that file (one per line, #
// comments allowed). It rejects an empty list, and a list that mixes a
// post-quantum recipient with classic or SSH ones: age cannot encrypt to
// both, and finding that out at configuration time beats every segment
// failing to seal.
func ParseRecipients(spec string) ([]age.Recipient, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, errors.New("archive: no recipients")
	}
	text := spec
	if !strings.HasPrefix(spec, "age1") && !strings.HasPrefix(spec, "ssh-") && !strings.Contains(spec, "\n") && !strings.Contains(spec, ",") {
		b, err := os.ReadFile(expand(spec))
		if err != nil {
			return nil, err
		}
		text = string(b)
	}
	var out []age.Recipient
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == '\n' }) {
		line := strings.TrimSpace(part)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		switch {
		case strings.HasPrefix(line, "age1pq1"):
			r, err := age.ParseHybridRecipient(line)
			if err != nil {
				return nil, fmt.Errorf("archive: bad post-quantum age recipient: %w", err)
			}
			out = append(out, r)
		case strings.HasPrefix(line, "age1"):
			// Classic X25519 keys. age deprecates ParseX25519Recipient in
			// favour of post-quantum keys, and a later release may refuse
			// to encrypt to them; Comebye still accepts them (with a
			// warning, see ClassicWarning) so that existing stores and
			// their writers keep working until they switch.
			r, err := age.ParseX25519Recipient(line)
			if err != nil {
				return nil, fmt.Errorf("archive: bad age recipient: %w", err)
			}
			out = append(out, r)
		case strings.HasPrefix(line, "ssh-"):
			r, err := agessh.ParseRecipient(line)
			if err != nil {
				return nil, fmt.Errorf("archive: bad ssh recipient: %w", err)
			}
			out = append(out, r)
		default:
			return nil, fmt.Errorf("archive: unsupported recipient %q (want age1... or ssh-...)", clip(line, 20))
		}
	}
	if len(out) == 0 {
		return nil, errors.New("archive: no recipients found")
	}
	pq := 0
	for _, r := range out {
		if _, ok := r.(*age.HybridRecipient); ok {
			pq++
		}
	}
	if pq > 0 && pq < len(out) {
		return nil, fmt.Errorf("archive: %d post-quantum (age1pq1...) and %d classic (age1... or ssh-...) recipients: age cannot encrypt to both kinds at once; list only one kind", pq, len(out)-pq)
	}
	return out, nil
}

// ClassicWarning returns a warning when rcpts include classic (X25519 or
// SSH) recipients, "" when they are all post-quantum. Segments sealed to a
// classic key could be recorded now and opened later by a quantum computer,
// and age plans to stop encrypting to them.
func ClassicWarning(rcpts []age.Recipient) string {
	n := 0
	for _, r := range rcpts {
		if _, ok := r.(*age.HybridRecipient); !ok {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	what := "a classic recipient"
	if n > 1 {
		what = fmt.Sprintf("%d classic recipients", n)
	}
	return "the archive is sealed to " + what + " (age1... or ssh-...), which is not post-quantum and which age plans to stop encrypting to; switch to a post-quantum key (`comebye archive keygen`, see \"Post-quantum keys\" in docs/archive.md)"
}

type ageSealer struct{ rcpts []age.Recipient }

// NewSealer encrypts to every recipient in spec (see ParseRecipients).
func NewSealer(spec string) (Sealer, error) {
	r, err := ParseRecipients(spec)
	if err != nil {
		return nil, err
	}
	return &ageSealer{r}, nil
}

func (s *ageSealer) Mode() string { return ModeAge }

func (s *ageSealer) Seal(plain []byte) ([]byte, error) {
	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, s.rcpts...)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(plain); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// readOnlySealer stands in for the sealer when an archive is opened only to
// be read (Config.OpenRead): it knows the mode, so segment magic is checked
// as usual, but refuses to seal.
type readOnlySealer struct{ mode string }

func (r readOnlySealer) Mode() string { return r.mode }

func (r readOnlySealer) Seal([]byte) ([]byte, error) {
	return nil, errors.New("archive: opened for reading only; writing needs recipients (COMEBYE_ARCHIVE_RECIPIENT or --recipient)")
}

type ageOpener struct{ ids []age.Identity }

// ParseIdentities reads identities from text (a file's contents).
func ParseIdentities(text string) ([]age.Identity, error) {
	ids, err := age.ParseIdentities(strings.NewReader(text))
	if err == nil && len(ids) > 0 {
		return ids, nil
	}
	if strings.Contains(text, "PRIVATE KEY") {
		id, serr := agessh.ParseIdentity([]byte(text))
		if serr != nil {
			return nil, fmt.Errorf("archive: ssh identity: %w (passphrase-protected SSH keys are not supported yet)", serr)
		}
		return []age.Identity{id}, nil
	}
	if err == nil {
		err = errors.New("no identities found")
	}
	return nil, fmt.Errorf("archive: %w", err)
}

// NewOpener decrypts with any of the identities in text.
func NewOpener(identityText string) (Opener, error) {
	ids, err := ParseIdentities(identityText)
	if err != nil {
		return nil, err
	}
	return &ageOpener{ids}, nil
}

func (o *ageOpener) Mode() string { return ModeAge }

func (o *ageOpener) Open(sealed []byte) ([]byte, error) {
	r, err := age.Decrypt(bytes.NewReader(sealed), o.ids...)
	if err != nil {
		return nil, fmt.Errorf("archive: cannot decrypt (wrong identity, or the object was altered): %w", err)
	}
	return io.ReadAll(r)
}

// RecipientsOf returns the public recipients of the native identities in
// text (for a config that has only the identity), post-quantum and classic.
// A file holding both kinds gives a mixed list, which ParseRecipients
// refuses: such a configuration must name its recipient explicitly.
func RecipientsOf(identityText string) (string, error) {
	ids, err := ParseIdentities(identityText)
	if err != nil {
		return "", err
	}
	var out []string
	for _, id := range ids {
		switch x := id.(type) {
		case *age.HybridIdentity:
			out = append(out, x.Recipient().String())
		case *age.X25519Identity:
			out = append(out, x.Recipient().String())
		}
	}
	if len(out) == 0 {
		return "", errors.New("archive: the identity has no native age recipient; pass the public key explicitly")
	}
	return strings.Join(out, ","), nil
}
