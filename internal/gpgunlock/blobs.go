package gpgunlock

import (
	"errors"
	"os"
	"sort"
)

// One passphrase blob per passkey. Each passkey has its own PRF secret, so
// its own K, and the blob made under that K opens only with it. The host
// keeps them in gpg-blobs.json by credential id and picks the one the
// answer's passkey names. The blob format and its crypto are as before.
//
// A host set up before this kept a single gpg-blob.json. It belongs to the
// passkey that made it, which the file does not say: the first unlock whose
// K opens it (and whose passphrase signs) records it under that passkey's
// id and removes the old file.

const fileBlobs = "gpg-blobs.json"

type blobsFile struct {
	Blobs map[string]Blob `json:"blobs"`
}

// blobs returns the per-passkey blobs (an empty map when none).
func (h *Host) blobs() (map[string]Blob, error) {
	var f blobsFile
	if err := h.readJSON(fileBlobs, &f); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if f.Blobs == nil {
		f.Blobs = map[string]Blob{}
	}
	return f.Blobs, nil
}

// putBlob stores the blob for one passkey, keeping the others.
func (h *Host) putBlob(credID string, b Blob) error {
	m, err := h.blobs()
	if err != nil {
		return err
	}
	m[credID] = b
	return h.writeJSON(fileBlobs, blobsFile{Blobs: m})
}

// legacyBlob reads a single gpg-blob.json from before one blob per passkey.
func (h *Host) legacyBlob() (*Blob, bool) {
	var b Blob
	if h.readJSON(fileBlob, &b) != nil {
		return nil, false
	}
	return &b, true
}

// HasBlob reports whether any passphrase blob is stored (for any passkey,
// or the single one from before one blob per passkey).
func (h *Host) HasBlob() bool {
	if m, err := h.blobs(); err == nil && len(m) > 0 {
		return true
	}
	_, ok := h.legacyBlob()
	return ok
}

// HasBlobFor reports whether the passkey with this credential id has its
// own passphrase blob here.
func (h *Host) HasBlobFor(credID string) bool {
	m, err := h.blobs()
	if err != nil {
		return false
	}
	_, ok := m[credID]
	return ok
}

// BlobCreds lists the credential ids that have a blob here, sorted.
func (h *Host) BlobCreds() []string {
	m, _ := h.blobs()
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// PasskeyStatus is one pinned passkey in `comebye gpg status`.
type PasskeyStatus struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	HasBlob bool   `json:"has_blob"`
}
