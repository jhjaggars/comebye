package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif" // pages image decodes GIF
	"image/jpeg"
	_ "image/png" // and PNG
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/netguard"
)

// pages image ID URL [--alt TEXT]: fetch a photo for a Page on this host,
// through the public-only dialer, shrink it and store it with the Page
// (POST /api/pages/{id}/images). It prints the name the hub gives it,
// cbimg:NAME, for an edit to use as <img src="cbimg:NAME" alt="...">. A Page's
// chat helper may run it only while the user has let it edit.
//
// WebP is not decoded: golang.org/x/image is not a dependency.

const (
	imageFetchMax     = 8 << 20 // the photo as fetched
	imageMaxPixels    = 50e6    // width × height, before decoding it
	imageOutMaxWidth  = 640
	imageOutMaxHeight = 2048
	imageOutQuality   = 75
	imageFetchTimeout = 30 * time.Second
)

// imageClient is the client pages image fetches with (tests replace it).
var imageClient = func() *http.Client {
	return netguard.Client(netguard.Options{Timeout: imageFetchTimeout, MaxRedirects: 5})
}

// fetchImage gets a photo from a public http(s) URL: an image/* answer of at
// most imageFetchMax bytes.
func fetchImage(raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("want an http or https URL, not %q", raw)
	}
	if u.User != nil {
		return nil, errors.New("the URL must not carry a user name or password")
	}
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "image/jpeg,image/png,image/gif;q=0.9,image/*;q=0.5")
	req.Header.Set("User-Agent", "comebye-cli/1 (pages image)")
	resp, err := imageClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %v", u.Redacted(), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: the site answered %s", u.Redacted(), resp.Status)
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if !strings.HasPrefix(mt, "image/") {
		if mt == "" {
			mt = "no content type"
		}
		return nil, fmt.Errorf("fetch %s: not an image (%s); give the URL of the image itself, not the page it is on", u.Redacted(), mt)
	}
	if resp.ContentLength > imageFetchMax {
		return nil, fmt.Errorf("the image is %s; at most %s", humanSize(resp.ContentLength), humanSize(imageFetchMax))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, imageFetchMax+1))
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %v", u.Redacted(), err)
	}
	if len(b) > imageFetchMax {
		return nil, fmt.Errorf("the image is larger than %s", humanSize(imageFetchMax))
	}
	return b, nil
}

// shrinkImage decodes a JPEG, PNG or GIF and gives a JPEG at most
// imageOutMaxWidth wide (and imageOutMaxHeight high), at quality 75.
// Transparency becomes white.
func shrinkImage(b []byte) ([]byte, image.Point, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, image.Point{}, errors.New("the image is not a JPEG, PNG or GIF (WebP and SVG are not supported)")
	}
	if cfg.Width < 1 || cfg.Height < 1 || float64(cfg.Width)*float64(cfg.Height) > imageMaxPixels {
		return nil, image.Point{}, fmt.Errorf("the %s is %d×%d pixels: too large to decode", format, cfg.Width, cfg.Height)
	}
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, image.Point{}, fmt.Errorf("the %s does not decode: %v", format, err)
	}
	sb := src.Bounds()
	w, h := sb.Dx(), sb.Dy()
	scale := 1.0
	if w > imageOutMaxWidth {
		scale = float64(imageOutMaxWidth) / float64(w)
	}
	if s := float64(imageOutMaxHeight) / float64(h); float64(h)*scale > imageOutMaxHeight {
		scale = s
	}
	dw, dh := max(1, int(float64(w)*scale+0.5)), max(1, int(float64(h)*scale+0.5))
	dw, dh = min(dw, imageOutMaxWidth), min(dh, imageOutMaxHeight)
	// On white first, so a transparent PNG or GIF is not black.
	flat := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(flat, flat.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(flat, flat.Bounds(), src, sb.Min, draw.Over)
	out := flat
	if dw != w || dh != h {
		out = boxShrink(flat, dw, dh)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: imageOutQuality}); err != nil {
		return nil, image.Point{}, err
	}
	return buf.Bytes(), image.Pt(dw, dh), nil
}

// boxShrink scales src down to dw×dh, each output pixel the average of the
// source pixels it covers (an area filter: no aliasing on photos).
func boxShrink(src *image.RGBA, dw, dh int) *image.RGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		y0, y1 := y*sh/dh, max((y+1)*sh/dh, y*sh/dh+1)
		for x := 0; x < dw; x++ {
			x0, x1 := x*sw/dw, max((x+1)*sw/dw, x*sw/dw+1)
			var r, g, b, n uint64
			for sy := y0; sy < y1 && sy < sh; sy++ {
				row := src.Pix[sy*src.Stride:]
				for sx := x0; sx < x1 && sx < sw; sx++ {
					p := row[sx*4:]
					r += uint64(p[0])
					g += uint64(p[1])
					b += uint64(p[2])
					n++
				}
			}
			o := dst.Pix[y*dst.Stride+x*4:]
			o[0], o[1], o[2], o[3] = uint8(r/n), uint8(g/n), uint8(b/n), 255
		}
	}
	return dst
}

// pagesImage runs pages image ID URL.
func pagesImage(e *Env, c *client, pos []string, o pagesOpts) error {
	if len(pos) != 2 {
		return usageErr(`want pages image ID URL [--alt "what the photo shows"]`)
	}
	raw, err := fetchImage(pos[1])
	if err != nil {
		return err
	}
	jpg, size, err := shrinkImage(raw)
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/pages/"+url.PathEscape(pos[0])+"/images", nil, rawBody{ctype: "image/jpeg", data: jpg})
	if err != nil {
		return err
	}
	if o.json {
		return rawJSON(e, data)
	}
	var r struct {
		Name   string `json:"name"`
		Bytes  int    `json:"bytes"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	if r.Width == 0 {
		r.Width, r.Height = size.X, size.Y
	}
	fmt.Fprintln(e.Stdout, r.Name)
	alt := strings.TrimSpace(o.alt)
	if alt == "" {
		alt = "WHAT IT SHOWS"
	}
	fmt.Fprintf(e.Stderr, "Stored with %s (%d×%d, %s). Use it in an edit, with alt text:\n  <img src=\"%s\" alt=\"%s\" width=\"%s\" height=\"%s\">\n",
		pos[0], r.Width, r.Height, humanSize(int64(r.Bytes)), r.Name, html.EscapeString(alt), strconv.Itoa(r.Width), strconv.Itoa(r.Height))
	return nil
}
