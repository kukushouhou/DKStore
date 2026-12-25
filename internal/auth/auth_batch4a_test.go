package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kukushouhou/DKStore/internal/hostauth"
	"github.com/kukushouhou/DKStore/internal/store"
)

func TestBatch4A_P11_HashCacheFailClosedAndNoDigestMatch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	svc := New(st, fakeHost{mode: hostauth.ModeDocker})
	rec := httptest.NewRecorder()
	if err := svc.Setup(ctx, rec, "secret123"); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	ck := sessionCookie(rec)
	if ck == nil {
		t.Fatal("expected session cookie")
	}

	// 1. Raw token digest in cookie MUST NOT authenticate (removes direct digest match leak)
	digestReq := httptest.NewRequest(http.MethodGet, "/", nil)
	digestReq.AddCookie(&http.Cookie{Name: cookieName, Value: hashSessionToken(ck.Value)})
	if ok, _ := svc.Authorize(ctx, digestReq); ok {
		t.Fatal("cookie containing session digest directly MUST NOT authenticate")
	}

	// 2. Real token works even if DB is subsequently closed (in-memory hash cache)
	validReq := httptest.NewRequest(http.MethodGet, "/", nil)
	validReq.AddCookie(ck)
	_ = st.Close()
	if stInfo := svc.Status(ctx, validReq); stInfo.Mode != ModePassword || !stInfo.Authenticated {
		t.Fatalf("expected cached hash to keep user authenticated, got %+v", stInfo)
	}

	// 3. Uncached service hitting DB error MUST fail closed (NOT return setup_required)
	svcUncached := New(st, fakeHost{mode: hostauth.ModeDocker})
	if stInfo := svcUncached.Status(ctx, httptest.NewRequest(http.MethodGet, "/", nil)); stInfo.Mode == ModeSetupRequired {
		t.Fatalf("DB error on uncached service MUST NOT drop back to setup_required, got %+v", stInfo)
	}
}
