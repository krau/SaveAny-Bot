package handlers

import (
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/client/bot/handlers/utils/dirutil"
	"github.com/krau/SaveAny-Bot/client/bot/handlers/utils/mediautil"
	"github.com/krau/SaveAny-Bot/client/bot/handlers/utils/msgelem"
	"github.com/krau/SaveAny-Bot/client/bot/handlers/utils/shortcut"
	"github.com/krau/SaveAny-Bot/common/i18n"
	"github.com/krau/SaveAny-Bot/common/i18n/i18nk"
	"github.com/krau/SaveAny-Bot/common/mediafilter"
	"github.com/krau/SaveAny-Bot/config"
	"github.com/krau/SaveAny-Bot/database"
	"github.com/krau/SaveAny-Bot/pkg/tcbdata"
	"github.com/krau/SaveAny-Bot/pkg/tfile"
	"github.com/krau/SaveAny-Bot/storage"
	"github.com/krau/mygotg/dispatcher"
	"github.com/krau/mygotg/ext"
)

// mediaGroupKey uniquely identifies a media group by chat, sender, and group
// ID so files from different users in the same chat can never be mixed.
// A zero groupID represents a user's timed merge-forward window.
type mediaGroupKey struct {
	chatID  int64
	userID  int64
	groupID int64
}

type MediaGroupHandler struct {
	groups          map[mediaGroupKey][]tfile.TGFileMessage
	merged          map[mediaGroupKey]bool
	captions        map[mediaGroupKey]map[int64]string
	timers          map[mediaGroupKey]*time.Timer
	gen             map[mediaGroupKey]uint64
	mu              sync.Mutex
	timeoutOverride time.Duration
}

func (m *MediaGroupHandler) effectiveTimeout() time.Duration {
	if m.timeoutOverride > 0 {
		return m.timeoutOverride
	}
	return time.Duration(max(config.C().Telegram.MediaGroupTimeout, 1)) * time.Second
}

var (
	mediaGroupHandler = &MediaGroupHandler{
		groups:   make(map[mediaGroupKey][]tfile.TGFileMessage),
		merged:   make(map[mediaGroupKey]bool),
		captions: make(map[mediaGroupKey]map[int64]string),
		timers:   make(map[mediaGroupKey]*time.Timer),
		gen:      make(map[mediaGroupKey]uint64),
		mu:       sync.Mutex{},
	}
)

func recordFilteredGroupCaption(ctx *ext.Context, update *ext.Update, key mediaGroupKey, message *tg.Message) {
	msgGroupID, grouped := message.GetGroupedID()
	if !grouped || msgGroupID == 0 {
		return
	}
	caption := message.GetMessage()
	if strings.TrimSpace(caption) == "" {
		return
	}
	mediaGroupHandler.mu.Lock()
	defer mediaGroupHandler.mu.Unlock()
	if mediaGroupHandler.captions == nil {
		mediaGroupHandler.captions = make(map[mediaGroupKey]map[int64]string)
	}
	if mediaGroupHandler.captions[key] == nil {
		mediaGroupHandler.captions[key] = make(map[int64]string)
	}
	if mediaGroupHandler.captions[key][msgGroupID] == "" {
		mediaGroupHandler.captions[key][msgGroupID] = caption
	}
	timeout := mediaGroupHandler.effectiveTimeout()
	if timer, exists := mediaGroupHandler.timers[key]; exists {
		// Keep the existing callback so replies target an allowed item rather
		// than the filtered message when items arrive out of order.
		timer.Reset(timeout)
		return
	}
	if mediaGroupHandler.gen == nil {
		mediaGroupHandler.gen = make(map[mediaGroupKey]uint64)
	}
	gen := mediaGroupHandler.gen[key] + 1
	mediaGroupHandler.gen[key] = gen
	mediaGroupHandler.timers[key] = time.AfterFunc(timeout, func() {
		processMediaGroupFromTimer(ctx, update, key, gen)
	})
}

func handleGroupMediaMessage(ctx *ext.Context, update *ext.Update, message *tg.Message, groupID int64, mergeBatch bool) error {
	logger := log.FromContext(ctx)
	media := message.Media
	if !mediautil.IsSupported(media) {
		return dispatcher.EndGroups
	}
	userId := responsibleUserID(update)
	key := mediaGroupKey{
		chatID:  update.EffectiveChat().GetID(),
		userID:  userId,
		groupID: groupID,
	}
	if !mediafilter.Allowed(media) {
		recordFilteredGroupCaption(ctx, update, key, message)
		return dispatcher.EndGroups
	}
	userDB, err := database.GetUserByChatID(ctx, userId)
	if err != nil {
		return err
	}
	tfOpts := mediautil.TfileOptions(ctx, userDB, message)
	file, err := tfile.FromMediaMessage(media, ctx.Raw, message, tfOpts...)
	if err != nil {
		logger.Errorf("Failed to get file from media: %s", err)
		return dispatcher.EndGroups
	}
	mediaGroupHandler.mu.Lock()
	defer mediaGroupHandler.mu.Unlock()
	if mediaGroupHandler.groups[key] == nil {
		mediaGroupHandler.groups[key] = make([]tfile.TGFileMessage, 0)
	}
	mediaGroupHandler.groups[key] = append(mediaGroupHandler.groups[key], file)
	if mergeBatch {
		mediaGroupHandler.merged[key] = true
	}

	if timer, exists := mediaGroupHandler.timers[key]; exists {
		timer.Stop()
	}
	if mediaGroupHandler.gen == nil {
		mediaGroupHandler.gen = make(map[mediaGroupKey]uint64)
	}
	gen := mediaGroupHandler.gen[key] + 1
	mediaGroupHandler.gen[key] = gen
	mediaGroupHandler.timers[key] = time.AfterFunc(mediaGroupHandler.effectiveTimeout(), func() {
		processMediaGroupFromTimer(ctx, update, key, gen)
	})
	return dispatcher.EndGroups
}

