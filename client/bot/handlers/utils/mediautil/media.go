package mediautil

import (
	"context"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/charmbracelet/log"
	"github.com/gotd/td/tg"
	"github.com/krau/SaveAny-Bot/common/utils/fsutil"
	"github.com/krau/SaveAny-Bot/common/utils/strutil"
	"github.com/krau/SaveAny-Bot/common/utils/tgutil"
	"github.com/krau/SaveAny-Bot/database"
	"github.com/krau/SaveAny-Bot/pkg/enums/fnamest"
	"github.com/krau/SaveAny-Bot/pkg/tfile"
)

func IsSupported(media tg.MessageMediaClass) bool {
	switch media.(type) {
	case *tg.MessageMediaDocument, *tg.MessageMediaPhoto:
		return true
	default:
		return false
	}
}

type FilenameTemplateData struct {
	MsgID    string `json:"msgid,omitempty"`
	MsgTags  string `json:"msgtags,omitempty"`
	MsgGen   string `json:"msggen,omitempty"`
	MsgDate  string `json:"msgdate,omitempty"`
	MsgRaw   string `json:"msgraw,omitempty"`
	OrigName string `json:"origname,omitempty"`
	ChatID   string `json:"chatid,omitempty"`
}

func (f FilenameTemplateData) ToMap() map[string]string {
	return map[string]string{
		"msgid":    f.MsgID,
		"msgtags":  f.MsgTags,
		"msggen":   f.MsgGen,
		"msgraw":   f.MsgRaw,
		"msgdate":  f.MsgDate,
		"origname": f.OrigName,
		"chatid":   f.ChatID,
	}
}

func TfileOptions(ctx context.Context, user *database.User, message *tg.Message) []tfile.TGFileOption {
	opts := make([]tfile.TGFileOption, 0)
	opts = append(opts, tfile.WithName(FilenameFor(ctx, user, message)), tfile.WithMessage(message))
	return opts
}

// FilenameFor resolves the configured filename strategy for one message.
func FilenameFor(ctx context.Context, user *database.User, message *tg.Message) string {
	switch user.FilenameStrategy {
	case fnamest.Message.String():
		return tgutil.GenFileNameFromMessage(*message)
	case fnamest.Template.String():
		if user.FilenameTemplate == "" {
			log.FromContext(ctx).Warnf("empty filename template")
			return tgutil.GenFileNameFromMessage(*message)
		}
		tmpl, err := template.New("filename").Parse(user.FilenameTemplate)
		if err != nil {
			log.FromContext(ctx).Errorf("failed to parse filename template: %s", err)
			return tgutil.GenFileNameFromMessage(*message)
		}
		data := BuildFilenameTemplateData(message)
		var sb strings.Builder
		if err := tmpl.Execute(&sb, data); err != nil {
			log.FromContext(ctx).Errorf("failed to execute filename template: %s", err)
			return tgutil.GenFileNameFromMessage(*message)
		}
		if sb.String() == "" {
			return tgutil.GenFileNameFromMessage(*message)
		}
		return sb.String()
	default:
		if name := tgutil.GetOriginalFileName(message.Media); name != "" {
			return name
		}
		return tgutil.GenFileNameFromMessage(*message)
	}
}

// CollectAlbumCaptions returns the first non-empty caption for each supported
// media group represented in msgs.
func CollectAlbumCaptions(msgs []*tg.Message) map[int64]string {
	var captions map[int64]string
	for _, msg := range msgs {
		if msg == nil || msg.Media == nil || !IsSupported(msg.Media) {
			continue
		}
		groupID, grouped := msg.GetGroupedID()
		if !grouped || groupID == 0 || strings.TrimSpace(msg.GetMessage()) == "" {
			continue
		}
		if captions == nil {
			captions = make(map[int64]string)
		}
		if captions[groupID] == "" {
			captions[groupID] = msg.GetMessage()
		}
	}
	return captions
}

// ApplyAlbumCaptions shares one album caption with the items that carry none,
// so filename templates and message rules see the same text for every file in
// the group.
func ApplyAlbumCaptions(ctx context.Context, user *database.User, files []tfile.TGFileMessage) []tfile.TGFileMessage {
	return ApplyAlbumCaptionsWithFallback(ctx, user, files, nil)
}

