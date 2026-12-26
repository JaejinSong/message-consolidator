package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestManualScanUsesInjectedAdmission(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		called := false
		api := NewAPI(nil, func(_ context.Context, _, lang string) bool {
			called = true
			if lang != "Korean" {
				t.Errorf("lang = %q", lang)
			}
			return accepted
		}, nil, nil, nil, nil, nil)
		response := httptest.NewRecorder()
		api.HandleManualScan(response, httptest.NewRequest(http.MethodPost, "/scan", nil))
		want := http.StatusServiceUnavailable
		if accepted {
			want = http.StatusOK
		}
		if !called || response.Code != want {
			t.Errorf("called=%v status=%d want=%d", called, response.Code, want)
		}
	}
}