func processMediaGroupFromTimer(ctx *ext.Context, update *ext.Update, key mediaGroupKey, gen uint64) {
	mediaGroupHandler.mu.Lock()
	if mediaGroupHandler.gen[key] != gen {
		mediaGroupHandler.mu.Unlock()
		return
	}
	items := mediaGroupHandler.groups[key]
	merged := mediaGroupHandler.merged[key]
	extraCaptions := mediaGroupHandler.captions[key]
	delete(mediaGroupHandler.groups, key)
	delete(mediaGroupHandler.merged, key)
	delete(mediaGroupHandler.captions, key)
	delete(mediaGroupHandler.timers, key)
	delete(mediaGroupHandler.gen, key)
	mediaGroupHandler.mu.Unlock()
	processMediaGroupItems(ctx, update, key, items, merged, extraCaptions)
}

func processMediaGroup(ctx *ext.Context, update *ext.Update, key mediaGroupKey) {
	mediaGroupHandler.mu.Lock()
	items := mediaGroupHandler.groups[key]
	merged := mediaGroupHandler.merged[key]
	extraCaptions := mediaGroupHandler.captions[key]
	delete(mediaGroupHandler.groups, key)
	delete(mediaGroupHandler.merged, key)
	delete(mediaGroupHandler.captions, key)
	delete(mediaGroupHandler.timers, key)
	delete(mediaGroupHandler.gen, key)
	mediaGroupHandler.mu.Unlock()
	processMediaGroupItems(ctx, update, key, items, merged, extraCaptions)
}

func processMediaGroupItems(ctx *ext.Context, update *ext.Update, key mediaGroupKey, items []tfile.TGFileMessage, merged bool, extraCaptions map[int64]string) {
	logger := log.FromContext(ctx)
	if len(items) == 0 {
		if len(extraCaptions) > 0 {
			logger.Debug("All media items in group were filtered", "groupID", key.groupID)
		} else {
			logger.Warn("No media items to process for group", "groupID", key.groupID)
		}
		return
	}
	logger.Debugf("Processing media group %d with %d items", key.groupID, len(items))

	userId := responsibleUserID(update)
	if userDB, err := database.GetUserByChatID(ctx, userId); err != nil {
		logger.Errorf("Failed to get user by chat ID %d for album captions: %s", userId, err)
	} else {
		items = mediautil.ApplyAlbumCaptionsWithFallback(ctx, userDB, items, extraCaptions)
	}
	msg, err := ctx.Reply(update, ext.ReplyTextString(i18n.T(i18nk.BotMsgMediaGroupInfoSavingFiles, nil)), nil)
	if err != nil {
		logger.Errorf("Failed to reply: %s", err)
		return
	}
	stor := storage.FromContext(ctx)
	if stor != nil {
		// In silent mode
		dirPath := dirutil.PathFromContext(ctx)
		if len(items) == 1 {
			shortcut.CreateAndAddTGFileTaskWithEdit(ctx, userId, key.chatID, stor, dirPath, items[0], msg.ID)
			return
		}
		shortcut.CreateAndAddBatchTGFileTaskWithOptions(ctx, userId, key.chatID, stor, dirPath, items, msg.ID, shortcut.BatchTaskOptions{
			MergeBatch: merged,
		})
		return
	}

	stors := storage.GetUserStorages(ctx, userId)
	markup, err := msgelem.BuildAddSelectStorageKeyboard(stors, tcbdata.Add{
		Files:      items,
		AsBatch:    len(items) > 1,
		MergeBatch: merged && len(items) > 1,
	})
	if err != nil {
		logger.Errorf("Failed to build storage selection keyboard: %s", err)
		ctx.EditMessage(key.chatID, &tg.MessagesEditMessageRequest{
			ID: msg.ID,
			Message: i18n.T(i18nk.BotMsgMediaGroupErrorBuildStorageSelectKeyboardFailed, map[string]any{
				"Error": err.Error(),
			}),
		})
		return
	}
	ctx.EditMessage(key.chatID, &tg.MessagesEditMessageRequest{
		ID: msg.ID,
		Message: i18n.T(i18nk.BotMsgMediaGroupInfoGroupFoundFilesSelectStorage, map[string]any{
			"Count": len(items),
		}),
		ReplyMarkup: markup,
	})
}
