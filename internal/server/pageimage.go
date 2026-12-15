package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// Page chat v2, slice 4 (issue #164): photos in a Page.
//
//	POST /api/pages/{id}/images   {"jpeg": "<base64 of a JPEG>"}
//
// (JSON, as every POST to the hub is: the JSON-only rule is part of its
// cross-site defence.)
//
// A Page cannot load a remote image (its CSP allows img-src data: and blob:
// only), so a photo is stored with the Page. `comebye pages image ID URL`
// fetches the photo on the caller's host through the public-only dialer,
// shrinks it to a JPEG at most pageImageMaxWidth wide and sends it here. The
// hub decodes it and encodes it again (so what it keeps is a plain JPEG, with
// no metadata), keeps it under <pages>/<id>/img/<name>.jpg and answers with
// its name, cbimg:<12 hex of its SHA-256>. An edit or a publish then writes
// <img src="cbimg:NAME" alt="...">, and the hub puts the data: URI in when it
// stores the version (inlineImages), so the base64 never passes through the
// agent. Reading a body back with images=names (what `comebye pages show
// --body` asks for) gives the names again (collapseImages), and the edit
// route applies edits to that form.
//
// Who may add one is who may edit the Page: the user, its publisher, a
// coordinator, and its chat helper while the user's grant is on. The route
// is listed in chatRoutes as the helper's own Page.

const (
	pageImageMaxWidth  = 640
	pageImageMaxHeight = 2048
	pageImageMaxBytes  = 1 << 20 // one stored image, after the shrink
	pageImageMaxCount  = 64      // images kept per Page
	pageImageRate      = 20      // images per caller per minute
	pageImageQuality   = 75
)

// pageImageRefRE finds an image reference where a document names an
// image's source: src="cbimg:NAME", src='cbimg:NAME', src=cbimg:NAME and
// Markdown's ](cbimg:NAME). Group 1 is what comes before the name, group 2
// the name.
var pageImageRefRE = regexp.MustCompile(`((?i:src)\s*=\s*["']?|\]\()cbimg:([0-9A-Za-z_-]{1,64})`)

// pageImageNameRE is a stored image's name.
var pageImageNameRE = regexp.MustCompile(`^[0-9a-f]{12}$`)

// pageDataJPEGRE finds a JPEG data: URI the hub may have put in.
var pageDataJPEGRE = regexp.MustCompile(`data:image/jpeg;base64,([A-Za-z0-9+/]+=*)`)

// errUnknownImage is a cbimg: name the Page has no image for.
type errUnknownImage struct{ name string }

func (e errUnknownImage) Error() string {
	return fmt.Sprintf("the page has no image cbimg:%s: add it first with comebye pages image", e.name)
}

// pageImageName is the name of a stored JPEG.
func pageImageName(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:6])
}

func (st *pageStore) imageDir(id string) string { return filepath.Join(st.dir, id, "img") }

// imageMem keeps images for a store with no directory (tests, a hub with
// no state directory).
var imageMem = struct {
	sync.Mutex
	m map[*pageStore]map[string][]byte // "<id>/<name>"
}{m: map[*pageStore]map[string][]byte{}}

// putImage keeps a JPEG with the Page and gives its name.
func (st *pageStore) putImage(id string, b []byte) (string, error) {
	name := pageImageName(b)
	if st.dir == "" {
		imageMem.Lock()
		defer imageMem.Unlock()
		m := imageMem.m[st]
		if m == nil {
			m = map[string][]byte{}
			imageMem.m[st] = m
		}
		n := 0
		for k := range m {
			if strings.HasPrefix(k, id+"/") {
				n++
			}
		}
		if _, ok := m[id+"/"+name]; !ok && n >= pageImageMaxCount {
			return "", errPageFull
		}
		m[id+"/"+name] = b
		return name, nil
	}
	dir := st.imageDir(id)
	path := filepath.Join(dir, name+".jpg")
	if _, err := os.Stat(path); err == nil {
		return name, nil
	}
	if ents, err := os.ReadDir(dir); err == nil && len(ents) >= pageImageMaxCount {
		return "", errPageFull
	}
	if err := writeBodyFile(path, b); err != nil {
		return "", err
	}
	return name, nil
}

// image reads one stored image.
func (st *pageStore) image(id, name string) ([]byte, bool) {
	if !pageImageNameRE.MatchString(name) {
		return nil, false
	}
	if st.dir == "" {
		imageMem.Lock()
		defer imageMem.Unlock()
		b, ok := imageMem.m[st][id+"/"+name]
		return b, ok
	}
	b, err := os.ReadFile(filepath.Join(st.imageDir(id), name+".jpg"))
	return b, err == nil
}

// inlineImages puts the data: URI of each stored image a document names
// (cbimg:NAME as an image source) in place of the name. A name the Page has
// no image for is an error, and nothing is stored.
func (st *pageStore) inlineImages(id string, doc []byte) ([]byte, error) {
	if !bytes.Contains(doc, []byte("cbimg:")) {
		return doc, nil
	}
	var bad error
	cache := map[string]string{}
	out := pageImageRefRE.ReplaceAllFunc(doc, func(m []byte) []byte {
		sm := pageImageRefRE.FindSubmatch(m)
		name := string(sm[2])
		uri, ok := cache[name]
		if !ok {
			b, found := st.image(id, name)
			if !found {
				if bad == nil {
					bad = errUnknownImage{name: name}
				}
				return m
			}
			uri = "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(b)
			cache[name] = uri
		}
		return append(append([]byte(nil), sm[1]...), uri...)
	})
	if bad != nil {
		return nil, bad
	}
	return out, nil
}

