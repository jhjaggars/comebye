package pages

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
)

// Thumbnails: the gallery's picture of a page, made by the publisher's own
// `comebye publish` (headless Chrome, one light and one dark) and sent after
// the version is stored. They are images rendered from agent HTML, so:
//   - only a PNG is accepted, checked by decoding its header: at most
//     thumbMaxBytes each and thumbMaxW x thumbMaxH pixels;
//   - sending one is changing the page: the user, a coordinator or the
//     page's publisher, as for publishing a version;
//   - they are served as image/png with nosniff and a sandboxing policy,
//     under the same read rule as the skeleton (the user, a coordinator, or
//     an agent of the page's own host);
//   - they count against the page quota.

const (
	ThumbMaxBytes = 96 << 10
	thumbMaxW     = 800
	thumbMaxH     = 600
)

var thumbSchemes = []string{"light", "dark"}

func (st *PageStore) ThumbPath(id string, n int, scheme string) string {
	return filepath.Join(st.Dir, id, "v"+strconv.Itoa(n)+".thumb-"+scheme+".png")
}

func (st *PageStore) dropThumbs(id string, n int) {
	for _, sc := range thumbSchemes {
		_ = os.Remove(st.ThumbPath(id, n, sc))
	}
}

var errThumbBad = errors.New("bad_thumb")

// checkThumb: a PNG within the caps.
func CheckThumb(b []byte) error {
	if len(b) == 0 || len(b) > ThumbMaxBytes {
		return fmt.Errorf("%w: a thumbnail is a PNG of at most %d KiB", errThumbBad, ThumbMaxBytes>>10)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("%w: not a PNG", errThumbBad)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > thumbMaxW || cfg.Height > thumbMaxH {
		return fmt.Errorf("%w: at most %dx%d pixels", errThumbBad, thumbMaxW, thumbMaxH)
	}
	return nil
}

// putThumbs keeps the thumbnails of version n (scheme -> PNG) and records
// them in the index.
func (st *PageStore) PutThumbs(id string, n int, imgs map[string][]byte, who PageWho) error {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	for i, p := range st.Data.Pages {
		if p.ID != id {
			continue
		}
		if !who.MayChange(p) {
			return ErrPageForbidden
		}
		hi := -1
		for j, v := range p.History {
			if v.N == n {
				hi = j
			}
		}
		if hi < 0 {
			return ErrPageNotFound
		}
		v := p.History[hi]
		var total int64
		for _, q := range st.Data.Pages {
			for _, w := range q.History {
				total += w.Size + w.ThumbSize
			}
		}
		total -= v.ThumbSize
		var size int64
		for _, b := range imgs {
			size += int64(len(b))
		}
		if total+size > st.quota {
			return ErrPageQuota
		}
		if st.Dir != "" {
			for sc, b := range imgs {
				if err := writeBodyFile(st.ThumbPath(id, n, sc), b); err != nil {
					return err
				}
			}
		}
		v.Thumbs, v.ThumbSize = nil, 0
		for _, sc := range thumbSchemes {
			if b, ok := imgs[sc]; ok {
				v.Thumbs = append(v.Thumbs, sc)
				v.ThumbSize += int64(len(b))
			} else if st.Dir != "" {
				if _, err := os.Stat(st.ThumbPath(id, n, sc)); err == nil {
					v.Thumbs = append(v.Thumbs, sc)
				}
			}
		}
		prev := st.Data
		np := p
		np.History = append([]PageVersion(nil), p.History...)
		np.History[hi] = v
		st.Data.Pages = append([]Page(nil), prev.Pages...)
		st.Data.Pages[i] = np
		if err := st.saveLocked(); err != nil {
			st.Data = prev
			return err
		}
		return nil
	}
	return ErrPageNotFound
}
