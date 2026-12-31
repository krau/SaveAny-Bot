package telegraph

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/charmbracelet/log"
	"github.com/gotd/td/telegram/message/entity"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/common/i18n"
	"github.com/krau/SaveAny-Bot/common/i18n/i18nk"
	"github.com/krau/SaveAny-Bot/common/utils/progressutil"
	"github.com/krau/SaveAny-Bot/common/utils/tgutil"
)

type ProgressTracker interface {
	OnStart(ctx context.Context, info TaskInfo)
	OnProgress(ctx context.Context, info TaskInfo)
	OnDone(ctx context.Context, info TaskInfo, err error)
}

type Progress struct {
	MessageID int
	ChatID    int64
	editsMu   sync.Mutex
	edits     *tgutil.ProgressEditQueue
}

func (p *Progress) OnStart(ctx context.Context, info TaskInfo) {
	logger := log.FromContext(ctx)
	logger.Debugf("Telegraph task progress tracking started for message %d in chat %d", p.MessageID, p.ChatID)
	entityBuilder := entity.Builder{}
	var entities []tg.MessageEntityClass
	if err := styling.Perform(&entityBuilder,
		styling.Plain(i18n.T(i18nk.BotMsgProgressTelegraphStartPrefix, nil)),
		styling.Code(fmt.Sprintf("%d", info.TotalPics())),
	); err != nil {
		log.FromContext(ctx).Errorf("Failed to build entities: %s", err)
		return
	}
	text, entities := entityBuilder.Complete()
	req := &tg.MessagesEditMessageRequest{
		ID: p.MessageID,
	}
	req.SetMessage(text)
	req.SetEntities(entities)
	req.SetReplyMarkup(tgutil.BuildCancelMarkup(info.TaskID()))
	p.submit(ctx, req, false)
}

func (p *Progress) OnProgress(ctx context.Context, info TaskInfo) {
	if !progressutil.ShouldUpdateCount(info.Downloaded(), int64(info.TotalPics())) {
		return
	}
	log.FromContext(ctx).Debugf("Progress update: %s, %d/%d", info.TaskID(), info.Downloaded(), info.TotalPics())
	entityBuilder := entity.Builder{}
	var entities []tg.MessageEntityClass
	if err := styling.Perform(&entityBuilder,
		styling.Plain(i18n.T(i18nk.BotMsgProgressTelegraphProgressPrefix, nil)),
		styling.Code(fmt.Sprintf("%d/%d", info.Downloaded(), info.TotalPics())),
	); err != nil {
		log.FromContext(ctx).Errorf("Failed to build entities: %s", err)
		return
	}
	text, entities := entityBuilder.Complete()
	req := &tg.MessagesEditMessageRequest{
		ID: p.MessageID,
	}
	req.SetMessage(text)
	req.SetEntities(entities)
	req.SetReplyMarkup(tgutil.BuildCancelMarkup(info.TaskID()))
	p.submit(ctx, req, false)
}

func (p *Progress) OnDone(ctx context.Context, info TaskInfo, err error) {
	logger := log.FromContext(ctx)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			logger.Infof("Telegraph task %s was canceled", info.TaskID())
			p.submit(ctx, &tg.MessagesEditMessageRequest{
				ID: p.MessageID,
				Message: i18n.T(i18nk.BotMsgProgressTaskCanceledWithId, map[string]any{
					"TaskID": info.TaskID(),
				}),
			}, true)
		} else {
			logger.Errorf("Telegraph task %s failed: %s", info.TaskID(), err)
			p.submit(ctx, &tg.MessagesEditMessageRequest{
				ID: p.MessageID,
				Message: i18n.T(i18nk.BotMsgProgressTaskFailedWithError, map[string]any{
					"Error": err.Error(),
				}),
			}, true)
		}
		return
	}
	logger.Infof("Telegraph task %s completed successfully", info.TaskID())

	entityBuilder := entity.Builder{}
	if err := styling.Perform(&entityBuilder,
		styling.Plain(i18n.T(i18nk.BotMsgProgressTelegraphDonePrefix, nil)),
		styling.Code(fmt.Sprintf("%d", info.TotalPics())),
		styling.Plain(i18n.T(i18nk.BotMsgProgressSavePathPrefix, nil)),
		styling.Code(fmt.Sprintf("[%s]:%s", info.StorageName(), info.StoragePath())),
	); err != nil {
		logger.Errorf("Failed to build entities: %s", err)
		return
	}
	text, entities := entityBuilder.Complete()
	req := &tg.MessagesEditMessageRequest{
		ID: p.MessageID,
	}
	req.SetMessage(text)
	req.SetEntities(entities)

	p.submit(ctx, req, true)
}

// submit queues a progress edit so a FLOOD_WAIT or a slow RPC never blocks
// the task goroutine; intermediate edits are coalesced by the queue and the
// final edit always stays last.
func (p *Progress) submit(ctx context.Context, req *tg.MessagesEditMessageRequest, final bool) {
	if tgutil.ExtFromContext(ctx) == nil {
		return
	}
	p.editsMu.Lock()
	defer p.editsMu.Unlock()
	if p.edits == nil {
		p.edits = tgutil.NewProgressEditQueue(tgutil.SendProgressEdit)
	}
	p.edits.Submit(ctx, p.ChatID, req, final)
}

func NewProgress(messageID int, chatID int64) *Progress {
	return &Progress{
		MessageID: messageID,
		ChatID:    chatID,
	}
}
