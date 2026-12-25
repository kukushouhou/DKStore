package hostauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBatch4A_P12_CanceledContextNotCachedAndIPv6Zone(t *testing.T) {
	v := New(ModeSynology, nil, nil)
	calls := 0

	cctx, cancel := context.WithCancel(context.Background())
	cancel()

	res1 := v.cached(cctx, "syno|tok1", func() Result {
		calls++
		return Result{OK: false, Reason: ReasonSessionInvalid}
	})
	if res1.OK {
		t.Fatal("expected failed result on canceled ctx")
	}

	// Subsequent call with live context must NOT hit negative cache from canceled request
	res2 := v.cached(context.Background(), "syno|tok1", func() Result {
		calls++
		return Result{OK: true, User: "admin"}
	})
	if !res2.OK || calls != 2 {
		t.Fatalf("canceled request polluted negative cache: res2=%+v calls=%d", res2, calls)
	}

	// P2-1: IPv6 zone stripped in EffectiveClientIP
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "[fe80::1%eth0]:12345"
	if got := EffectiveClientIP(context.Background(), req); got != "fe80::1" {
		t.Fatalf("expected zone-stripped IPv6 fe80::1, got %q", got)
	}
}
