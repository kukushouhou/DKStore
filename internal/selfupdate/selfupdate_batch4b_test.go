package selfupdate

import (
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBatch4B_P22_PEOverflowAndArBounds(t *testing.T) {
	// Crafted MZ header with peOff = 0xFFFFFFFF (would overflow 32-bit int on armv7)
	pe := make([]byte, 0x50)
	pe[0] = 'M'
	pe[1] = 'Z'
	binary.LittleEndian.PutUint32(pe[0x3c:0x40], 0xffffffff)
	if isPE(pe) {
		t.Fatal("crafted PE with 0xffffffff e_lfanew must be rejected without panic")
	}

	// Crafted ar header with huge size > len(data)
	ar := append([]byte("!<arch>\n"), make([]byte, 60)...)
	copy(ar[8:24], "data.tar.gz/    ")
	copy(ar[56:66], "9999999999")
	ar[66] = 0x60
	ar[67] = 0x0a
	if _, err := extractFromAr(ar, 0); err == nil {
		t.Fatal("oversized ar member must return error without panic")
	}
}

func TestBatch4B_P22_DownloadSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "9999999999")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := New(nil, nil, t.TempDir(), nil)
	err := svc.downloadWithResume(t.Context(), srv.URL+"/pkg.tar.gz", t.TempDir()+"/pkg.part", "", 0)
	if err == nil {
		t.Fatal("expected download exceeding maxExtractedBinaryBytes to fail")
	}
}
