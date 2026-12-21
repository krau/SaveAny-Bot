package shortcut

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
	storcfg "github.com/krau/SaveAny-Bot/config/storage"
	"github.com/krau/SaveAny-Bot/core"
	"github.com/krau/SaveAny-Bot/database"
	storenum "github.com/krau/SaveAny-Bot/pkg/enums/storage"
	"github.com/krau/SaveAny-Bot/pkg/rule"
	"github.com/krau/SaveAny-Bot/pkg/taskspec"
	"github.com/krau/SaveAny-Bot/pkg/tfile"
	"github.com/krau/mygotg/dispatcher"
	"github.com/krau/mygotg/ext"
	tgstorage "github.com/krau/mygotg/storage"
)

type stubStorage struct {
	name string
}

func (s *stubStorage) Init(context.Context, storcfg.StorageConfig) error { return nil }
func (s *stubStorage) Type() storenum.StorageType                        { return storenum.Local }
func (s *stubStorage) Name() string                                      { return s.name }
func (s *stubStorage) Save(context.Context, io.Reader, string) error     { return nil }
func (s *stubStorage) Exists(context.Context, string) (bool, error)      { return false, nil }

func newTestExtContext(t *testing.T, userID int64) *ext.Context {
	t.Helper()
	peer := &tg.PeerUser{UserID: userID}
	peers := tgstorage.NewPeerStorage(nil, true)
	peers.AddPeer(userID, 1, tgstorage.TypeUser, "")
	entities := &tg.Entities{Users: map[int64]*tg.User{userID: {ID: userID, AccessHash: 1}}}
	raw := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		switch req := input.(type) {
		case *tg.MessagesEditMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShort{Update: &tg.UpdateEditMessage{
				Message: &tg.Message{PeerID: peer, ID: req.ID, Message: req.Message},
			}}
		case *tg.MessagesSendMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 10}
		}
		return nil
	}))
	return ext.NewContext(t.Context(), raw, peers, nil, message.NewSender(raw), entities, false)
}

func makeTestTGFile(t *testing.T, raw *tg.Client, msgID int, groupID int64, name string) tfile.TGFileMessage {
	t.Helper()
	media := &tg.MessageMediaDocument{
		Document: &tg.Document{
			ID:         int64(msgID),
			AccessHash: 1,
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeFilename{FileName: name},
			},
		},
	}
	msg := &tg.Message{
		ID:     msgID,
		PeerID: &tg.PeerUser{UserID: 42},
		Media:  media,
	}
	if groupID != 0 {
		msg.SetGroupedID(groupID)
	}
	file, err := tfile.FromMediaMessage(media, raw, msg, tfile.WithName(name))
	if err != nil {
		t.Fatalf("FromMediaMessage: %v", err)
	}
	return file
}