// ApplyAlbumCaptionsWithFallback works like ApplyAlbumCaptions, falling back to
// extraCaptions[groupID] when no retained item in a group carries a caption
// (for example, when the captioned item was dropped by media filtering).
func ApplyAlbumCaptionsWithFallback(ctx context.Context, user *database.User, files []tfile.TGFileMessage, extraCaptions map[int64]string) []tfile.TGFileMessage {
	captions := make(map[int64]string)
	for _, file := range files {
		message := file.Message()
		if message == nil {
			continue
		}
		groupID, grouped := message.GetGroupedID()
		if !grouped || groupID == 0 {
			continue
		}
		if captions[groupID] == "" && strings.TrimSpace(message.GetMessage()) != "" {
			captions[groupID] = message.GetMessage()
		}
	}
	for groupID, caption := range extraCaptions {
		if groupID == 0 || captions[groupID] != "" || strings.TrimSpace(caption) == "" {
			continue
		}
		captions[groupID] = caption
	}
	if len(captions) == 0 {
		return files
	}
	// Track names already used in each group so a template without a unique
	// field cannot collapse several album items onto the same path.
	usedNames := make(map[int64]map[string]struct{})
	for _, file := range files {
		message := file.Message()
		if message == nil {
			continue
		}
		groupID, grouped := message.GetGroupedID()
		if !grouped || groupID == 0 {
			continue
		}
		if usedNames[groupID] == nil {
			usedNames[groupID] = make(map[string]struct{})
		}
		usedNames[groupID][file.Name()] = struct{}{}
	}

	result := make([]tfile.TGFileMessage, 0, len(files))
	for _, file := range files {
		message := file.Message()
		if message != nil {
			if groupID, grouped := message.GetGroupedID(); grouped && groupID != 0 {
				if caption := captions[groupID]; caption != "" && strings.TrimSpace(message.GetMessage()) == "" {
					file = applyAlbumCaption(ctx, user, file, caption, usedNames[groupID])
				}
			}
		}
		result = append(result, file)
	}
	return result
}

type captionOverride struct {
	tfile.TGFileMessage
	message *tg.Message
}

func (f *captionOverride) Message() *tg.Message {
	return f.message
}

func applyAlbumCaption(ctx context.Context, user *database.User, file tfile.TGFileMessage, caption string, used map[string]struct{}) tfile.TGFileMessage {
	message := file.Message()
	copied := *message
	copied.Message = caption
	if user != nil {
		if name := FilenameFor(ctx, user, &copied); name != "" {
			if _, exists := used[name]; !exists {
				used[name] = struct{}{}
				file.SetName(name)
			}
		}
	}
	return &captionOverride{TGFileMessage: file, message: &copied}
}

func BuildFilenameTemplateData(message *tg.Message) map[string]string {
	data := FilenameTemplateData{
		MsgID: func() string {
			id := message.GetID()
			if id == 0 {
				return ""
			}
			return fmt.Sprintf("%d", id)
		}(),
		MsgTags: func() string {
			tags := strutil.ExtractTagsFromText(message.GetMessage())
			if len(tags) == 0 {
				return ""
			}
			return strings.Join(tags, "_")
		}(),
		MsgGen: tgutil.GenFileNameFromMessage(*message),
		OrigName: func() string {
			f, err := tgutil.GetMediaFileName(message.Media)
			if err != nil {
				log.FromContext(context.Background()).Debugf("Failed to derive media filename: %v", err)
				return ""
			}
			if f == "" {
				return ""
			}
			return fsutil.SafeBaseName(f)
		}(),
		MsgDate: func() string {
			date := message.GetDate()
			if date == 0 {
				return ""
			}
			t := time.Unix(int64(date), 0)
			return t.Format("2006-01-02_15-04-05")
		}(),
		MsgRaw: message.GetMessage(),
		ChatID: func() string {
			// For channel posts use the channel itself, regardless of the
			// original forward source. Otherwise prefer the forward source.
			peer := message.GetPeerID()
			if !message.GetPost() {
				if fwdHeader, ok := message.GetFwdFrom(); ok {
					if fwdFrom, ok := fwdHeader.GetFromID(); ok {
						peer = fwdFrom
					}
				}
			}
			return intToStringOmitZero(tgutil.ChatIdFromPeer(peer))
		}(),
	}.ToMap()
	return data
}

func intToStringOmitZero(i int64) string {
	if i == 0 {
		return ""
	}
	return fmt.Sprintf("%d", i)
}
