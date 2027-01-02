package storage_test

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	storcfg "github.com/krau/SaveAny-Bot/config/storage"
	"github.com/krau/SaveAny-Bot/pkg/enums/ctxkey"
	"github.com/krau/SaveAny-Bot/pkg/storagetypes"
	"github.com/krau/SaveAny-Bot/storage"
	"golang.org/x/net/webdav"
)

func TestWriteMetadataSidecarWithMediaContentLength(t *testing.T) {
	fs := webdav.NewMemFS()
	server := httptest.NewServer(&webdav.Handler{Prefix: "/dav", FileSystem: fs, LockSystem: webdav.NewMemLS()})
	t.Cleanup(server.Close)
	st, err := storage.NewStorage(t.Context(), &storcfg.WebdavStorageConfig{
		URL:      server.URL + "/dav",
		BasePath: "/media",
		Username: "user",
		Password: "pass",
	})
	if err != nil {
		t.Fatal(err)
	}

	const data = `{"caption":"photo"}`
	ctx := context.WithValue(t.Context(), ctxkey.ContentLength, int64(8192))
	if err := storage.WriteMetadataSidecar(ctx, st, "album/photo.jpg", []byte(data)); err != nil {
		t.Fatal(err)
	}
	f, err := fs.OpenFile(t.Context(), "/media/album/photo.jpg.meta.json", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := io.ReadAll(f)
	if err != nil || string(got) != data {
		t.Fatalf("sidecar contents = %q, %v; want %q, nil", got, err, data)
	}
}

func TestSaveLocalFileZeroCopyAndFallback(t *testing.T) {
	baseDir := t.TempDir()
	st, err := storage.NewStorage(t.Context(), &storcfg.LocalStorageConfig{
		Name:     "local-test",
		Type:     "local",
		Enable:   true,
		BasePath: baseDir,
	})
	if err != nil {
		t.Fatal(err)
	}

	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "payload.bin")
	if err := os.WriteFile(src, []byte("hello-zero-copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}

	var gotUploaded, gotTotal int64
	actual, err := storage.SaveLocalFile(t.Context(), st, src, "nested/payload.bin", storagetypes.LocalFileMove, func(u, tot int64) {
		gotUploaded, gotTotal = u, tot
	})
	if err != nil {
		t.Fatalf("SaveLocalFile: %v", err)
	}
	if actual != filepath.Join("nested", "payload.bin") {
		t.Fatalf("actual = %q", actual)
	}
	if gotUploaded != srcInfo.Size() || gotTotal != srcInfo.Size() {
		t.Fatalf("progress = (%d, %d), want (%d, %d)", gotUploaded, gotTotal, srcInfo.Size(), srcInfo.Size())
	}
	dstInfo, err := os.Stat(filepath.Join(baseDir, actual))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(srcInfo, dstInfo) {
		t.Fatal("expected same-FS SaveLocalFile to share inode")
	}

	// Symlink source triggers fallback to streaming copy and creates a regular file.
	sym := filepath.Join(srcDir, "link.bin")
	if err := os.Symlink(src, sym); err != nil {
		t.Skipf("create symlink: %v", err)
	}
	gotUploaded, gotTotal = 0, 0
	actualSym, err := storage.SaveLocalFile(t.Context(), st, sym, "nested/from-link.bin", storagetypes.LocalFileMove, func(u, tot int64) {
		gotUploaded, gotTotal = u, tot
	})
	if err != nil {
		t.Fatalf("SaveLocalFile symlink fallback: %v", err)
	}
	dstSymPath := filepath.Join(baseDir, actualSym)
	dstSymInfo, err := os.Lstat(dstSymPath)
	if err != nil {
		t.Fatal(err)
	}
	if !dstSymInfo.Mode().IsRegular() {
		t.Fatalf("destination mode = %v, want regular file", dstSymInfo.Mode())
	}
	if os.SameFile(srcInfo, dstSymInfo) {
		t.Fatal("expected symlink fallback to copy bytes into a distinct file")
	}
	if gotUploaded != srcInfo.Size() || gotTotal != srcInfo.Size() {
		t.Fatalf("fallback progress = (%d, %d), want (%d, %d)", gotUploaded, gotTotal, srcInfo.Size(), srcInfo.Size())
	}
}
