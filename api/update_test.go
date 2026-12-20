package api

import (
	"testing"
	"time"

	"github.com/blang/semver"
	"github.com/krau/SaveAny-Bot/config"
	"github.com/unvgo/ghselfupdate"
)

func TestCheckUpdateDockerStillReportsLatest(t *testing.T) {
	origVersion := config.Version
	origDocker := config.Docker
	origDetect := detectLatestRelease
	t.Cleanup(func() {
		config.Version = origVersion
		config.Docker = origDocker
		detectLatestRelease = origDetect
	})

	published := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	config.Version = "1.0.0-beta.13"
	config.Docker = "true"
	detectLatestRelease = func(slug string) (*ghselfupdate.Release, bool, error) {
		return &ghselfupdate.Release{
			Version:       semver.MustParse("1.0.0"),
			ReleaseNotes:  "v1.0.0 release notes",
			AssetURL:      "https://example.com/saveany-bot",
			AssetByteSize: 1024,
			PublishedAt:   &published,
		}, true, nil
	}

	info, err := checkUpdate()
	if err != nil {
		t.Fatalf("checkUpdate: %v", err)
	}
	if !info.Docker {
		t.Fatalf("Docker = false, want true")
	}
	if info.Updatable {
		t.Fatalf("Updatable = true, want false")
	}
	if info.Available {
		t.Fatalf("Available = true, want false")
	}
	if info.ReasonCode != "docker" {
		t.Fatalf("ReasonCode = %q, want docker", info.ReasonCode)
	}
	if info.Latest != "1.0.0" {
		t.Fatalf("Latest = %q, want 1.0.0", info.Latest)
	}
	if info.ReleaseNote != "v1.0.0 release notes" {
		t.Fatalf("ReleaseNote = %q", info.ReleaseNote)
	}
}
