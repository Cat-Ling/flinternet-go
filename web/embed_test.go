package web_test

import (
	"io/fs"
	"testing"

	"github.com/flinternet/flinternet/web"
)

func TestEmbeddedStaticAssets(t *testing.T) {
	staticFS, err := web.StaticFS()
	if err != nil {
		t.Fatalf("StaticFS failed: %v", err)
	}
	staticRequired := []string{
		"style.css",
		"app.js",
		"masonry.pkgd.min.js",
		"hls.light.min.js",
		"favicon.ico",
	}
	for _, name := range staticRequired {
		data, err := fs.ReadFile(staticFS, name)
		if err != nil {
			t.Fatalf("missing embedded static asset %q: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("embedded static asset %q is empty", name)
		}
	}
}
