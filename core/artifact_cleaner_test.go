package core

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/krau/SaveAny-Bot/database"
	"github.com/krau/SaveAny-Bot/pkg/enums/taskstatus"
	"github.com/krau/SaveAny-Bot/pkg/enums/tasktype"
	"github.com/krau/SaveAny-Bot/pkg/queue"
	"github.com/rs/xid"
)

type cleanerTestTask struct {
	id  string
	typ tasktype.TaskType
	run func(context.Context) error
}

func (t *cleanerTestTask) Type() tasktype.TaskType { return t.typ }
func (*cleanerTestTask) Title() string             { return "cleaner-test" }
func (t *cleanerTestTask) TaskID() string          { return t.id }
func (t *cleanerTestTask) Execute(ctx context.Context) error {
	return t.run(ctx)
}

func TestArtifactCleanerLifecycle(t *testing.T) {
	ctx := t.Context()
	database.Init(ctx, filepath.Join(t.TempDir(), "cleaner.db"))
	t.Cleanup(func() { _ = database.Close() })
	q := initQueue()

	var cleanCalls atomic.Int32
	var gotTask atomic.Bool
	RegisterArtifactCleaner(tasktype.TaskTypeTgfiles, func(cleanCtx context.Context, record *database.TaskRecord, task Executable) {
		if cleanCtx.Err() != nil {
			t.Errorf("cleaner received cancelled context: %v", cleanCtx.Err())
		}
		if record == nil || record.TaskID == "" {
			t.Errorf("cleaner received invalid record: %+v", record)
		}
		if task != nil {
			gotTask.Store(true)
		}
		cleanCalls.Add(1)
	})
	t.Cleanup(func() { RegisterArtifactCleaner(tasktype.TaskTypeTgfiles, nil) })

	t.Run("running cancellation invokes cleaner with task", func(t *testing.T) {
		cleanCalls.Store(0)
		gotTask.Store(false)
		id := xid.New().String()
		if err := database.CreateTaskRecord(ctx, &database.TaskRecord{
			TaskID: id, Type: tasktype.TaskTypeTgfiles.String(), Status: taskstatus.Queued.String(),
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			q.Done(id)
			_ = database.DeleteTaskRecord(ctx, id)
		})

		entered := make(chan struct{})
		finished := make(chan struct{})
		taskCtx, stop := context.WithCancel(t.Context())
		defer stop()
		task := &cleanerTestTask{
			id:  id,
			typ: tasktype.TaskTypeTgfiles,
			run: func(runCtx context.Context) error {
				close(entered)
				<-runCtx.Done()
				return runCtx.Err()
			},
		}
		if err := q.Add(queue.NewTask[Executable](taskCtx, id, id, task)); err != nil {
			t.Fatal(err)
		}
		qtask, err := q.Get()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			defer close(finished)
			runTask(ctx, qtask)
			q.Done(id)
		}()

		<-entered
		if err := CancelTask(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		<-finished

		if cleanCalls.Load() != 1 {
			t.Fatalf("cleaner calls = %d, want 1", cleanCalls.Load())
		}
		if !gotTask.Load() {
			t.Fatal("cleaner did not receive in-memory task")
		}
	})

	t.Run("shutdown interruption does not invoke cleaner", func(t *testing.T) {
		cleanCalls.Store(0)
		id := xid.New().String()
		if err := database.CreateTaskRecord(ctx, &database.TaskRecord{
			TaskID: id, Type: tasktype.TaskTypeTgfiles.String(), Status: taskstatus.Queued.String(),
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			q.Done(id)
			_ = database.DeleteTaskRecord(ctx, id)
		})

		entered := make(chan struct{})
		finished := make(chan struct{})
		taskCtx, stop := context.WithCancel(t.Context())
		task := &cleanerTestTask{
			id:  id,
			typ: tasktype.TaskTypeTgfiles,
			run: func(runCtx context.Context) error {
				close(entered)
				<-runCtx.Done()
				return runCtx.Err()
			},
		}
		if err := q.Add(queue.NewTask[Executable](taskCtx, id, id, task)); err != nil {
			t.Fatal(err)
		}
		qtask, err := q.Get()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			defer close(finished)
			runTask(ctx, qtask)
			q.Done(id)
		}()

		<-entered
		stop()
		<-finished

		if cleanCalls.Load() != 0 {
			t.Fatalf("cleaner calls on interruption = %d, want 0", cleanCalls.Load())
		}
	})

	t.Run("queued cancellation before rebuild invokes cleaner", func(t *testing.T) {
		cleanCalls.Store(0)
		gotTask.Store(false)
		id := xid.New().String()
		if err := database.CreateTaskRecord(ctx, &database.TaskRecord{
			TaskID: id, Type: tasktype.TaskTypeTgfiles.String(), Status: taskstatus.Queued.String(),
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.DeleteTaskRecord(ctx, id) })

		if err := CancelTask(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		if cleanCalls.Load() != 1 {
			t.Fatalf("cleaner calls = %d, want 1", cleanCalls.Load())
		}
		if gotTask.Load() {
			t.Fatal("cleaner unexpectedly received non-nil task")
		}
	})
}
