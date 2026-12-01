package app

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/client/relay"
	"github.com/krau/SaveAny-Bot/common/tdler"
	"github.com/krau/SaveAny-Bot/common/utils/tgutil"
	"github.com/krau/SaveAny-Bot/config"
	storcfg "github.com/krau/SaveAny-Bot/config/storage"
	"github.com/krau/SaveAny-Bot/core"
	"github.com/krau/SaveAny-Bot/core/tasks/batchtfile"
	"github.com/krau/SaveAny-Bot/core/tasks/tfile"
	"github.com/krau/SaveAny-Bot/database"
	storenum "github.com/krau/SaveAny-Bot/pkg/enums/storage"
	"github.com/krau/SaveAny-Bot/pkg/enums/taskstatus"
	"github.com/krau/SaveAny-Bot/pkg/enums/tasktype"
	"github.com/krau/SaveAny-Bot/pkg/taskspec"
	tfilepkg "github.com/krau/SaveAny-Bot/pkg/tfile"
	"github.com/krau/mygotg/ext"
	tgstorage "github.com/krau/mygotg/storage"
	"github.com/rs/xid"
)

var runCoreOnce sync.Once

type cleanupDummyStorage struct{}

func (cleanupDummyStorage) Init(context.Context, storcfg.StorageConfig) error { return nil }
func (cleanupDummyStorage) Type() storenum.StorageType                        { return storenum.Local }
func (cleanupDummyStorage) Name() string                                      { return "dummy" }
func (cleanupDummyStorage) Save(context.Context, io.Reader, string) error     { return nil }
func (cleanupDummyStorage) Exists(context.Context, string) (bool, error)      { return false, nil }

type cleanupFakeInvoker struct {
	mu      sync.Mutex
	started chan struct{}
	once    sync.Once
	deleted []int
}

func (f *cleanupFakeInvoker) Invoke(ctx context.Context, input bin.Encoder, _ bin.Decoder) error {
	switch req := input.(type) {
	case *tg.UploadGetFileRequest:
		if f.started != nil {
			f.once.Do(func() { close(f.started) })
		}
		<-ctx.Done()
		return ctx.Err()
	case *tg.ChannelsDeleteMessagesRequest:
		f.mu.Lock()
		f.deleted = append(f.deleted, req.ID...)
		f.mu.Unlock()
	}
	return nil
}

func (f *cleanupFakeInvoker) deletedIDs() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.deleted...)
}

func newCleanupTestExt(inv *cleanupFakeInvoker) *ext.Context {
	peers := tgstorage.NewPeerStorage(nil, true)
	peers.AddPeer(500, 1, tgstorage.TypeChannel, "")
	return ext.NewContext(context.Background(), tg.NewClient(inv), peers, &tg.User{ID: 1}, nil, nil, false)
}

