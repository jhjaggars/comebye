package server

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
	thumbMaxBytes = 96 << 10
	thumbMaxW     = 800
	thumbMaxH     = 600
)

var thumbSchemes = []string{"light", "dark"}

func (st *pageStore) thumbPath(id string, n int, scheme string) string {
	return filepath.Join(st.dir, id, "v"+strconv.Itoa(n)+".thumb-"+scheme+".png")
}

func (st *pageStore) dropThumbs(id string, n int) {
	for _, sc := range thumbSchemes {
		_ = os.Remove(st.thumbPath(id, n, sc))
	}
}

var errThumbBad = errors.New("bad_thumb")

// checkThumb: a PNG within the caps.
func checkThumb(b []byte) error {
	if len(b) == 0 || len(b) > thumbMaxBytes {
		return fmt.Errorf("%w: a thumbnail is a PNG of at most %d KiB", errThumbBad, thumbMaxBytes>>10)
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
func (st *pageStore) putThumbs(id string, n int, imgs map[string][]byte, who pageWho) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i, p := range st.data.Pages {
		if p.ID != id {
			continue
		}
		if !who.mayChange(p) {
			return errPageForbidden
		}
		hi := -1
		for j, v := range p.History {
			if v.N == n {
				hi = j
			}
		}
		if hi < 0 {
			return errPageNotFound
		}
		v := p.History[hi]
		var total int64
		for _, q := range st.data.Pages {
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
			return errPageQuota
		}
		if st.dir != "" {
			for sc, b := range imgs {
				if err := writeBodyFile(st.thumbPath(id, n, sc), b); err != nil {
					return err
				}
			}
		}
		v.Thumbs, v.ThumbSize = nil, 0
		for _, sc := range thumbSchemes {
			if b, ok := imgs[sc]; ok {
				v.Thumbs = append(v.Thumbs, sc)
				v.ThumbSize += int64(len(b))
			} else if st.dir != "" {
				if _, err := os.Stat(st.thumbPath(id, n, sc)); err == nil {
					v.Thumbs = append(v.Thumbs, sc)
				}
			}
		}
		prev := st.data
		np := p
		np.History = append([]PageVersion(nil), p.History...)
		np.History[hi] = v
		st.data.Pages = append([]Page(nil), prev.Pages...)
		st.data.Pages[i] = np
		if err := st.saveLocked(); err != nil {
			st.data = prev
			return err
		}
		return nil
	}
	return errPageNotFound
}