// collapseImages is inlineImages backwards: each JPEG data: URI that is one
// of the Page's stored images becomes cbimg:NAME again. Others stay.
func (st *pageStore) collapseImages(id string, doc []byte) []byte {
	if !bytes.Contains(doc, []byte("data:image/jpeg;base64,")) {
		return doc
	}
	return pageDataJPEGRE.ReplaceAllFunc(doc, func(m []byte) []byte {
		raw, err := base64.StdEncoding.DecodeString(string(m[len("data:image/jpeg;base64,"):]))
		if err != nil {
			return m
		}
		name := pageImageName(raw)
		if b, ok := st.image(id, name); !ok || !bytes.Equal(b, raw) {
			return m
		}
		return []byte("cbimg:" + name)
	})
}

// dropImages forgets a store's in-memory images (a removed Page's go with
// its directory).
func (st *pageStore) dropImages(id string) {
	if st.dir != "" {
		return
	}
	imageMem.Lock()
	defer imageMem.Unlock()
	for k := range imageMem.m[st] {
		if strings.HasPrefix(k, id+"/") {
			delete(imageMem.m[st], k)
		}
	}
}

// normalizeJPEG decodes a JPEG sent to the hub and encodes it again: what is
// kept is a plain JPEG within the size limits, whatever the sender put in.
func normalizeJPEG(b []byte) ([]byte, image.Point, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, image.Point{}, errors.New("not a JPEG: comebye pages image sends one")
	}
	if cfg.Width > pageImageMaxWidth || cfg.Height > pageImageMaxHeight || cfg.Width < 1 || cfg.Height < 1 {
		return nil, image.Point{}, fmt.Errorf("an image is at most %d px wide and %d px high", pageImageMaxWidth, pageImageMaxHeight)
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, image.Point{}, errors.New("the JPEG does not decode")
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: pageImageQuality}); err != nil {
		return nil, image.Point{}, err
	}
	if out.Len() > pageImageMaxBytes {
		return nil, image.Point{}, fmt.Errorf("an image is at most %d KiB", pageImageMaxBytes>>10)
	}
	return out.Bytes(), img.Bounds().Size(), nil
}

// imageLimiter allows pageImageRate images a minute per caller.
type imageLimiter struct {
	mu sync.Mutex
	at map[string][]time.Time
}

func (l *imageLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.at == nil {
		l.at = map[string][]time.Time{}
	}
	keep := l.at[key][:0]
	for _, t := range l.at[key] {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	if len(keep) >= pageImageRate {
		l.at[key] = keep
		return false
	}
	l.at[key] = append(keep, now)
	return true
}

// handlePageImage: POST /api/pages/{id}/images.
func (s *Server) handlePageImage(w http.ResponseWriter, r *http.Request) {
	if s.pagesOff(w, r) {
		return
	}
	who := s.pageCaller(r)
	p, ok := s.pages.get(r.PathValue("id"))
	if !ok || !who.sees(p) {
		pageErr(w, errPageNotFound)
		return
	}
	asChat := false
	if !who.user && !who.coord && s.chats.helperOf(p.ID, who.agent) {
		if !s.chats.editGranted(p.ID, who.agent) {
			editNotGranted(w)
			return
		}
		who.chatEdit, asChat = p.ID, true
	}
	if !who.mayChange(p) {
		pageErr(w, errPageForbidden)
		return
	}
	if !s.pages.noRate && !s.imageRate.allow(who.rateKey(), time.Now()) {
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"code": "image_rate", "message": "adding images too fast: wait a minute"})
		return
	}
	var body struct {
		JPEG []byte `json:"jpeg"` // base64 in the JSON
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, pageImageMaxBytes*4/3+1<<10)).Decode(&body); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "image_too_large", "message": fmt.Sprintf("an image is at most %d KiB", pageImageMaxBytes>>10)})
			return
		}
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_body", "message": `send {"jpeg": "<base64 of a JPEG>"}: comebye pages image does`})
		return
	}
	if len(body.JPEG) > pageImageMaxBytes {
		writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "image_too_large", "message": fmt.Sprintf("an image is at most %d KiB", pageImageMaxBytes>>10)})
		return
	}
	b, size, err := normalizeJPEG(body.JPEG)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_image", "message": err.Error()})
		return
	}
	name, err := s.pages.putImage(p.ID, b)
	if errors.Is(err, errPageFull) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "images_full", "message": fmt.Sprintf("a page keeps at most %d images", pageImageMaxCount)})
		return
	}
	if err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"code": "image_store", "message": err.Error()})
		return
	}
	if asChat {
		s.audit(r, ledger.AuditEvent{Action: "page.chat_image", OK: true, Detail: fmt.Sprintf("page %s: its chat helper %s added image cbimg:%s (%d bytes), on the user's grant", p.ID, who.agent, name, len(b))})
	}
	writeJSON(w, map[string]any{"page": p.ID, "name": "cbimg:" + name, "bytes": len(b), "width": size.X, "height": size.Y})
}

// pageImageNames lists a Page's stored images (for tests and the API).
func (st *pageStore) imageNames(id string) []string {
	var out []string
	if st.dir == "" {
		imageMem.Lock()
		for k := range imageMem.m[st] {
			if n, ok := strings.CutPrefix(k, id+"/"); ok {
				out = append(out, n)
			}
		}
		imageMem.Unlock()
	} else if ents, err := os.ReadDir(st.imageDir(id)); err == nil {
		for _, e := range ents {
			if n, ok := strings.CutSuffix(e.Name(), ".jpg"); ok {
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return out
}
