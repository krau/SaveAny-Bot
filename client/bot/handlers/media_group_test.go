package handlers

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/client/bot/handlers/utils/dirutil"
	storcfg "github.com/krau/SaveAny-Bot/config/storage"
	"github.com/krau/SaveAny-Bot/core"
	"github.com/krau/SaveAny-Bot/database"
	storenum "github.com/krau/SaveAny-Bot/pkg/enums/storage"
	"github.com/krau/SaveAny-Bot/pkg/taskspec"
	"github.com/krau/SaveAny-Bot/pkg/tfile"
	"github.com/krau/SaveAny-Bot/storage"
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
