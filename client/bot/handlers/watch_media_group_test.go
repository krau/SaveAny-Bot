package handlers

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/client/bot/handlers/utils/mediautil"
	"github.com/krau/SaveAny-Bot/core"
	"github.com/krau/SaveAny-Bot/database"
	"github.com/krau/SaveAny-Bot/pkg/enums/fnamest"
	"github.com/krau/SaveAny-Bot/pkg/rule"
	"github.com/krau/SaveAny-Bot/pkg/taskspec"
	"github.com/krau/SaveAny-Bot/pkg/tfile"
	"github.com/krau/mygotg/ext"
)

func TestWatchFilteredCaptionCacheTTL(t *testing.T) {
	mgr := &watchMediaGroupHandler{
		groups:   make(map[int64]map[uint][]tfile.TGFileMessage),
		timers:   make(map[int64]map[uint]*time.Timer),
		captions: make(map[watchCaptionKey]watchCaptionEntry),
	}

	mgr.recordFilteredCaption(10, 1001, "第一条\n#tag", 50*time.Millisecond)
	mgr.recordFilteredCaption(10, 1001, "第二条\n#other", 50*time.Millisecond)
	if got := mgr.filteredCaption(10, 1001); got != "第一条\n#tag" {
		t.Fatalf("filteredCaption() = %q, want first caption", got)
	}
	byChat := mgr.filteredCaptionsForChat(10)
	if byChat[1001] != "第一条\n#tag" {
		t.Fatalf("filteredCaptionsForChat() = %v", byChat)
	}

	time.Sleep(70 * time.Millisecond)
	if got := mgr.filteredCaption(10, 1001); got != "" {
		t.Fatalf("expired filteredCaption() = %q, want empty", got)
	}
}

func TestProcessWatchMediaGroupUsesFilteredCaptionFallback(t *testing.T) {
	const userID = 59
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
		Content: `#watchtag`,
		DirPath: "watched",
	}); err != nil {
		t.Fatal(err)
	}
	user, err = database.GetUserByChatID(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}

	peer := &tg.PeerUser{UserID: userID}
	msg1 := newTestVideoMessage(peer, 501, 5001, "")
	msg2 := newTestVideoMessage(peer, 502, 5001, "")
	f1, err := tfile.FromMediaMessage(msg1.Media, nil, msg1, mediautil.TfileOptions(t.Context(), user, msg1)...)
	if err != nil {
		t.Fatal(err)
	}
	f2, err := tfile.FromMediaMessage(msg2.Media, nil, msg2, mediautil.TfileOptions(t.Context(), user, msg2)...)
	if err != nil {
		t.Fatal(err)
	}

	ctx := &ext.Context{Context: t.Context()}
	processWatchMediaGroup(ctx, ctx, user, &stubMediaStorage{name: "local"}, "default", []tfile.TGFileMessage{f1, f2}, map[int64]string{
		5001: "频道视频\n#watchtag",
	})

	records, _, err := database.ListTaskRecords(t.Context(), database.TaskFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("task records = %d, want 2", len(records))
	}
	got := make(map[int]string)
	for _, rec := range records {
		var spec taskspec.TGFile
		if err := json.Unmarshal([]byte(rec.Params), &spec); err != nil {
			t.Fatalf("unmarshal params: %v", err)
		}
		got[spec.Items[0].MessageID] = spec.Items[0].Path
	}
	want := map[int]string{
		501: "watched/watchtag_501/watchtag_501.mp4",
		502: "watched/watchtag_501/watchtag_502.mp4",
	}
	for id, wantPath := range want {
		if got[id] != wantPath {
			t.Errorf("msg %d path = %q, want %q", id, got[id], wantPath)
		}
	}
}
