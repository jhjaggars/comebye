package openclaw

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Identity is this comebye host's device key for OpenClaw gateways. A
// gateway pairs a device once (`openclaw devices approve`) and then issues
// it a device token; the key signs every connect challenge.
type Identity struct {
	priv ed25519.PrivateKey
}

// LoadIdentity reads the Ed25519 key at path, creating it (mode 0600) when
// it does not exist.
func LoadIdentity(path string) (*Identity, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		out := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		if err := writeFileAtomic(path, out); err != nil {
			return nil, err
		}
		return &Identity{priv: priv}, nil
	}
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, fmt.Errorf("%s: not a PEM key", path)
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	priv, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s: not an Ed25519 key", path)
	}
	return &Identity{priv: priv}, nil
}

// NewIdentity wraps a key (tests).
func NewIdentity(priv ed25519.PrivateKey) *Identity { return &Identity{priv: priv} }

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// PublicKey is the raw public key, base64url without padding, as the
// gateway wants it.
func (id *Identity) PublicKey() string {
	return b64url(id.priv.Public().(ed25519.PublicKey))
}

// DeviceID is the hex SHA-256 of the raw public key: the gateway derives
// the same and refuses a connect whose device.id differs.
func (id *Identity) DeviceID() string {
	sum := sha256.Sum256(id.priv.Public().(ed25519.PublicKey))
	return hex.EncodeToString(sum[:])
}

// authPayload is the v3 device-auth string the gateway verifies
// (buildDeviceAuthPayloadV3 in OpenClaw's gateway client):
// v3|device|client|mode|role|scopes|signedAt|token|nonce|platform|family,
// with platform and family trimmed and lowercased.
func authPayload(deviceID, clientID, clientMode, role string, scopes []string, signedAt int64, token, nonce, platform, family string) string {
	return strings.Join([]string{
		"v3", deviceID, clientID, clientMode, role, strings.Join(scopes, ","),
		strconv.FormatInt(signedAt, 10), token, nonce,
		strings.ToLower(strings.TrimSpace(platform)), strings.ToLower(strings.TrimSpace(family)),
	}, "|")
}

// Sign signs payload and returns the base64url signature.
func (id *Identity) Sign(payload string) string {
	return b64url(ed25519.Sign(id.priv, []byte(payload)))
}

// writeFileAtomic writes b to path, mode 0600, through a rename.
func writeFileAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}
