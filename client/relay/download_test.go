package relay

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/client/worker"
	"github.com/krau/SaveAny-Bot/common/utils/tgutil"
	"github.com/krau/SaveAny-Bot/config"
	"github.com/krau/SaveAny-Bot/pkg/tfile"
	"github.com/krau/mygotg/ext"
	tgstorage "github.com/krau/mygotg/storage"
)

type relayFakeInvoker struct {
	mu          sync.Mutex
	forwards    int
	deletes     int
	failDelete  bool
	onGetMsg    func(context.Context) error
	relayMsg    *tg.Message
	relayDoc    *tg.Document
	deletedMsgs []int
}

func (f *relayFakeInvoker) Invoke(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
	switch req := input.(type) {
	case *tg.MessagesForwardMessagesRequest:
		f.mu.Lock()
		f.forwards++
		f.mu.Unlock()
		if box, ok := output.(*tg.UpdatesBox); ok {
			box.Updates = &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateNewChannelMessage{Message: f.relayMsg}}}
		}
	case *tg.ChannelsGetMessagesRequest:
		if f.onGetMsg != nil {
			if err := f.onGetMsg(ctx); err != nil {
				return err
			}
		}
		if box, ok := output.(*tg.MessagesMessagesBox); ok {
			box.Messages = &tg.MessagesChannelMessages{Messages: []tg.MessageClass{f.relayMsg}}
		}
	case *tg.ChannelsDeleteMessagesRequest:
		f.mu.Lock()
		failDelete := f.failDelete
		if !failDelete {
			f.deletes++
			f.deletedMsgs = append(f.deletedMsgs, req.ID...)
		}
		f.mu.Unlock()
		if failDelete {
			return errors.New("mock delete failure")
		}
	case *tg.UploadGetFileRequest:
		if box, ok := output.(*tg.UploadFileBox); ok {
			box.File = &tg.UploadFile{Bytes: make([]byte, req.Limit)}
		}
	}
	return nil
}

func relayTestExt(inv *relayFakeInvoker, peers []int64) *ext.Context {
	storage := tgstorage.NewPeerStorage(nil, true)
	for _, id := range peers {
		storage.AddPeer(id, 1, tgstorage.TypeChannel, "")
	}
	return ext.NewContext(context.Background(), tg.NewClient(inv), storage, &tg.User{ID: 1}, nil, nil, false)
}