func writeFakeRelayState(t *testing.T, cachePath string, chatID int64, msgID int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"version":          1,
		"relay_chat_id":    chatID,
		"relay_message_id": msgID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(relay.ResumeStatePath(cachePath), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func waitTaskDone(t *testing.T, taskID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for core.IsTaskRunning(taskID) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for task %s to finish", taskID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTGFilesArtifactCleanupOnCancel(t *testing.T) {
	ctx := t.Context()
	database.Init(ctx, filepath.Join(t.TempDir(), "app-cleanup.db"))
	t.Cleanup(func() { _ = database.Close() })

	oldCfg := config.C()
	cfg := oldCfg
	cfg.Workers = 2
	cfg.Stream = false
	cfg.Temp.BasePath = t.TempDir()
	cfg.Telegram.RelayKeepMessages = false
	config.Set(cfg)

	oldClients := activeTelegramClients
	t.Cleanup(func() {
		config.Set(oldCfg)
		activeTelegramClients = oldClients
		core.RegisterArtifactCleaner(tasktype.TaskTypeTgfiles, nil)
	})
	core.RegisterArtifactCleaner(tasktype.TaskTypeTgfiles, cleanupTGFilesArtifacts)
	runCoreOnce.Do(func() { core.Run(context.Background()) })

	const relayChatID int64 = -1000000000500

	t.Run("cancelling running single tfile task deletes relay message and cache", func(t *testing.T) {
		inv := &cleanupFakeInvoker{started: make(chan struct{})}
		clientExt := newCleanupTestExt(inv)
		activeTelegramClients = func() []*ext.Context { return []*ext.Context{clientExt} }

		doc := &tg.InputDocumentFileLocation{ID: 1, AccessHash: 2}
		msg := &tg.Message{ID: 10, PeerID: &tg.PeerUser{UserID: 1}}
		file := tfilepkg.NewTGFile(doc, tg.NewClient(inv), 2<<20, "video.mp4", tfilepkg.WithMessage(msg))
		taskID := xid.New().String()
		taskCtx := tgutil.ExtWithContext(context.Background(), clientExt)
		task, err := tfile.NewTGFileTask(taskID, taskCtx, file, cleanupDummyStorage{}, "video.mp4", nil)
		if err != nil {
			t.Fatal(err)
		}
		paths := task.CachePaths()
		if len(paths) != 1 {
			t.Fatalf("CachePaths() = %v, want 1 path", paths)
		}
		writeFakeRelayState(t, paths[0], relayChatID, 555)

		if err := core.AddTask(taskCtx, task); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.DeleteTaskRecord(context.Background(), taskID) })

		<-inv.started
		if err := core.CancelTask(context.Background(), taskID); err != nil {
			t.Fatal(err)
		}
		waitTaskDone(t, taskID)

		rec, err := database.GetTaskRecord(ctx, taskID)
		if err != nil || rec.Status != taskstatus.Cancelled.String() {
			t.Fatalf("record = %+v, %v, want cancelled", rec, err)
		}
		if deleted := inv.deletedIDs(); len(deleted) != 1 || deleted[0] != 555 {
			t.Fatalf("deleted relay messages = %v, want [555]", deleted)
		}
		for _, p := range []string{
			paths[0],
			paths[0] + ".part",
			tdler.ResumeStatePath(paths[0] + ".part"),
			relay.ResumeStatePath(paths[0]),
		} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("artifact %s still exists: %v", p, err)
			}
		}
	})

	t.Run("cancelling running batch task deletes all relay messages and cache", func(t *testing.T) {
		inv := &cleanupFakeInvoker{started: make(chan struct{})}
		clientExt := newCleanupTestExt(inv)
		activeTelegramClients = func() []*ext.Context { return []*ext.Context{clientExt} }

		stor := cleanupDummyStorage{}
		msg := &tg.Message{ID: 10, PeerID: &tg.PeerUser{UserID: 1}}
		f1 := tfilepkg.NewTGFile(&tg.InputDocumentFileLocation{ID: 1, AccessHash: 2}, tg.NewClient(inv), 2<<20, "one.bin", tfilepkg.WithMessage(msg))
		f2 := tfilepkg.NewTGFile(&tg.InputDocumentFileLocation{ID: 3, AccessHash: 4}, tg.NewClient(inv), 2<<20, "two.bin", tfilepkg.WithMessage(msg))
		elem1, err := batchtfile.NewTaskElement(stor, "one.bin", f1)
		if err != nil {
			t.Fatal(err)
		}
		elem2, err := batchtfile.NewTaskElement(stor, "two.bin", f2)
		if err != nil {
			t.Fatal(err)
		}

		taskID := xid.New().String()
		taskCtx := tgutil.ExtWithContext(context.Background(), clientExt)
		task := batchtfile.NewBatchTGFileTask(taskID, taskCtx, []batchtfile.TaskElement{*elem1, *elem2}, nil, true)
		paths := task.CachePaths()
		if len(paths) != 2 {
			t.Fatalf("CachePaths() = %v, want 2 paths", paths)
		}
		for i, p := range paths {
			writeFakeRelayState(t, p, relayChatID, 600+i)
		}

		if err := core.AddTask(taskCtx, task); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.DeleteTaskRecord(context.Background(), taskID) })

		<-inv.started
		if err := core.CancelTask(context.Background(), taskID); err != nil {
			t.Fatal(err)
		}
		waitTaskDone(t, taskID)

		rec, err := database.GetTaskRecord(ctx, taskID)
		if err != nil || rec.Status != taskstatus.Cancelled.String() {
			t.Fatalf("record = %+v, %v, want cancelled", rec, err)
		}
		deleted := inv.deletedIDs()
		if len(deleted) != 2 || !slices.Contains(deleted, 600) || !slices.Contains(deleted, 601) {
			t.Fatalf("deleted relay messages = %v, want [600 601]", deleted)
		}
		for _, p := range paths {
			for _, artifact := range []string{p, p + ".part", tdler.ResumeStatePath(p + ".part"), relay.ResumeStatePath(p)} {
				if _, err := os.Stat(artifact); !os.IsNotExist(err) {
					t.Fatalf("artifact %s still exists: %v", artifact, err)
				}
			}
		}
	})

	t.Run("cancelling queued batch task from persisted params cleans all relay messages", func(t *testing.T) {
		inv := &cleanupFakeInvoker{}
		clientExt := newCleanupTestExt(inv)
		activeTelegramClients = func() []*ext.Context { return []*ext.Context{clientExt} }

		id := xid.New().String()
		item1 := xid.New().String()
		item2 := xid.New().String()
		cache1, err := tdler.CachePath(item1, "a.bin")
		if err != nil {
			t.Fatal(err)
		}
		cache2, err := tdler.CachePath(item2, "b.bin")
		if err != nil {
			t.Fatal(err)
		}
		writeFakeRelayState(t, cache1, relayChatID, 801)
		writeFakeRelayState(t, cache2, relayChatID, 802)
		for _, p := range []string{cache1 + ".part", cache2 + ".part"} {
			if err := os.WriteFile(p, []byte("partial"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		params, err := json.Marshal(taskspec.TGFile{
			Items: []taskspec.TGFileItem{
				{ID: item1, Name: "a.bin", Storage: "local", Path: "a.bin"},
				{ID: item2, Name: "b.bin", Storage: "local", Path: "b.bin"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := database.CreateTaskRecord(ctx, &database.TaskRecord{
			TaskID: id, Type: tasktype.TaskTypeTgfiles.String(), Status: taskstatus.Queued.String(), Params: string(params),
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.DeleteTaskRecord(ctx, id) })

		if err := core.CancelTask(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		deleted := inv.deletedIDs()
		if len(deleted) != 2 || deleted[0] != 801 || deleted[1] != 802 {
			t.Fatalf("deleted relay messages = %v, want [801 802]", deleted)
		}
		for _, p := range []string{cache1 + ".part", cache2 + ".part", relay.ResumeStatePath(cache1), relay.ResumeStatePath(cache2)} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("artifact %s still exists: %v", p, err)
			}
		}
	})

	t.Run("keep messages true retains channel message on cancel", func(t *testing.T) {
		cfgKeep := config.C()
		cfgKeep.Telegram.RelayKeepMessages = true
		config.Set(cfgKeep)
		defer func() {
			cfgKeep.Telegram.RelayKeepMessages = false
			config.Set(cfgKeep)
		}()

		inv := &cleanupFakeInvoker{}
		clientExt := newCleanupTestExt(inv)
		activeTelegramClients = func() []*ext.Context { return []*ext.Context{clientExt} }

		id := xid.New().String()
		cachePath, err := tdler.CachePath(id, "keep.mkv")
		if err != nil {
			t.Fatal(err)
		}
		writeFakeRelayState(t, cachePath, relayChatID, 901)

		params, err := json.Marshal(taskspec.TGFile{
			Items: []taskspec.TGFileItem{{ID: id, Name: "keep.mkv", Storage: "local", Path: "keep.mkv"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := database.CreateTaskRecord(ctx, &database.TaskRecord{
			TaskID: id, Type: tasktype.TaskTypeTgfiles.String(), Status: taskstatus.Queued.String(), Params: string(params),
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.DeleteTaskRecord(ctx, id) })

		if err := core.CancelTask(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		if deleted := inv.deletedIDs(); len(deleted) != 0 {
			t.Fatalf("deleted relay messages = %v, want none when RelayKeepMessages=true", deleted)
		}
		if _, err := os.Stat(relay.ResumeStatePath(cachePath)); !os.IsNotExist(err) {
			t.Fatalf("relay state still exists after cancel: %v", err)
		}
	})

	t.Run("shutdown interruption preserves relay state and partial cache", func(t *testing.T) {
		inv := &cleanupFakeInvoker{started: make(chan struct{})}
		clientExt := newCleanupTestExt(inv)
		activeTelegramClients = func() []*ext.Context { return []*ext.Context{clientExt} }

		doc := &tg.InputDocumentFileLocation{ID: 12, AccessHash: 23}
		msg := &tg.Message{ID: 11, PeerID: &tg.PeerUser{UserID: 1}}
		file := tfilepkg.NewTGFile(doc, tg.NewClient(inv), 2<<20, "resume.mkv", tfilepkg.WithMessage(msg))
		taskID := xid.New().String()
		taskCtx, stop := context.WithCancel(tgutil.ExtWithContext(context.Background(), clientExt))
		task, err := tfile.NewTGFileTask(taskID, taskCtx, file, cleanupDummyStorage{}, "resume.mkv", nil)
		if err != nil {
			t.Fatal(err)
		}
		paths := task.CachePaths()
		if len(paths) != 1 {
			t.Fatalf("CachePaths() = %v, want 1 path", paths)
		}
		writeFakeRelayState(t, paths[0], relayChatID, 702)

		if err := core.AddTask(taskCtx, task); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.DeleteTaskRecord(context.Background(), taskID) })

		<-inv.started
		stop()
		waitTaskDone(t, taskID)

		rec, err := database.GetTaskRecord(ctx, taskID)
		if err != nil || rec.Status != taskstatus.Queued.String() {
			t.Fatalf("record = %+v, %v, want queued", rec, err)
		}
		if deleted := inv.deletedIDs(); len(deleted) != 0 {
			t.Fatalf("interrupted task deleted relay messages = %v, want none", deleted)
		}
		for _, p := range []string{
			paths[0] + ".part",
			tdler.ResumeStatePath(paths[0] + ".part"),
			relay.ResumeStatePath(paths[0]),
		} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("expected interrupted artifact %s to remain: %v", p, err)
			}
		}
	})
}
