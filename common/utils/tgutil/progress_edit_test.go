package tgutil

import (
	"testing"
	"time"

	"github.com/krau/SaveAny-Bot/config"
	"golang.org/x/time/rate"
)

func setProgressEditIntervalSeconds(t *testing.T, seconds int) {
	t.Helper()
	cfg := config.C()
	cfg.Telegram.ProgressEditIntervalSeconds = seconds
	config.Set(cfg)
}

func TestProgressEditIntervalClampsToValidRange(t *testing.T) {
	old := config.C()
	t.Cleanup(func() { config.Set(old) })

	for _, tc := range []struct {
		seconds int
		want    time.Duration
	}{
		{0, time.Second},
		{-5, time.Second},
		{1, time.Second},
		{5, 5 * time.Second},
		{60, 60 * time.Second},
		{61, 60 * time.Second},
	} {
		setProgressEditIntervalSeconds(t, tc.seconds)
		if got := progressEditInterval(); got != tc.want {
			t.Errorf("progressEditInterval() with %ds configured = %v, want %v", tc.seconds, got, tc.want)
		}
	}
}

func TestProgressEditLimiterPicksUpIntervalChange(t *testing.T) {
	old := config.C()
	t.Cleanup(func() { config.Set(old) })

	const chatID = int64(-100987654321)
	setProgressEditIntervalSeconds(t, 1)
	limiter := progressEditLimiter(chatID)
	if got, want := limiter.Limit(), rate.Every(time.Second); got != want {
		t.Fatalf("initial limit = %v, want %v", got, want)
	}

	setProgressEditIntervalSeconds(t, 3)
	if got := progressEditLimiter(chatID); got != limiter {
		t.Fatal("progressEditLimiter returned a new limiter for the same chat")
	}
	if got, want := limiter.Limit(), rate.Every(3*time.Second); got != want {
		t.Errorf("limit after config change = %v, want %v", got, want)
	}
}
