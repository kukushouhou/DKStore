package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBatch4B_P14_FetchImageURLOversizeAndTransient(t *testing.T) {
	// 1. Oversize > 512 KiB must be rejected (NOT truncated) and transient=false so fallback works
	oversizeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(bytes.Repeat([]byte{0x89}, maxIconBytes+64))
	}))
	defer oversizeSrv.Close()

	ct, data, transient := fetchImageURL(t.Context(), oversizeSrv.Client(), oversizeSrv.URL+"/big.png")
	if len(data) != 0 || ct != "" || transient {
		t.Fatalf("expected oversize icon rejected non-transiently, got ct=%q len=%d transient=%v", ct, len(data), transient)
	}

	// 2. HTTP 429 must mark transient=true so caller does NOT write 24h negative cache
	rlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer rlSrv.Close()

	_, data2, transient2 := fetchImageURL(t.Context(), rlSrv.Client(), rlSrv.URL+"/icon.png")
	if len(data2) != 0 || !transient2 {
		t.Fatalf("expected 429 to mark transient=true, got len=%d transient=%v", len(data2), transient2)
	}
}

func TestBatch4B_P23_StaticAssetPathDetection(t *testing.T) {
	if !isStaticAssetPath("assets/index-abc.js") || !isStaticAssetPath("foo/bar.css") {
		t.Fatal("expected static asset paths to be detected")
	}
	if isStaticAssetPath("containers") || isStaticAssetPath("settings") {
		t.Fatal("SPA routes must not be treated as static asset files")
	}
}
