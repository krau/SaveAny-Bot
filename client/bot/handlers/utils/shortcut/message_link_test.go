package shortcut

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/config"
	"github.com/krau/SaveAny-Bot/database"
	"github.com/krau/SaveAny-Bot/pkg/enums/fnamest"
	"github.com/krau/SaveAny-Bot/pkg/mediatype"
	"github.com/krau/mygotg/ext"
	tgstorage "github.com/krau/mygotg/storage"
	"github.com/krau/mygotg/types"
)

func TestGetFilesFromUpdateLinkPreservesFilteredAlbumCaption(t *testing.T) {
	const (
		userID    = 60
		channelID = 123456
	)
	database.Init(t.Context(), filepath.Join(t.TempDir(), "test.db"))
	origCfg := config.C()
	cfg := origCfg
	cfg.Media.AllowedMediaTypes = []string{string(mediatype.Video)}
	config.Set(cfg)
	t.Cleanup(func() {
		config.Set(origCfg)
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
	photoMsg := &tg.Message{
		ID:      10,
		PeerID:  chanPeer,
		Message: "频道相册标题\n#linktag",
	}
	photoMsg.SetMedia(&tg.MessageMediaPhoto{
		Photo: &tg.Photo{
			ID:         10,
			AccessHash: 1,
			Sizes:      []tg.PhotoSizeClass{&tg.PhotoSize{Type: "y", W: 10, H: 10, Size: 10}},
		},
	})
	photoMsg.SetGroupedID(7001)
	videoMsg := &tg.Message{
		ID:     11,
		PeerID: chanPeer,
	}
	videoMsg.SetMedia(&tg.MessageMediaDocument{
		Document: &tg.Document{
			ID:         11,
			AccessHash: 1,
			MimeType:   "video/mp4",
			Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeVideo{}},
		},
	})
	videoMsg.SetGroupedID(7001)

	peers := tgstorage.NewPeerStorage(nil, true)
	peers.AddPeer(userID, 1, tgstorage.TypeUser, "")
	peers.AddPeer(channelID, 99, tgstorage.TypeChannel, "demo")
	entities := &tg.Entities{Users: map[int64]*tg.User{userID: {ID: userID, AccessHash: 1}}}
	raw := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		switch req := input.(type) {
		case *tg.MessagesSendMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 88}
		case *tg.MessagesEditMessageRequest:
			output.(*tg.UpdatesBox).Updates = &tg.UpdateShort{Update: &tg.UpdateEditMessage{
				Message: &tg.Message{PeerID: userPeer, ID: req.ID, Message: req.Message},
			}}
		case *tg.ContactsResolveUsernameRequest:
			output.(*tg.ContactsResolvedPeer).Peer = chanPeer
			output.(*tg.ContactsResolvedPeer).Chats = []tg.ChatClass{&tg.Channel{ID: channelID, AccessHash: 99, Username: "demo"}}
		case *tg.ChannelsGetMessagesRequest:
			var msgs []tg.MessageClass
			for _, idClass := range req.ID {
				id, ok := idClass.(*tg.InputMessageID)
				if !ok {
					continue
				}
				switch id.ID {
				case 10:
					msgs = append(msgs, photoMsg)
				case 11:
					msgs = append(msgs, videoMsg)
				}
			}
			output.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: msgs}
		}
		return nil
	}))
	ctx := ext.NewContext(t.Context(), raw, peers, &tg.User{ID: 9999}, message.NewSender(raw), entities, false)

	linkMsg := &tg.Message{
		ID:      1,
		PeerID:  userPeer,
		Message: "https://t.me/demo/10",
	}
	linkMsg.SetFromID(userPeer)
	upd := &ext.Update{
		UpdateClass:      &tg.UpdateNewMessage{Message: linkMsg},
		EffectiveMessage: types.ConstructMessage(linkMsg),
		Entities:         entities,
	}

	_, files, _, err := GetFilesFromUpdateLinkMessageWithReplyEdit(ctx, upd)
	if err != nil {
		t.Fatalf("GetFilesFromUpdateLinkMessageWithReplyEdit: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("len(files) = %d, want 1", len(files))
	}
	if files[0].Name() != "linktag_11.mp4" {
		t.Errorf("file name = %q, want linktag_11.mp4", files[0].Name())
	}
	if files[0].Message().GetMessage() != "频道相册标题\n#linktag" {
		t.Errorf("file caption = %q, want 频道相册标题\\n#linktag", files[0].Message().GetMessage())
	}
}
