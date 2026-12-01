package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/charmbracelet/log"
	"github.com/krau/SaveAny-Bot/common/utils/tgutil"
	"github.com/krau/SaveAny-Bot/config"
	"github.com/krau/SaveAny-Bot/pkg/tfile"
	"github.com/krau/mygotg/ext"
)

const resumeStateVersion = 1

type resumeState struct {
	Version          int    `json:"version"`
	RelayChatID      int64  `json:"relay_chat_id"`
	RelayMessageID   int    `json:"relay_message_id"`
	SourceKind       string `json:"source_kind"`
	SourceID         int64  `json:"source_id"`
	SourceAccessHash int64  `json:"source_access_hash"`
}

// ResumeStatePath returns the sidecar path used to keep a relay message alive
// across a crash. It deliberately lives next to the download cache.
func ResumeStatePath(cachePath string) string {
	return cachePath + ".relay"
}

func loadResumeState(path string) (*resumeState, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read relay resume state: %w", err)
	}
	var state resumeState
	if err := json.Unmarshal(data, &state); err != nil {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return nil, fmt.Errorf("remove invalid relay resume state: %w", removeErr)
		}
		return nil, nil
	}
	if state.Version != resumeStateVersion || state.RelayMessageID == 0 || state.RelayChatID == 0 {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return nil, fmt.Errorf("remove incompatible relay resume state: %w", removeErr)
		}
		return nil, nil
	}
	return &state, nil
}

func saveResumeState(path string, state resumeState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("marshal relay resume state: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("write relay resume state: %w", err)
	}
	return os.Rename(tmp, path)
}

func removeResumeState(path string) error {
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(path + ".tmp"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// CleanupResumeState releases a persisted relay message after the cache was
// already complete, for example if the process stopped between download and
// cleanup.
func CleanupResumeState(ctx context.Context, statePath string) {
	CleanupResumeStateAny(ctx, nil, statePath)
}

// CleanupResumeStateAny releases a persisted relay message using the client
// attached to ctx or the first working candidate in clients.
func CleanupResumeStateAny(ctx context.Context, clients []*ext.Context, statePath string) {
	state, err := loadResumeState(statePath)
	if err != nil || state == nil {
		return
	}
	if err := removeResumeState(statePath); err != nil {
		log.FromContext(ctx).Warnf("Failed to remove relay resume state: %v", err)
	}
	if config.C().Telegram.RelayKeepMessages {
		log.FromContext(ctx).Debugf("Relay message %d kept by configuration", state.RelayMessageID)
		return
	}
	ordered := collectRelayClients(ctx, clients)
	if len(ordered) == 0 {
		log.FromContext(ctx).Warnf("Relay message %d cleanup skipped: no telegram client available", state.RelayMessageID)
		return
	}
	var lastErr error
	for _, client := range ordered {
		if err := deleteRelayMessage(ctx, client, state.RelayChatID, state.RelayMessageID); err == nil {
			return
		} else {
			lastErr = err
		}
	}
	if lastErr != nil {
		log.FromContext(ctx).Warnf("Relay message %d cleanup failed: %v", state.RelayMessageID, lastErr)
	}
}

func collectRelayClients(ctx context.Context, extra []*ext.Context) []*ext.Context {
	seen := make(map[*ext.Context]struct{}, len(extra)+2)
	out := make([]*ext.Context, 0, len(extra)+2)
	appendClient := func(c *ext.Context) {
		if c == nil {
			return
		}
		if _, ok := seen[c]; ok {
			return
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	if ctx != nil {
		appendClient(tgutil.ExtFromContext(ctx))
		if extCtx, ok := ctx.(*ext.Context); ok {
			appendClient(extCtx)
		}
	}
	for _, c := range extra {
		appendClient(c)
	}
	return out
}

func (s *resumeState) matches(identity tfile.FileIdentity) bool {
	if s == nil {
		return false
	}
	return s.SourceKind == identity.Kind && s.SourceID == identity.ID && s.SourceAccessHash == identity.AccessHash
}
