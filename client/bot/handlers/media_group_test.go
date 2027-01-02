package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/client/bot/handlers/utils/dirutil"
	"github.com/krau/SaveAny-Bot/config"
	storcfg "github.com/krau/SaveAny-Bot/config/storage"
	"github.com/krau/SaveAny-Bot/core"
	"github.com/krau/SaveAny-Bot/database"
	"github.com/krau/SaveAny-Bot/pkg/enums/fnamest"
	storenum "github.com/krau/SaveAny-Bot/pkg/enums/storage"
	"github.com/krau/SaveAny-Bot/pkg/mediatype"
	"github.com/krau/SaveAny-Bot/pkg/rule"
	"github.com/krau/SaveAny-Bot/pkg/taskspec"
	"github.com/krau/SaveAny-Bot/pkg/tcbdata"
	"github.com/krau/SaveAny-Bot/pkg/tfile"
	"github.com/krau/SaveAny-Bot/storage"
	"github.com/krau/mygotg/dispatcher"
	"github.com/krau/mygotg/ext"
	tgstorage "github.com/krau/mygotg/storage"
	"github.com/krau/mygotg/types"
)

type stubMediaStorage struct {
	name string
}

func (s *stubMediaStorage) Init(context.Context, storcfg.StorageConfig) error { return nil }
func (s *stubMediaStorage) Type() storenum.StorageType                        { return storenum.Local }
func (s *stubMediaStorage) Name() string                                      { return s.name }
func (s *stubMediaStorage) Save(context.Context, io.Reader, string) error     { return nil }
func (s *stubMediaStorage) Exists(context.Context, string) (bool, error)      { return false, nil }

func TestProcessMediaGroupSilentPreservesDefaultDir(t *testing.T) {
	const userID = 55
	database.Init(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	t.Cleanup(func() {
		for _, task := range core.GetQueuedTasks(t.Context()) {
			_ = core.CancelTask(t.Context(), task.ID)
		}
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := database.CreateUser(t.Context(), userID); err != nil {
		t.Fatal(err)
	}

	peer := &tg.PeerUser{UserID: userID}
	peers := tgstorage.NewPeerStorage(nil, true)
	peers.AddPeer(userID, 1, tgstorage.TypeUser, "")
	entities := &tg.Entities{Users: map[int64]*tg.User{userID: {ID: userID, AccessHash: 1}}}
	raw := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		switch req := input.(type) {
		case *tg.MessagesSendMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 12}
		case *tg.MessagesEditMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShort{Update: &tg.UpdateEditMessage{
				Message: &tg.Message{PeerID: peer, ID: req.ID, Message: req.Message},
			}}
		}
		return nil
	}))

	base := dirutil.WithContext(t.Context(), &database.Dir{Path: "albums/default"})
	base = storage.WithContext(base, &stubMediaStorage{name: "local"})
	ctx := ext.NewContext(base, raw, peers, nil, message.NewSender(raw), entities, false)

	makeFile := func(msgID int, name string) (tfile.TGFileMessage, *tg.Message) {
		media := &tg.MessageMediaDocument{
			Document: &tg.Document{
				ID:         int64(msgID),
				AccessHash: 1,
				Attributes: []tg.DocumentAttributeClass{
					&tg.DocumentAttributeFilename{FileName: name},
				},
			},
		}
		msg := &tg.Message{ID: msgID, PeerID: peer, Media: media}
		msg.SetFromID(peer)
		msg.SetGroupedID(777)
		f, err := tfile.FromMediaMessage(media, raw, msg, tfile.WithName(name))
		if err != nil {
			t.Fatal(err)
		}
		return f, msg
	}

	file1, msg1 := makeFile(1, "one.jpg")
	file2, _ := makeFile(2, "two.jpg")
	update := &ext.Update{
		UpdateClass:      &tg.UpdateNewMessage{Message: msg1},
		EffectiveMessage: types.ConstructMessage(msg1),
		Entities:         entities,
	}

	// Single-item silent group
	key1 := mediaGroupKey{chatID: userID, userID: userID, groupID: 7771}
	mediaGroupHandler.mu.Lock()
	mediaGroupHandler.groups[key1] = []tfile.TGFileMessage{file1}
	mediaGroupHandler.mu.Unlock()
	processMediaGroup(ctx, update, key1)

	// Multi-item silent group
	key2 := mediaGroupKey{chatID: userID, userID: userID, groupID: 7772}
	mediaGroupHandler.mu.Lock()
	mediaGroupHandler.groups[key2] = []tfile.TGFileMessage{file1, file2}
	mediaGroupHandler.mu.Unlock()
	processMediaGroup(ctx, update, key2)

	records, _, err := database.ListTaskRecords(t.Context(), database.TaskFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("task records = %d, want 2", len(records))
	}

	seenSingle := false
	seenBatch := false
	for _, rec := range records {
		var spec taskspec.TGFile
		if err := json.Unmarshal([]byte(rec.Params), &spec); err != nil {
			t.Fatalf("unmarshal params: %v", err)
		}
		switch len(spec.Items) {
		case 1:
			seenSingle = true
			if spec.Items[0].Path != "albums/default/one.jpg" {
				t.Errorf("single silent album path = %q, want %q", spec.Items[0].Path, "albums/default/one.jpg")
			}
		case 2:
			seenBatch = true
			for _, item := range spec.Items {
				want := "albums/default/" + item.Name
				if item.Path != want {
					t.Errorf("batch silent album item %s path = %q, want %q", item.Name, item.Path, want)
				}
			}
		default:
			t.Errorf("unexpected item count: %d", len(spec.Items))
		}
	}
	if !seenSingle || !seenBatch {
		t.Fatalf("seenSingle=%v seenBatch=%v, want both true", seenSingle, seenBatch)
	}
}