func TestPrepareResumableReusesRelayMessage(t *testing.T) {
	oldCfg := config.C()
	cfg := oldCfg
	cfg.Telegram.RelayChatID = -1000000000500
	cfg.Telegram.RelayKeepMessages = false
	config.Set(cfg)
	defer config.Set(oldCfg)

	const sourceChatID int64 = -1000000000400
	doc := &tg.Document{ID: 7, AccessHash: 8, FileReference: []byte{1}, Size: 9 << 20, DCID: 2}
	relayMsg := &tg.Message{ID: 777, PeerID: &tg.PeerChannel{ChannelID: 500}, Media: &tg.MessageMediaDocument{Document: doc}}
	sourceMsg := &tg.Message{ID: 10, PeerID: &tg.PeerChannel{ChannelID: sourceChatID}, Media: &tg.MessageMediaDocument{Document: doc}}
	primaryInv := &relayFakeInvoker{relayMsg: relayMsg, relayDoc: doc}
	primary := relayTestExt(primaryInv, []int64{sourceChatID, 500})
	worker1 := &relayFakeInvoker{relayMsg: relayMsg, relayDoc: doc}
	worker2 := &relayFakeInvoker{relayMsg: relayMsg, relayDoc: doc}
	oldRunning := runningClients
	runningClients = func() []worker.ClientRef {
		return []worker.ClientRef{
			{ID: 1, Name: "one", Ext: relayTestExt(worker1, []int64{500})},
			{ID: 2, Name: "two", Ext: relayTestExt(worker2, []int64{500})},
		}
	}
	defer func() { runningClients = oldRunning }()

	file, err := tfile.FromMediaMessage(sourceMsg.Media, tg.NewClient(primaryInv), sourceMsg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := tgutil.ExtWithContext(context.Background(), primary)
	statePath := ResumeStatePath(t.TempDir() + "/cache")

	first, firstCleanup := PrepareResumable(ctx, file, statePath)
	if first == nil || firstCleanup == nil {
		t.Fatal("relay was not prepared")
	}
	defer firstCleanup(ctx)
	primaryInv.mu.Lock()
	forwards := primaryInv.forwards
	primaryInv.mu.Unlock()
	if forwards != 1 {
		t.Fatalf("forward count = %d, want 1", forwards)
	}
	if _, err := loadResumeState(statePath); err != nil {
		t.Fatalf("state not persisted: %v", err)
	}

	second, cleanup2 := PrepareResumable(ctx, file, statePath)
	if second == nil || cleanup2 == nil {
		t.Fatal("relay state was not reused")
	}
	primaryInv.mu.Lock()
	forwards = primaryInv.forwards
	primaryInv.mu.Unlock()
	if forwards != 1 {
		t.Fatalf("second prepare forwarded again: %d", forwards)
	}
	cleanup2(ctx)
	if state, err := loadResumeState(statePath); err != nil || state != nil {
		t.Fatalf("relay state after cleanup = %+v, %v", state, err)
	}
	primaryInv.mu.Lock()
	deletes := primaryInv.deletes
	primaryInv.mu.Unlock()
	if deletes == 0 {
		t.Fatal("relay message was not deleted")
	}
}

func TestPrepareResumableCancelledContext(t *testing.T) {
	oldCfg := config.C()
	cfg := oldCfg
	cfg.Telegram.RelayChatID = -1000000000500
	cfg.Telegram.RelayKeepMessages = false
	config.Set(cfg)
	defer config.Set(oldCfg)

	const sourceChatID int64 = -1000000000400
	doc := &tg.Document{ID: 7, AccessHash: 8, FileReference: []byte{1}, Size: 9 << 20, DCID: 2}
	relayMsg := &tg.Message{ID: 777, PeerID: &tg.PeerChannel{ChannelID: 500}, Media: &tg.MessageMediaDocument{Document: doc}}
	sourceMsg := &tg.Message{ID: 10, PeerID: &tg.PeerChannel{ChannelID: sourceChatID}, Media: &tg.MessageMediaDocument{Document: doc}}
	primaryInv := &relayFakeInvoker{relayMsg: relayMsg, relayDoc: doc}
	primary := relayTestExt(primaryInv, []int64{sourceChatID, 500})

	ctx, cancel := context.WithCancel(tgutil.ExtWithContext(context.Background(), primary))
	worker1 := &relayFakeInvoker{
		relayMsg: relayMsg,
		relayDoc: doc,
		onGetMsg: func(callCtx context.Context) error {
			cancel()
			return callCtx.Err()
		},
	}
	worker2 := &relayFakeInvoker{relayMsg: relayMsg, relayDoc: doc}
	oldRunning := runningClients
	runningClients = func() []worker.ClientRef {
		return []worker.ClientRef{
			{ID: 1, Name: "one", Ext: relayTestExt(worker1, []int64{500})},
			{ID: 2, Name: "two", Ext: relayTestExt(worker2, []int64{500})},
		}
	}
	defer func() { runningClients = oldRunning }()

	file, err := tfile.FromMediaMessage(sourceMsg.Media, tg.NewClient(primaryInv), sourceMsg)
	if err != nil {
		t.Fatal(err)
	}
	statePath := ResumeStatePath(t.TempDir() + "/cache")
	identity := tfile.Identity(file.Location())
	if err := saveResumeState(statePath, resumeState{
		Version:          resumeStateVersion,
		RelayChatID:      cfg.Telegram.RelayChatID,
		RelayMessageID:   777,
		SourceKind:       identity.Kind,
		SourceID:         identity.ID,
		SourceAccessHash: identity.AccessHash,
	}); err != nil {
		t.Fatal(err)
	}

	gotFile, cleanup := PrepareResumable(ctx, file, statePath)
	if cleanup != nil || gotFile != file {
		t.Fatalf("PrepareResumable on cancel during check: gotFile=%v hasCleanup=%t", gotFile, cleanup != nil)
	}
	// Pre-cancelled context must not forward either.
	gotFile, cleanup = PrepareResumable(ctx, file, statePath)
	if cleanup != nil || gotFile != file {
		t.Fatalf("PrepareResumable on cancelled ctx: gotFile=%v hasCleanup=%t", gotFile, cleanup != nil)
	}
	primaryInv.mu.Lock()
	forwards, deletes := primaryInv.forwards, primaryInv.deletes
	primaryInv.mu.Unlock()
	if forwards != 0 || deletes != 0 {
		t.Fatalf("forwards=%d deletes=%d, want 0/0", forwards, deletes)
	}
	if state, err := loadResumeState(statePath); err != nil || state == nil || state.RelayMessageID != 777 {
		t.Fatalf("resume state = %+v, %v, want preserved message 777", state, err)
	}
}

func TestCleanupResumeStateAny(t *testing.T) {
	oldCfg := config.C()
	cfg := oldCfg
	cfg.Telegram.RelayKeepMessages = false
	config.Set(cfg)
	defer config.Set(oldCfg)

	statePath := ResumeStatePath(t.TempDir() + "/cache")
	if err := saveResumeState(statePath, resumeState{
		Version:        resumeStateVersion,
		RelayChatID:    -1000000000500,
		RelayMessageID: 888,
	}); err != nil {
		t.Fatal(err)
	}

	failingInv := &relayFakeInvoker{failDelete: true}
	workingInv := &relayFakeInvoker{}
	failingExt := relayTestExt(failingInv, []int64{500})
	workingExt := relayTestExt(workingInv, []int64{500})

	// Plain context without ExtFromContext falls back across candidate clients.
	CleanupResumeStateAny(context.Background(), []*ext.Context{failingExt, workingExt}, statePath)
	if state, err := loadResumeState(statePath); err != nil || state != nil {
		t.Fatalf("state after cleanup = %+v, %v", state, err)
	}
	workingInv.mu.Lock()
	deleted := append([]int(nil), workingInv.deletedMsgs...)
	workingInv.mu.Unlock()
	if len(deleted) != 1 || deleted[0] != 888 {
		t.Fatalf("deleted messages = %v, want [888]", deleted)
	}

	// KeepMessages=true removes local state without deleting the channel message.
	cfg.Telegram.RelayKeepMessages = true
	config.Set(cfg)
	if err := saveResumeState(statePath, resumeState{
		Version:        resumeStateVersion,
		RelayChatID:    -1000000000500,
		RelayMessageID: 999,
	}); err != nil {
		t.Fatal(err)
	}
	CleanupResumeStateAny(context.Background(), []*ext.Context{workingExt}, statePath)
	if state, err := loadResumeState(statePath); err != nil || state != nil {
		t.Fatalf("state after keep cleanup = %+v, %v", state, err)
	}
	workingInv.mu.Lock()
	deletedCount := len(workingInv.deletedMsgs)
	workingInv.mu.Unlock()
	if deletedCount != 1 {
		t.Fatalf("delete count = %d, want 1 (999 must be kept)", deletedCount)
	}
}
