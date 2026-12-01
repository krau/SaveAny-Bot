package app

import (
	"context"
	"encoding/json"

	"github.com/charmbracelet/log"
	"github.com/krau/SaveAny-Bot/client/bot"
	"github.com/krau/SaveAny-Bot/client/user"
	"github.com/krau/SaveAny-Bot/common/tdler"
	"github.com/krau/SaveAny-Bot/core"
	"github.com/krau/SaveAny-Bot/database"
	"github.com/krau/SaveAny-Bot/pkg/taskspec"
	"github.com/krau/mygotg/ext"
)

type cachePathReporter interface {
	CachePaths() []string
}

var activeTelegramClients = func() []*ext.Context {
	return []*ext.Context{bot.ExtContext(), user.GetCtx()}
}

func cleanupTGFilesArtifacts(ctx context.Context, record *database.TaskRecord, task core.Executable) {
	paths := tgfileCachePaths(ctx, record, task)
	if len(paths) == 0 {
		return
	}
	clients := activeTelegramClients()
	for _, cachePath := range paths {
		tdler.CleanupCache(ctx, cachePath, clients...)
	}
}

func tgfileCachePaths(ctx context.Context, record *database.TaskRecord, task core.Executable) []string {
	if source, ok := task.(cachePathReporter); ok {
		if paths := source.CachePaths(); len(paths) > 0 {
			return paths
		}
	}
	if record == nil || record.Params == "" {
		return nil
	}
	var spec taskspec.TGFile
	if err := json.Unmarshal([]byte(record.Params), &spec); err != nil {
		log.FromContext(ctx).Warnf("Failed to decode tgfiles parameters for task %s: %v", record.TaskID, err)
		return nil
	}
	paths := make([]string, 0, len(spec.Items))
	for _, item := range spec.Items {
		itemID := item.ID
		if itemID == "" && len(spec.Items) == 1 {
			itemID = record.TaskID
		}
		if itemID == "" {
			continue
		}
		cachePath, err := tdler.CachePath(itemID, item.Name)
		if err != nil {
			log.FromContext(ctx).Warnf("Failed to resolve cache path for task %s: %v", record.TaskID, err)
			continue
		}
		paths = append(paths, cachePath)
	}
	return paths
}