func TestHandleSilentSaveMediaMergeForwardAggregatesWindow(t *testing.T) {
	const userID = 56
	database.Init(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	origTimeout := mediaGroupHandler.timeoutOverride
	mediaGroupHandler.timeoutOverride = 50 * time.Millisecond
	t.Cleanup(func() {
		mediaGroupHandler.timeoutOverride = origTimeout
		for _, task := range core.GetQueuedTasks(t.Context()) {
			_ = core.CancelTask(t.Context(), task.ID)
		}
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := database.CreateUser(t.Context(), userID); err != nil {
		t.Fatal(err)
	}
	user, err := database.GetUserByChatID(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	user.MergeForward = true
	if err := database.UpdateUser(t.Context(), user); err != nil {
		t.Fatal(err)
	}

	peer := &tg.PeerUser{UserID: userID}
	peers := tgstorage.NewPeerStorage(nil, true)
	peers.AddPeer(userID, 1, tgstorage.TypeUser, "")
	entities := &tg.Entities{Users: map[int64]*tg.User{userID: {ID: userID, AccessHash: 1}}}
	raw := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		switch req := input.(type) {
		case *tg.MessagesSendMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 22}
		case *tg.MessagesEditMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShort{Update: &tg.UpdateEditMessage{
				Message: &tg.Message{PeerID: peer, ID: req.ID, Message: req.Message},
			}}
		}
		return nil
	}))

	base := dirutil.WithContext(t.Context(), &database.Dir{Path: "albums/default"})
	base = storage.WithContext(base, &stubMediaStorage{name: "local"})
	ctx := ext.NewContext(base, raw, peers, nil, message.NewSender(raw), entities, false)

	sendMedia := func(msgID int, groupID int64, name string) {
		media := &tg.MessageMediaDocument{
			Document: &tg.Document{
				ID:         int64(msgID),
				AccessHash: 1,
				Attributes: []tg.DocumentAttributeClass{
					&tg.DocumentAttributeFilename{FileName: name},
				},
			},
		}
		msg := &tg.Message{ID: msgID, PeerID: peer, Media: media}
		msg.SetFromID(peer)
		if groupID != 0 {
			msg.SetGroupedID(groupID)
		}
		upd := &ext.Update{
			UpdateClass:      &tg.UpdateNewMessage{Message: msg},
			EffectiveMessage: types.ConstructMessage(msg),
			Entities:         entities,
		}
		if err := handleSilentSaveMedia(ctx, upd); err != dispatcher.EndGroups {
			t.Fatalf("handleSilentSaveMedia(%s): %v", name, err)
		}
	}

	sendMedia(1, 555, "photo1.jpg")
	sendMedia(2, 0, "video.mp4")
	sendMedia(3, 555, "photo2.jpg")

	deadline := time.Now().Add(2 * time.Second)
	var records []database.TaskRecord
	for time.Now().Before(deadline) {
		var err error
		records, _, err = database.ListTaskRecords(t.Context(), database.TaskFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(records) == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(records) != 1 {
		t.Fatalf("task records = %d, want 1", len(records))
	}
	var spec taskspec.TGFile
	if err := json.Unmarshal([]byte(records[0].Params), &spec); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	got := make(map[string]string, len(spec.Items))
	for _, item := range spec.Items {
		got[item.Name] = item.Path
	}
	want := map[string]string{
		"photo1.jpg": "albums/default/photo1/photo1.jpg",
		"video.mp4":  "albums/default/photo1/video.mp4",
		"photo2.jpg": "albums/default/photo1/photo2.jpg",
	}
	if len(got) != len(want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	for name, wantPath := range want {
		if got[name] != wantPath {
			t.Errorf("item %s path = %q, want %q", name, got[name], wantPath)
		}
	}
}

func TestHandleConfigMergeForwardCallbackTogglesSetting(t *testing.T) {
	const userID = 57
	database.Init(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := database.CreateUser(t.Context(), userID); err != nil {
		t.Fatal(err)
	}

	peer := &tg.PeerUser{UserID: userID}
	peers := tgstorage.NewPeerStorage(nil, true)
	peers.AddPeer(userID, 1, tgstorage.TypeUser, "")
	entities := &tg.Entities{Users: map[int64]*tg.User{userID: {ID: userID, AccessHash: 1}}}
	raw := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		if req, ok := input.(*tg.MessagesEditMessageRequest); ok {
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShort{Update: &tg.UpdateEditMessage{
				Message: &tg.Message{PeerID: peer, ID: req.ID, Message: req.Message},
			}}
		}
		return nil
	}))
	ctx := ext.NewContext(t.Context(), raw, peers, nil, message.NewSender(raw), entities, false)
	upd := &ext.Update{
		CallbackQuery: &tg.UpdateBotCallbackQuery{
			UserID: userID,
			Peer:   peer,
			MsgID:  5,
			Data:   fmt.Appendf(nil, "%s mergefwd", tcbdata.TypeConfig),
		},
	}

	if err := handleConfigCallback(ctx, upd); err != dispatcher.EndGroups {
		t.Fatalf("first toggle: %v", err)
	}
	user, err := database.GetUserByChatID(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if !user.MergeForward {
		t.Fatalf("MergeForward = false after first toggle, want true")
	}

	if err := handleConfigCallback(ctx, upd); err != dispatcher.EndGroups {
		t.Fatalf("second toggle: %v", err)
	}
	user, err = database.GetUserByChatID(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if user.MergeForward {
		t.Fatalf("MergeForward = true after second toggle, want false")
	}
}

func newTestPhotoMessage(peer tg.PeerClass, msgID int, groupID int64, caption string) *tg.Message {
	media := &tg.MessageMediaPhoto{
		Photo: &tg.Photo{
			ID:         int64(msgID),
			AccessHash: 1,
			Sizes:      []tg.PhotoSizeClass{&tg.PhotoSize{Type: "y", W: 10, H: 10, Size: 10}},
		},
	}
	msg := &tg.Message{ID: msgID, PeerID: peer, Message: caption}
	msg.SetMedia(media)
	msg.SetFromID(peer)
	if groupID != 0 {
		msg.SetGroupedID(groupID)
	}
	return msg
}

func newTestVideoMessage(peer tg.PeerClass, msgID int, groupID int64, caption string) *tg.Message {
	media := &tg.MessageMediaDocument{
		Document: &tg.Document{
			ID:         int64(msgID),
			AccessHash: 1,
			MimeType:   "video/mp4",
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeVideo{},
			},
		},
	}
	msg := &tg.Message{ID: msgID, PeerID: peer, Message: caption}
	msg.SetMedia(media)
	msg.SetFromID(peer)
	if groupID != 0 {
		msg.SetGroupedID(groupID)
	}
	return msg
}

func TestMediaGroupFilteredPhotoCaptionSharedToVideos(t *testing.T) {
	const userID = 58
	database.Init(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	origTimeout := mediaGroupHandler.timeoutOverride
	origCfg := config.C()
	mediaGroupHandler.timeoutOverride = 40 * time.Millisecond
	cfg := origCfg
	cfg.Media.AllowedMediaTypes = []string{string(mediatype.Video)}
	config.Set(cfg)
	t.Cleanup(func() {
		mediaGroupHandler.timeoutOverride = origTimeout
		config.Set(origCfg)
		for _, task := range core.GetQueuedTasks(t.Context()) {
			_ = core.CancelTask(t.Context(), task.ID)
		}
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})

	if err := database.CreateUser(t.Context(), userID); err != nil {
		t.Fatal(err)
	}
	user, err := database.GetUserByChatID(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	user.FilenameStrategy = fnamest.Message.String()
	user.ApplyRule = true
	if err := database.UpdateUser(t.Context(), user); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateRule(t.Context(), &database.Rule{
		UserID:  user.ID,
		Type:    rule.MessageRegex.String(),
		Content: `#special`,
		DirPath: "matched",
	}); err != nil {
		t.Fatal(err)
	}

	peer := &tg.PeerUser{UserID: userID}
	peers := tgstorage.NewPeerStorage(nil, true)
	peers.AddPeer(userID, 1, tgstorage.TypeUser, "")
	entities := &tg.Entities{Users: map[int64]*tg.User{userID: {ID: userID, AccessHash: 1}}}
	var repliedToIDs []int
	raw := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		switch req := input.(type) {
		case *tg.MessagesSendMessageRequest:
			if replyTo, ok := req.ReplyTo.(*tg.InputReplyToMessage); ok {
				repliedToIDs = append(repliedToIDs, replyTo.ReplyToMsgID)
			}
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 30}
		case *tg.MessagesEditMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShort{Update: &tg.UpdateEditMessage{
				Message: &tg.Message{PeerID: peer, ID: req.ID, Message: req.Message},
			}}
		}
		return nil
	}))

	base := dirutil.WithContext(t.Context(), &database.Dir{Path: "albums/default"})
	base = storage.WithContext(base, &stubMediaStorage{name: "local"})
	ctx := ext.NewContext(base, raw, peers, nil, message.NewSender(raw), entities, false)

	send := func(msg *tg.Message) {
		upd := &ext.Update{
			UpdateClass:      &tg.UpdateNewMessage{Message: msg},
			EffectiveMessage: types.ConstructMessage(msg),
			Entities:         entities,
		}
		if err := handleSilentSaveMedia(ctx, upd); err != dispatcher.EndGroups {
			t.Fatalf("handleSilentSaveMedia(msg %d): %v", msg.ID, err)
		}
	}

	waitRecords := func(want int) []database.TaskRecord {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			records, _, err := database.ListTaskRecords(t.Context(), database.TaskFilter{Limit: 20})
			if err != nil {
				t.Fatal(err)
			}
			if len(records) == want {
				return records
			}
			time.Sleep(15 * time.Millisecond)
		}
		records, _, _ := database.ListTaskRecords(t.Context(), database.TaskFilter{Limit: 20})
		t.Fatalf("task records = %d, want %d", len(records), want)
		return nil
	}

	// Case 1: Filtered photo first, 2 videos follow -> both videos inherit caption.
	send(newTestPhotoMessage(peer, 101, 1001, "标题文字\n#tag"))
	send(newTestVideoMessage(peer, 102, 1001, ""))
	send(newTestVideoMessage(peer, 103, 1001, ""))
	records := waitRecords(1)
	var batchSpec taskspec.TGFile
	if err := json.Unmarshal([]byte(records[0].Params), &batchSpec); err != nil {
		t.Fatalf("unmarshal batch params: %v", err)
	}
	gotNames := make(map[int]string)
	for _, item := range batchSpec.Items {
		gotNames[item.MessageID] = item.Name
	}
	if gotNames[102] != "tag_102.mp4" || gotNames[103] != "tag_103.mp4" {
		t.Fatalf("case 1 filenames = %v, want 102:tag_102.mp4 and 103:tag_103.mp4", gotNames)
	}

	// Case 2: Out-of-order arrival (single video arrives first, filtered photo arrives second)
	// -> single-item silent path inherits caption, matches MESSAGE-REGEX rule, and replies to video.
	repliedBefore := len(repliedToIDs)
	send(newTestVideoMessage(peer, 202, 1002, ""))
	send(newTestPhotoMessage(peer, 201, 1002, "特别内容\n#special"))
	records = waitRecords(2)
	var singleSpec taskspec.TGFile
	for _, rec := range records {
		var s taskspec.TGFile
		if err := json.Unmarshal([]byte(rec.Params), &s); err != nil {
			t.Fatalf("unmarshal params: %v", err)
		}
		if len(s.Items) == 1 {
			singleSpec = s
		}
	}
	if len(singleSpec.Items) != 1 {
		t.Fatalf("expected single-item task record, got %v", records)
	}
	if singleSpec.Items[0].Name != "special_202.mp4" {
		t.Errorf("case 2 filename = %q, want special_202.mp4", singleSpec.Items[0].Name)
	}
	if singleSpec.Items[0].Path != "matched/special_202.mp4" {
		t.Errorf("case 2 path = %q, want matched/special_202.mp4", singleSpec.Items[0].Path)
	}
	if len(repliedToIDs) <= repliedBefore || repliedToIDs[len(repliedToIDs)-1] != 202 {
		t.Errorf("case 2 reply target = %v, want reply to allowed video 202", repliedToIDs)
	}

	// Case 3: Entire album filtered out -> no reply, no task, captions map cleaned up.
	repliedBefore = len(repliedToIDs)
	send(newTestPhotoMessage(peer, 301, 1003, "纯图相册\n#ignored"))
	time.Sleep(120 * time.Millisecond)
	if len(repliedToIDs) != repliedBefore {
		t.Errorf("case 3 unexpectedly sent a reply for fully-filtered group")
	}
	keyFiltered := mediaGroupKey{chatID: userID, userID: userID, groupID: 1003}
	mediaGroupHandler.mu.Lock()
	_, captionLeaked := mediaGroupHandler.captions[keyFiltered]
	_, timerLeaked := mediaGroupHandler.timers[keyFiltered]
	mediaGroupHandler.mu.Unlock()
	if captionLeaked || timerLeaked {
		t.Errorf("case 3 leaked state: caption=%v timer=%v", captionLeaked, timerLeaked)
	}

	// Case 4: MergeForward with two distinct albums whose photos are filtered -> captions stay isolated by grouped_id.
	user.MergeForward = true
	if err := database.UpdateUser(t.Context(), user); err != nil {
		t.Fatal(err)
	}
	send(newTestPhotoMessage(peer, 401, 2001, "相册A\n#alpha"))
	send(newTestVideoMessage(peer, 402, 2001, ""))
	send(newTestPhotoMessage(peer, 403, 2002, "相册B\n#beta"))
	send(newTestVideoMessage(peer, 404, 2002, ""))
	records = waitRecords(3)
	var mergedSpec taskspec.TGFile
	for _, rec := range records {
		var s taskspec.TGFile
		if err := json.Unmarshal([]byte(rec.Params), &s); err != nil {
			t.Fatalf("unmarshal params: %v", err)
		}
		for _, item := range s.Items {
			if item.MessageID == 402 {
				mergedSpec = s
				break
			}
		}
	}
	mergedNames := make(map[int]string)
	for _, item := range mergedSpec.Items {
		mergedNames[item.MessageID] = item.Name
	}
	if mergedNames[402] != "alpha_402.mp4" || mergedNames[404] != "beta_404.mp4" {
		t.Fatalf("case 4 merged filenames = %v, want 402:alpha_402.mp4 and 404:beta_404.mp4", mergedNames)
	}
}

