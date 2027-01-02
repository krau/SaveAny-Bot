package mediautil

import (
	"context"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/database"
	"github.com/krau/SaveAny-Bot/pkg/enums/fnamest"
	"github.com/krau/SaveAny-Bot/pkg/tfile"
)

func TestFilenameForSanitizesOriginalName(t *testing.T) {
	t.Parallel()

	message := testDocumentMessage()
	if got := FilenameFor(context.Background(), &database.User{}, message); got != "file.txt" {
		t.Fatalf("FilenameFor() = %q, want file.txt", got)
	}
}

func TestBuildFilenameTemplateDataSanitizesOriginalName(t *testing.T) {
	t.Parallel()

	message := testDocumentMessage()
	data := BuildFilenameTemplateData(message)
	if got := data["origname"]; got != "file.txt" {
		t.Fatalf("origname = %q, want file.txt", got)
	}
}

func TestCollectAlbumCaptions(t *testing.T) {
	t.Parallel()

	photoMedia := &tg.MessageMediaPhoto{
		Photo: &tg.Photo{ID: 1, Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "y", W: 10, H: 10, Size: 10}}},
	}
	videoMedia := testVideoMedia(2)

	msg1 := &tg.Message{ID: 1, Media: photoMedia, Message: "标题文字\n#tag"}
	msg1.SetGroupedID(100)
	msg2 := &tg.Message{ID: 2, Media: videoMedia}
	msg2.SetGroupedID(100)
	msg3 := &tg.Message{ID: 3, Media: &tg.MessageMediaWebPage{}, Message: "unsupported"}
	msg3.SetGroupedID(200)
	msg4 := &tg.Message{ID: 4, Media: photoMedia, Message: "solo"}

	got := CollectAlbumCaptions([]*tg.Message{nil, msg1, msg2, msg3, msg4})
	if len(got) != 1 || got[100] != "标题文字\n#tag" {
		t.Fatalf("CollectAlbumCaptions() = %#v, want map[100:\"标题文字\\n#tag\"]", got)
	}
}

func TestApplyAlbumCaptionsWithFallback(t *testing.T) {
	t.Parallel()

	user := &database.User{FilenameStrategy: fnamest.Message.String()}

	makeVideo := func(msgID int, groupID int64, caption string) tfile.TGFileMessage {
		t.Helper()
		media := testVideoMedia(int64(msgID))
		msg := &tg.Message{ID: msgID, Media: media, Message: caption}
		if groupID != 0 {
			msg.SetGroupedID(groupID)
		}
		f, err := tfile.FromMediaMessage(media, nil, msg, TfileOptions(context.Background(), user, msg)...)
		if err != nil {
			t.Fatalf("FromMediaMessage: %v", err)
		}
		return f
	}

	v1 := makeVideo(32, 100, "")
	v2 := makeVideo(33, 100, "")
	v3 := makeVideo(34, 200, "自有标题\n#own")
	v4 := makeVideo(35, 200, "")
	solo := makeVideo(36, 0, "")
	soloOrigName := solo.Name()

	out := ApplyAlbumCaptionsWithFallback(context.Background(), user, []tfile.TGFileMessage{v1, v2, v3, v4, solo}, map[int64]string{
		100: "相册标题\n#tag",
		200: "被过滤图标题\n#filtered",
	})

	if out[0].Name() != "tag_32.mp4" || out[0].Message().GetMessage() != "相册标题\n#tag" {
		t.Errorf("group 100 item 0 = (%q, %q), want (tag_32.mp4, 相册标题\\n#tag)", out[0].Name(), out[0].Message().GetMessage())
	}
	if out[1].Name() != "tag_33.mp4" || out[1].Message().GetMessage() != "相册标题\n#tag" {
		t.Errorf("group 100 item 1 = (%q, %q), want (tag_33.mp4, 相册标题\\n#tag)", out[1].Name(), out[1].Message().GetMessage())
	}
	// Retained item caption in group 200 takes precedence over fallback and is not overwritten.
	if out[2].Name() != "own_34.mp4" || out[2].Message().GetMessage() != "自有标题\n#own" {
		t.Errorf("group 200 item 0 = (%q, %q), want (own_34.mp4, 自有标题\\n#own)", out[2].Name(), out[2].Message().GetMessage())
	}
	if out[3].Name() != "own_35.mp4" || out[3].Message().GetMessage() != "自有标题\n#own" {
		t.Errorf("group 200 item 1 = (%q, %q), want (own_35.mp4, 自有标题\\n#own)", out[3].Name(), out[3].Message().GetMessage())
	}
	// Ungrouped item stays untouched.
	if out[4].Name() != soloOrigName || out[4].Message().GetMessage() != "" {
		t.Errorf("solo item = (%q, %q), want (%q, \"\")", out[4].Name(), out[4].Message().GetMessage(), soloOrigName)
	}
}

func testVideoMedia(id int64) *tg.MessageMediaDocument {
	return &tg.MessageMediaDocument{
		Document: &tg.Document{
			ID:       id,
			MimeType: "video/mp4",
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeVideo{},
			},
		},
	}
}

func testDocumentMessage() *tg.Message {
	return &tg.Message{
		ID: 1,
		Media: &tg.MessageMediaDocument{
			Document: &tg.Document{
				ID: 1,
				Attributes: []tg.DocumentAttributeClass{
					&tg.DocumentAttributeFilename{FileName: `linked\file.txt`},
				},
			},
		},
	}
}
