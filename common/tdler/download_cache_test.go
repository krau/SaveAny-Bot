package tdler

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/client/relay"
	"github.com/krau/SaveAny-Bot/config"
	"github.com/krau/mygotg/ext"
	tgstorage "github.com/krau/mygotg/storage"
)

type cacheCleanupInvoker struct {
	mu      sync.Mutex
	deleted []int
}

func (f *cacheCleanupInvoker) Invoke(_ context.Context, input bin.Encoder, _ bin.Decoder) error {
	if req, ok := input.(*tg.ChannelsDeleteMessagesRequest); ok {
		f.mu.Lock()
		f.deleted = append(f.deleted, req.ID...)
		f.mu.Unlock()
	}
	return nil
}

func TestCleanupCacheRemovesArtifactsAndRelayMessage(t *testing.T) {
	oldCfg := config.C()
	cfg := oldCfg
	cfg.Telegram.RelayKeepMessages = false
	config.Set(cfg)
	defer config.Set(oldCfg)

	cachePath := filepath.Join(t.TempDir(), "task_file.bin")
	partPath := cachePath + ".part"
	bitmapPath := ResumeStatePath(partPath)
	relayPath := relay.ResumeStatePath(cachePath)

	for _, p := range []string{cachePath, partPath, bitmapPath} {
		if err := os.WriteFile(p, []byte("stub"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	relayState, err := json.Marshal(map[string]any{
		"version":          1,
		"relay_chat_id":    int64(-1000000000500),
		"relay_message_id": 4321,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(relayPath, relayState, 0o644); err != nil {
		t.Fatal(err)
	}

	inv := &cacheCleanupInvoker{}
	peers := tgstorage.NewPeerStorage(nil, true)
	peers.AddPeer(500, 1, tgstorage.TypeChannel, "")
	client := ext.NewContext(context.Background(), tg.NewClient(inv), peers, &tg.User{ID: 1}, nil, nil, false)

	CleanupCache(context.Background(), cachePath, client)

	for _, p := range []string{cachePath, partPath, bitmapPath, relayPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("artifact %s still exists after CleanupCache: %v", p, err)
		}
	}
	inv.mu.Lock()
	deleted := append([]int(nil), inv.deleted...)
	inv.mu.Unlock()
	if len(deleted) != 1 || deleted[0] != 4321 {
		t.Fatalf("deleted relay messages = %v, want [4321]", deleted)
	}
}