func TestHandleBatchSavePreservesFilteredAlbumCaption(t *testing.T) {
	const (
		userID    = 61
		channelID = 234567
	)
	database.Init(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	origCfg := config.C()
	cfg := origCfg
	cfg.Media.AllowedMediaTypes = []string{string(mediatype.Video)}
	config.Set(cfg)
	t.Cleanup(func() {
		config.Set(origCfg)
		for _, task := range core.GetQueuedTasks(t.Context()) {
			_ = core.CancelTask(t.Context(), task.ID)
		}
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})

	if err := database.CreateUser(t.Context(), userID); err != nil {
		t.Fatal(err)
	}
	user, err := database.GetUserByChatID(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	user.FilenameStrategy = fnamest.Message.String()
	if err := database.UpdateUser(t.Context(), user); err != nil {
		t.Fatal(err)
	}

	userPeer := &tg.PeerUser{UserID: userID}
	chanPeer := &tg.PeerChannel{ChannelID: channelID}
	photoMsg := newTestPhotoMessage(chanPeer, 10, 8001, "批量标题\n#batchtag")
	videoMsg := newTestVideoMessage(chanPeer, 11, 8001, "")

	peers := tgstorage.NewPeerStorage(nil, true)
	peers.AddPeer(userID, 1, tgstorage.TypeUser, "")
	peers.AddPeer(channelID, 99, tgstorage.TypeChannel, "demo")
	entities := &tg.Entities{Users: map[int64]*tg.User{userID: {ID: userID, AccessHash: 1}}}
	raw := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		switch req := input.(type) {
		case *tg.MessagesSendMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 77}
		case *tg.MessagesEditMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShort{Update: &tg.UpdateEditMessage{
				Message: &tg.Message{PeerID: userPeer, ID: req.ID, Message: req.Message},
			}}
		case *tg.ContactsResolveUsernameRequest:
			output.(*tg.ContactsResolvedPeer).Peer = chanPeer
			output.(*tg.ContactsResolvedPeer).Chats = []tg.ChatClass{&tg.Channel{ID: channelID, AccessHash: 99, Username: "demo"}}
		case *tg.ChannelsGetMessagesRequest:
			output.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{
				Messages: []tg.MessageClass{photoMsg, videoMsg},
			}
		}
		return nil
	}))

	base := dirutil.WithContext(t.Context(), &database.Dir{Path: "saved"})
	base = storage.WithContext(base, &stubMediaStorage{name: "local"})
	ctx := ext.NewContext(base, raw, peers, &tg.User{ID: 9999}, message.NewSender(raw), entities, false)

	cmdMsg := &tg.Message{ID: 1, PeerID: userPeer, Message: "/save @demo 10-11 #batchtag"}
	cmdMsg.SetFromID(userPeer)
	upd := &ext.Update{
		UpdateClass:      &tg.UpdateNewMessage{Message: cmdMsg},
		EffectiveMessage: types.ConstructMessage(cmdMsg),
		Entities:         entities,
	}

	if err := handleBatchSave(ctx, upd, []string{"@demo", "10-11", "#batchtag"}); err != dispatcher.EndGroups {
		t.Fatalf("handleBatchSave: %v", err)
	}
	records, _, err := database.ListTaskRecords(t.Context(), database.TaskFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("task records = %d, want 1", len(records))
	}
	var spec taskspec.TGFile
	if err := json.Unmarshal([]byte(records[0].Params), &spec); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	if len(spec.Items) != 1 || spec.Items[0].Name != "batchtag_11.mp4" {
		t.Fatalf("batch save items = %+v, want single batchtag_11.mp4", spec.Items)
	}
}
