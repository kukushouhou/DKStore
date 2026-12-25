package i18n

import (
	"testing"
)

func TestBatch4D_P150_P215_InlineDetailLocalizeAndStructuredTitle(t *testing.T) {
	// 1. Inline @msg: with prefix and suffix must be decoded cleanly
	embedded := "prefix error: " + EngineDetail(MsgTransportInvalidPath) + " (trailing)"
	zh := LocalizeDetail(ZhCN, embedded)
	en := LocalizeDetail(EnUS, embedded)
	if zh == embedded || en == embedded || zh == en {
		t.Fatalf("inline @msg: not decoded properly: zh=%q en=%q", zh, en)
	}

	// 2. APIErrorMessage not_found preserves fallback
	if got := APIErrorMessage(EnUS, "not_found", "Container nginx not found"); got != "Container nginx not found" {
		t.Fatalf("expected fallback preserved for not_found, got %q", got)
	}

	// 3. FormatStructuredUpdateError preserves English stage titles > 24 runes
	st := FormatStructuredUpdateError(EnUS, "verify_failed", "container exited immediately")
	if st.Title == "Update failed" {
		t.Fatalf("expected English stage title preserved instead of generic 'Update failed', got %+v", st)
	}
}