func TestCreateAndAddTGFileTaskSkipsLiteralNewForAlbum(t *testing.T) {
	const userID = 42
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
	if err := database.UpdateUserApplyRule(t.Context(), userID, true); err != nil {
		t.Fatal(err)
	}
	user, err := database.GetUserByChatID(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateRule(t.Context(), &database.Rule{
		UserID:  user.ID,
		Type:    rule.IsAlbum.String(),
		Content: "true",
		DirPath: rule.RuleDirPathNewForAlbum,
	}); err != nil {
		t.Fatal(err)
	}

	ctx := newTestExtContext(t, userID)
	file := makeTestTGFile(t, ctx.Raw, 101, 9001, "photo.jpg")
	if err := CreateAndAddTGFileTaskWithEdit(ctx, userID, userID, &stubStorage{name: "local"}, "inbox", file, 2); err != dispatcher.EndGroups {
		t.Fatalf("CreateAndAddTGFileTaskWithEdit: %v", err)
	}

	records, _, err := database.ListTaskRecords(t.Context(), database.TaskFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("task records = %d, want 1", len(records))
	}
	if records[0].Path != "inbox/photo.jpg" {
		t.Fatalf("task path = %q, want %q", records[0].Path, "inbox/photo.jpg")
	}
}

func TestCreateAndAddBatchTGFileTaskKeepsUngroupedFilesOnNewForAlbum(t *testing.T) {
	const userID = 43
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
	if err := database.UpdateUserApplyRule(t.Context(), userID, true); err != nil {
		t.Fatal(err)
	}
	user, err := database.GetUserByChatID(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateRule(t.Context(), &database.Rule{
		UserID:  user.ID,
		Type:    rule.FileNameRegex.String(),
		Content: ".*",
		DirPath: rule.RuleDirPathNewForAlbum,
	}); err != nil {
		t.Fatal(err)
	}

	ctx := newTestExtContext(t, userID)
	files := []tfile.TGFileMessage{
		makeTestTGFile(t, ctx.Raw, 201, 8888, "a.jpg"),
		makeTestTGFile(t, ctx.Raw, 202, 8888, "b.jpg"),
		makeTestTGFile(t, ctx.Raw, 203, 0, "solo.mp4"),
	}
	if err := CreateAndAddBatchTGFileTaskWithEdit(ctx, userID, userID, &stubStorage{name: "local"}, "inbox", files, 2); err != dispatcher.EndGroups {
		t.Fatalf("CreateAndAddBatchTGFileTaskWithEdit: %v", err)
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
		t.Fatalf("unmarshal task params: %v", err)
	}
	got := make(map[string]string, len(spec.Items))
	for _, item := range spec.Items {
		got[item.Name] = item.Path
	}
	want := map[string]string{
		"a.jpg":    "inbox/a/a.jpg",
		"b.jpg":    "inbox/a/b.jpg",
		"solo.mp4": "inbox/solo.mp4",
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

func TestCreateAndAddMergedBatchCombinesAlbumAndVideoIntoOneFolder(t *testing.T) {
	const userID = 44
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
	if err := database.UpdateUserApplyRule(t.Context(), userID, true); err != nil {
		t.Fatal(err)
	}
	user, err := database.GetUserByChatID(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateRule(t.Context(), &database.Rule{
		UserID:  user.ID,
		Type:    rule.IsAlbum.String(),
		Content: "true",
		DirPath: rule.RuleDirPathNewForAlbum,
	}); err != nil {
		t.Fatal(err)
	}

	ctx := newTestExtContext(t, userID)
	files := []tfile.TGFileMessage{
		makeTestTGFile(t, ctx.Raw, 301, 8888, "pic1.jpg"),
		makeTestTGFile(t, ctx.Raw, 302, 8888, "pic2.jpg"),
		makeTestTGFile(t, ctx.Raw, 303, 0, "clip.mp4"),
	}
	if err := CreateAndAddBatchTGFileTaskWithOptions(ctx, userID, userID, &stubStorage{name: "local"}, "inbox", files, 2, BatchTaskOptions{
		MergeBatch: true,
	}); err != dispatcher.EndGroups {
		t.Fatalf("CreateAndAddBatchTGFileTaskWithOptions: %v", err)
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
		t.Fatalf("unmarshal task params: %v", err)
	}
	got := make(map[string]string, len(spec.Items))
	for _, item := range spec.Items {
		got[item.Name] = item.Path
	}
	want := map[string]string{
		"pic1.jpg": "inbox/pic1/pic1.jpg",
		"pic2.jpg": "inbox/pic1/pic2.jpg",
		"clip.mp4": "inbox/pic1/clip.mp4",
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

func TestCreateAndAddMergedBatchWithoutRulesCreatesSharedFolder(t *testing.T) {
	const userID = 45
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

	ctx := newTestExtContext(t, userID)
	files := []tfile.TGFileMessage{
		makeTestTGFile(t, ctx.Raw, 401, 0, "clip.mp4"),
		makeTestTGFile(t, ctx.Raw, 402, 0, "photo.jpg"),
	}
	if err := CreateAndAddBatchTGFileTaskWithOptions(ctx, userID, userID, &stubStorage{name: "local"}, "inbox", files, 2, BatchTaskOptions{
		MergeBatch: true,
	}); err != dispatcher.EndGroups {
		t.Fatalf("CreateAndAddBatchTGFileTaskWithOptions: %v", err)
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
		t.Fatalf("unmarshal task params: %v", err)
	}
	got := make(map[string]string, len(spec.Items))
	for _, item := range spec.Items {
		got[item.Name] = item.Path
	}
	want := map[string]string{
		"clip.mp4":  "inbox/clip/clip.mp4",
		"photo.jpg": "inbox/clip/photo.jpg",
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
