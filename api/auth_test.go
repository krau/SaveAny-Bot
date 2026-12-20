package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTokenLoginRateLimit(t *testing.T) {
	s := &server{
		deps:   Deps{WebToken: "expected-token"},
		logins: newLoginLimiter(),
	}

	for i := range 5 {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/token?token=wrong", nil)
		req.RemoteAddr = "198.51.100.10:12345"
		rec := httptest.NewRecorder()
		s.tokenLogin(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want %d", i+1, rec.Code, http.StatusUnauthorized)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/token?token=expected-token", nil)
	req.RemoteAddr = "198.51.100.10:12346"
	rec := httptest.NewRecorder()
	s.tokenLogin(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("throttled attempt: status = %d, want %d", rec.Code, http.StatusTooManyRequests)
	}
}
