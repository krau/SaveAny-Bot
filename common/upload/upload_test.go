package upload

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/krau/SaveAny-Bot/config/storage"
	storenum "github.com/krau/SaveAny-Bot/pkg/enums/storage"
	"github.com/krau/SaveAny-Bot/pkg/storagetypes"
	"github.com/krau/SaveAny-Bot/storage/local"
)

func TestSaveRetriesAndRewinds(t *testing.T) {
	stor := &retryStorage{failures: 1}
	err := Save(context.Background(), strings.NewReader("payload"), 7, "file.txt", Options{
		Storage:    stor,
		Retries:    2,
		RetryDelay: time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if stor.attempts != 2 {
		t.Fatalf("attempts = %d, want 2", stor.attempts)
	}
	if string(stor.data) != "payload" {
		t.Fatalf("uploaded data = %q, want payload", stor.data)
	}
}

type retryStorage struct {
	attempts int
	failures int
	data     []byte
}

func (s *retryStorage) Init(context.Context, storage.StorageConfig) error { return nil }
func (s *retryStorage) Type() storenum.StorageType                        { return storenum.Local }
func (s *retryStorage) Name() string                                      { return "test" }
func (s *retryStorage) Exists(context.Context, string) (bool, error)      { return false, nil }

func (s *retryStorage) Save(_ context.Context, r io.Reader, _ string) error {
	s.attempts++
	if s.attempts <= s.failures {
		return errors.New("transient failure")
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.data = data
	return nil
}

func TestSaveFileWithPathAllowHardLink(t *testing.T) {
	base := t.TempDir()
	st := &local.Local{}
	if err := st.Init(context.Background(), &storage.LocalStorageConfig{
		Name: "local", Type: "local", Enable: true, BasePath: base,
	}); err != nil {
		t.Fatalf("Init: %v", err)
	}

	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "staged")
	if err := os.WriteFile(src, []byte("staged-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}

	var uploaded, total int64
	actual, err := SaveFileWithPath(context.Background(), src, "linked.bin", Options{
		Storage:       st,
		Retries:       1,
		AllowHardLink: true,
		OnProgress: func(u, tot int64) {
			uploaded, total = u, tot
		},
	})
	if err != nil {
		t.Fatalf("SaveFileWithPath(AllowHardLink=true): %v", err)
	}
	if actual != "linked.bin" {
		t.Fatalf("actual = %q, want linked.bin", actual)
	}
	if uploaded != srcInfo.Size() || total != srcInfo.Size() {
		t.Fatalf("progress = (%d, %d), want (%d, %d)", uploaded, total, srcInfo.Size(), srcInfo.Size())
	}
	dstInfo, err := os.Stat(filepath.Join(base, actual))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(srcInfo, dstInfo) {
		t.Fatal("expected AllowHardLink=true to share inode with source")
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("expected source to remain intact: %v", err)
	}

	// Default AllowHardLink=false copies bytes so user files are never linked.
	actualCopy, err := SaveFileWithPath(context.Background(), src, "copied.bin", Options{
		Storage: st,
		Retries: 1,
	})
	if err != nil {
		t.Fatalf("SaveFileWithPath(AllowHardLink=false): %v", err)
	}
	dstCopyInfo, err := os.Stat(filepath.Join(base, actualCopy))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(srcInfo, dstCopyInfo) {
		t.Fatal("expected AllowHardLink=false to copy into a new inode")
	}
}

func TestSaveFileWithPathFallsBackOnUnsupported(t *testing.T) {
	stor := &unsupportedLocalStorage{retryStorage: retryStorage{failures: 1}}
	src := filepath.Join(t.TempDir(), "payload")
	if err := os.WriteFile(src, []byte("fallback"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := SaveFileWithPath(context.Background(), src, "file.bin", Options{
		Storage:       stor,
		Retries:       2,
		RetryDelay:    time.Millisecond,
		AllowHardLink: true,
	})
	if err != nil {
		t.Fatalf("SaveFileWithPath fallback: %v", err)
	}
	if stor.localCalls != 1 {
		t.Fatalf("localCalls = %d, want 1", stor.localCalls)
	}
	if stor.attempts != 2 || string(stor.data) != "fallback" {
		t.Fatalf("attempts = %d, data = %q; want 2, fallback", stor.attempts, stor.data)
	}
}

type unsupportedLocalStorage struct {
	retryStorage
	localCalls int
}

func (s *unsupportedLocalStorage) SaveLocalFile(context.Context, string, string, storagetypes.LocalFileMode) (string, error) {
	s.localCalls++
	return "", storagetypes.ErrLocalFileUnsupported
}
