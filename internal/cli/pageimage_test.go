package cli

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/netguard"
)

func pngOf(t *testing.T, w, h int, transparent bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if transparent {
				a = 0
			}
			img.Set(x, y, color.NRGBA{uint8(x), uint8(y), 100, a})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// allowServer lets imageClient reach srv (a loopback test server) and
// nothing else that is not public.
func allowServer(t *testing.T, srv *httptest.Server) {
	t.Helper()
	self := netip.MustParseAddrPort(strings.TrimPrefix(srv.URL, "http://"))
	old := imageClient
	imageClient = func() *http.Client {
		return netguard.Client(netguard.Options{Timeout: 5 * time.Second, MaxRedirects: 5, Allow: func(ap netip.AddrPort) bool { return ap == self }})
	}
	t.Cleanup(func() { imageClient = old })
}

func TestFetchImageRefusesPrivateAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngOf(t, 4, 4, false))
	}))
	defer srv.Close()
	// The real client: the test's own loopback server is refused.
	for _, u := range []string{srv.URL + "/a.png", "http://[::1]:9/a.png", "http://10.0.0.1/a.png", "http://192.168.1.1/a.png", "http://169.254.169.254/a.png", "http://100.64.0.1/a.png", "http://100.127.70.128:8741/a.png"} {
		if _, err := fetchImage(u); err == nil || !strings.Contains(err.Error(), "non-public") {
			t.Errorf("fetch %s: %v, want a non-public refusal", u, err)
		}
	}
	for _, u := range []string{"file:///etc/passwd", "ftp://example.com/x", "https://user:pw@example.com/x.png", "notaurl"} {
		if _, err := fetchImage(u); err == nil {
			t.Errorf("fetch %s: accepted", u)
		}
	}
}

func TestFetchImageRechecksRedirects(t *testing.T) {
	port := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-loopback":
			http.Redirect(w, r, "http://127.0.0.2:"+port+"/ok.png", http.StatusFound)
		case "/to-tailnet":
			http.Redirect(w, r, "http://100.64.0.1/ok.png", http.StatusFound)
		case "/to-meta":
			http.Redirect(w, r, "http://169.254.169.254/latest/", http.StatusFound)
		case "/to-lan":
			http.Redirect(w, r, "http://192.168.0.1/", http.StatusFound)
		case "/to-ten":
			http.Redirect(w, r, "http://10.1.2.3/", http.StatusFound)
		case "/to-v6":
			http.Redirect(w, r, "http://[::1]:"+port+"/ok.png", http.StatusFound)
		case "/to-self":
			http.Redirect(w, r, "/ok.png", http.StatusFound)
		case "/ok.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngOf(t, 4, 4, false))
		}
	}))
	defer srv.Close()
	port = strings.Split(srv.URL, ":")[2]
	allowServer(t, srv)
	if _, err := fetchImage(srv.URL + "/to-self"); err != nil {
		t.Fatalf("a redirect to the allowed server: %v", err)
	}
	for _, p := range []string{"/to-loopback", "/to-tailnet", "/to-meta", "/to-lan", "/to-ten", "/to-v6"} {
		if _, err := fetchImage(srv.URL + p); err == nil || !strings.Contains(err.Error(), "non-public") {
			t.Errorf("%s: %v, want a non-public refusal", p, err)
		}
	}
}

func TestFetchImageWantsAnImageOf8MBAtMost(t *testing.T) {
	big := bytes.Repeat([]byte{0}, imageFetchMax+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>"))
		case "/none":
			w.Header()["Content-Type"] = nil
			_, _ = w.Write([]byte{0x89, 'P', 'N', 'G'})
		case "/big-declared":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Content-Length", strconv.Itoa(len(big)))
			_, _ = w.Write(big)
		case "/big-chunked":
			w.Header().Set("Content-Type", "image/jpeg")
			w.(http.Flusher).Flush() // no Content-Length
			_, _ = w.Write(big)
		case "/404":
			http.NotFound(w, r)
		case "/ok":
			w.Header().Set("Content-Type", "image/png; charset=binary")
			_, _ = w.Write(pngOf(t, 4, 4, false))
		}
	}))
	defer srv.Close()
	allowServer(t, srv)
	for p, want := range map[string]string{"/page.html": "not an image (text/html)", "/none": "not an image", "/big-declared": "at most 8.0 MiB", "/big-chunked": "larger than 8.0 MiB", "/404": "404"} {
		if _, err := fetchImage(srv.URL + p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", p, err, want)
		}
	}
	if b, err := fetchImage(srv.URL + "/ok"); err != nil || len(b) == 0 {
		t.Errorf("ok: %v", err)
	}
}

func TestShrinkImageMakesASmallJPEG(t *testing.T) {
	var gifb bytes.Buffer
	pal := image.NewPaletted(image.Rect(0, 0, 900, 300), []color.Color{color.Black, color.White})
	if err := gif.Encode(&gifb, pal, nil); err != nil {
		t.Fatal(err)
	}
	var big bytes.Buffer
	_ = jpeg.Encode(&big, image.NewRGBA(image.Rect(0, 0, 2000, 1500)), nil)
	for name, tc := range map[string]struct {
		in   []byte
		w, h int
	}{
		"wide png":    {pngOf(t, 1280, 960, false), 640, 480},
		"small png":   {pngOf(t, 100, 50, false), 100, 50},
		"jpeg":        {big.Bytes(), 640, 480},
		"gif":         {gifb.Bytes(), 640, 213},
		"tall":        {pngOf(t, 600, 4000, false), 307, 2048},
		"transparent": {pngOf(t, 10, 10, true), 10, 10},
	} {
		out, size, err := shrinkImage(tc.in)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
		if err != nil {
			t.Errorf("%s: output is not a JPEG: %v", name, err)
			continue
		}
		if cfg.Width > 640 || cfg.Width != tc.w || cfg.Height != tc.h || size != image.Pt(cfg.Width, cfg.Height) {
			t.Errorf("%s: %d×%d (said %v), want %d×%d", name, cfg.Width, cfg.Height, size, tc.w, tc.h)
		}
		if name == "transparent" {
			img, _ := jpeg.Decode(bytes.NewReader(out))
			if r, g, b, _ := img.At(5, 5).RGBA(); r>>8 < 240 || g>>8 < 240 || b>>8 < 240 {
				t.Errorf("transparency became %d,%d,%d, want white", r>>8, g>>8, b>>8)
			}
		}
	}
	for name, in := range map[string][]byte{"svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "webp": []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), "junk": []byte("hello")} {
		if _, _, err := shrinkImage(in); err == nil || !strings.Contains(err.Error(), "not a JPEG, PNG or GIF") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
