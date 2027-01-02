package local

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	configstorage "github.com/krau/SaveAny-Bot/config/storage"
	"github.com/krau/SaveAny-Bot/pkg/enums/ctxkey"
	"github.com/krau/SaveAny-Bot/pkg/storagetypes"
)

func newTestLocal(t *testing.T) *Local {
	t.Helper()
	base := t.TempDir()
	l := &Local{}
	if err := l.Init(context.Background(), &configstorage.LocalStorageConfig{
		Name: "test", Type: "local", Enable: true,
		BasePath: base,
	}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return l
}

func TestLocalSaveDoesNotOverwrite(t *testing.T) {
	l := newTestLocal(t)
	ctx := context.Background()
	if err := l.Save(ctx, strings.NewReader("first"), "dir/file.txt"); err != nil {
		t.Fatalf("first Save: %v", err)
	}
	if err := l.Save(ctx, strings.NewReader("second"), "dir/file.txt"); err != nil {
		t.Fatalf("second Save: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(l.config.BasePath, "dir", "file_1.txt"))
	if err != nil {
		t.Fatalf("read renamed file: %v", err)
	}
	if string(got) != "second" {
		t.Fatalf("renamed file = %q, want second", got)
	}
}

func TestLocalSaveCancellationDoesNotPublish(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		t.Run(map[bool]string{false: "new file", true: "overwrite"}[overwrite], func(t *testing.T) {
			l := newTestLocal(t)
			parent := context.Background()
			const filename = "file.txt"
			if overwrite {
				if err := l.Save(parent, strings.NewReader("original"), filename); err != nil {
					t.Fatal(err)
				}
				parent = context.WithValue(parent, ctxkey.OverwriteExisting, true)
			}
			ctx, cancel := context.WithCancel(parent)
			defer cancel()
			reads := 0
			reader := readerFunc(func(p []byte) (int, error) {
				reads++
				cancel()
				if overwrite {
					// EOF in the same read bypasses the next context check in the copy.
					return copy(p, "replacement"), io.EOF
				}
				if reads > 1 {
					return 0, io.EOF
				}
				return copy(p, "partial"), nil
			})
			if _, err := l.SaveWithPath(ctx, reader, filename); !errors.Is(err, context.Canceled) {
				t.Fatalf("SaveWithPath error = %v, want context.Canceled", err)
			}
			entries, err := os.ReadDir(l.config.BasePath)
			if err != nil {
				t.Fatal(err)
			}
			if reads != 1 || len(entries) != map[bool]int{false: 0, true: 1}[overwrite] {
				t.Fatalf("reads = %d, destination entries = %v", reads, entries)
			}
			if overwrite {
				got, err := os.ReadFile(filepath.Join(l.config.BasePath, filename))
				if err != nil || string(got) != "original" {
					t.Fatalf("original = %q, %v", got, err)
				}
			}
		})
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestLocalSaveRecreatesRemovedRoot(t *testing.T) {
	l := newTestLocal(t)
	if err := os.RemoveAll(l.config.BasePath); err != nil {
		t.Fatalf("remove local storage root: %v", err)
	}

	if err := l.Save(context.Background(), strings.NewReader("x"), "file.txt"); err != nil {
		t.Fatalf("Save after root removal: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.config.BasePath, "file.txt")); err != nil {
		t.Fatalf("stat saved file: %v", err)
	}
}

func TestLocalRejectsTraversal(t *testing.T) {
	l := newTestLocal(t)
	err := l.Save(context.Background(), strings.NewReader("x"), "../escape.txt")
	if err == nil {
		t.Fatal("Save traversal returned no error")
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(l.config.BasePath), "escape.txt")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("traversal file was created or stat failed: %v", statErr)
	}
}

func TestLocalRejectsSymlinkedParentOutsideRoot(t *testing.T) {
	l := newTestLocal(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(l.config.BasePath, "linked")); err != nil {
		t.Skipf("create symlink: %v", err)
	}

	for _, overwrite := range []bool{false, true} {
		t.Run(map[bool]string{false: "new file", true: "overwrite"}[overwrite], func(t *testing.T) {
			target := filepath.Join(outside, "escape.txt")
			if overwrite {
				if err := os.WriteFile(target, []byte("original"), 0o644); err != nil {
					t.Fatalf("write existing outside file: %v", err)
				}
			}

			ctx := context.Background()
			if overwrite {
				ctx = context.WithValue(ctx, ctxkey.OverwriteExisting, true)
			}
			err := l.Save(ctx, strings.NewReader("x"), "linked/escape.txt")
			if err == nil {
				t.Fatal("Save through symlinked parent returned no error")
			}
			if overwrite {
				got, readErr := os.ReadFile(target)
				if readErr != nil {
					t.Fatalf("read existing outside file: %v", readErr)
				}
				if string(got) != "original" {
					t.Fatalf("outside file was overwritten: %q", got)
				}
			} else if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("file was created outside the local storage root: %v", statErr)
			}

			entries, readDirErr := os.ReadDir(outside)
			if readDirErr != nil {
				t.Fatalf("read outside directory: %v", readDirErr)
			}
			wantEntries := 0
			if overwrite {
				wantEntries = 1
			}
			if len(entries) != wantEntries {
				t.Fatalf("outside directory has %d entries, want %d", len(entries), wantEntries)
			}
		})
	}
}

func TestLocalAllowsSymlinkedParentInsideRoot(t *testing.T) {
	l := newTestLocal(t)
	inside := filepath.Join(l.config.BasePath, "inside")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatalf("create inside directory: %v", err)
	}
	if err := os.Symlink("inside", filepath.Join(l.config.BasePath, "linked")); err != nil {
		t.Skipf("create symlink: %v", err)
	}

	if err := l.Save(context.Background(), strings.NewReader("x"), "linked/file.txt"); err != nil {
		t.Fatalf("Save through symlinked parent inside root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(inside, "file.txt")); err != nil {
		t.Fatalf("stat saved file: %v", err)
	}
}

func TestLocalPublishFallsBackWhenHardLinksAreUnsupported(t *testing.T) {
	l := newTestLocal(t)
	root, err := l.openRoot(true)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer root.Close()

	const tempPath = ".file.txt.part-test"
	const storagePath = "file.txt"
	if err := os.WriteFile(filepath.Join(l.config.BasePath, tempPath), []byte("payload"), 0o600); err != nil {
		t.Fatalf("write temporary file: %v", err)
	}

	linkUnsupported := func(string, string) error {
		return errors.New("operation not permitted")
	}
	if err := l.publishNoReplace(root, tempPath, storagePath, linkUnsupported); err != nil {
		t.Fatalf("publishNoReplace: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(l.config.BasePath, storagePath))
	if err != nil {
		t.Fatalf("read published file: %v", err)
	}
	if string(got) != "payload" {
		t.Fatalf("published file = %q, want payload", got)
	}
	if _, err := os.Stat(filepath.Join(l.config.BasePath, tempPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary file still exists or stat failed: %v", err)
	}
}

func TestLocalPublishFallbackDoesNotOverwrite(t *testing.T) {
	l := newTestLocal(t)
	root, err := l.openRoot(true)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer root.Close()

	const tempPath = ".file.txt.part-test"
	const storagePath = "file.txt"
	if err := os.WriteFile(filepath.Join(l.config.BasePath, tempPath), []byte("replacement"), 0o600); err != nil {
		t.Fatalf("write temporary file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(l.config.BasePath, storagePath), []byte("original"), 0o600); err != nil {
		t.Fatalf("write existing file: %v", err)
	}

	linkUnsupported := func(string, string) error {
		return errors.New("operation not permitted")
	}
	err = l.publishNoReplace(root, tempPath, storagePath, linkUnsupported)
	if !errors.Is(err, storagetypes.ErrAlreadyExists) {
		t.Fatalf("publishNoReplace error = %v, want ErrAlreadyExists", err)
	}

	got, err := os.ReadFile(filepath.Join(l.config.BasePath, storagePath))
	if err != nil {
		t.Fatalf("read existing file: %v", err)
	}
	if string(got) != "original" {
		t.Fatalf("existing file = %q, want original", got)
	}
}

func TestLocalSaveLocalFileHardLinkSameFS(t *testing.T) {
	l := newTestLocal(t)
	ctx := context.Background()

	srcDir := t.TempDir()
	src1 := filepath.Join(srcDir, "cache1.bin")
	if err := os.WriteFile(src1, []byte("first-payload"), 0o600); err != nil {
		t.Fatalf("write src1: %v", err)
	}
	src1Info, err := os.Stat(src1)
	if err != nil {
		t.Fatalf("stat src1: %v", err)
	}

	gotPath, err := l.SaveLocalFile(ctx, src1, "dir/file.txt", storagetypes.LocalFileLink)
	if err != nil {
		t.Fatalf("SaveLocalFile: %v", err)
	}
	if gotPath != filepath.Join("dir", "file.txt") {
		t.Fatalf("path = %q, want %q", gotPath, filepath.Join("dir", "file.txt"))
	}
	dst1 := filepath.Join(l.config.BasePath, gotPath)
	dst1Info, err := os.Stat(dst1)
	if err != nil {
		t.Fatalf("stat dst1: %v", err)
	}
	if !os.SameFile(src1Info, dst1Info) {
		t.Fatal("expected dst1 to share inode with src1 (zero-copy hard link)")
	}
	if runtime.GOOS != "windows" && dst1Info.Mode().Perm() != 0o644 {
		t.Fatalf("dst1 mode = %o, want 0644", dst1Info.Mode().Perm())
	}
	// Source remains until caller removes it; removing source keeps destination intact.
	if err := os.Remove(src1); err != nil {
		t.Fatalf("remove src1: %v", err)
	}
	got, err := os.ReadFile(dst1)
	if err != nil || string(got) != "first-payload" {
		t.Fatalf("dst1 content = %q, %v; want first-payload", got, err)
	}

	// Second save without overwrite chooses a unique suffix.
	src2 := filepath.Join(srcDir, "cache2.bin")
	if err := os.WriteFile(src2, []byte("second-payload"), 0o644); err != nil {
		t.Fatalf("write src2: %v", err)
	}
	src2Info, err := os.Stat(src2)
	if err != nil {
		t.Fatalf("stat src2: %v", err)
	}
	gotPath2, err := l.SaveLocalFile(ctx, src2, "dir/file.txt", storagetypes.LocalFileMove)
	if err != nil {
		t.Fatalf("second SaveLocalFile: %v", err)
	}
	if gotPath2 != filepath.Join("dir", "file_1.txt") {
		t.Fatalf("second path = %q, want %q", gotPath2, filepath.Join("dir", "file_1.txt"))
	}
	dst2Info, err := os.Stat(filepath.Join(l.config.BasePath, gotPath2))
	if err != nil {
		t.Fatalf("stat dst2: %v", err)
	}
	if !os.SameFile(src2Info, dst2Info) {
		t.Fatal("expected dst2 to share inode with src2")
	}
}

func TestLocalSaveLocalFileOverwrite(t *testing.T) {
	l := newTestLocal(t)
	ctx := context.Background()
	if err := l.Save(ctx, strings.NewReader("original"), "file.txt"); err != nil {
		t.Fatalf("initial Save: %v", err)
	}

	src := filepath.Join(t.TempDir(), "replacement.bin")
	if err := os.WriteFile(src, []byte("replacement"), 0o600); err != nil {
		t.Fatalf("write src: %v", err)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat src: %v", err)
	}

	overwriteCtx := context.WithValue(ctx, ctxkey.OverwriteExisting, true)
	gotPath, err := l.SaveLocalFile(overwriteCtx, src, "file.txt", storagetypes.LocalFileLink)
	if err != nil {
		t.Fatalf("SaveLocalFile overwrite: %v", err)
	}
	if gotPath != "file.txt" {
		t.Fatalf("path = %q, want file.txt", gotPath)
	}
	dst := filepath.Join(l.config.BasePath, "file.txt")
	dstInfo, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("stat dst: %v", err)
	}
	if !os.SameFile(srcInfo, dstInfo) {
		t.Fatal("expected overwritten dst to share inode with src")
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "replacement" {
		t.Fatalf("dst = %q, %v; want replacement", got, err)
	}
}

func TestLocalSaveLocalFileRenameFallbackWhenHardLinksUnsupported(t *testing.T) {
	linkUnsupported := func(*dirHandle, string, string) error {
		return errors.New("operation not permitted")
	}
	ops := defaultLocalIngestOps()
	ops.link = linkUnsupported

	t.Run("LocalFileLink returns ErrLocalFileUnsupported", func(t *testing.T) {
		l := newTestLocal(t)
		src := filepath.Join(t.TempDir(), "staged.bin")
		if err := os.WriteFile(src, []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := l.saveLocalFile(context.Background(), src, "file.txt", storagetypes.LocalFileLink, ops)
		if !errors.Is(err, storagetypes.ErrLocalFileUnsupported) {
			t.Fatalf("err = %v, want ErrLocalFileUnsupported", err)
		}
		if _, statErr := os.Stat(src); statErr != nil {
			t.Fatalf("source file should remain intact: %v", statErr)
		}
	})

	for _, overwrite := range []bool{false, true} {
		t.Run(map[bool]string{false: "LocalFileMove new", true: "LocalFileMove overwrite"}[overwrite], func(t *testing.T) {
			l := newTestLocal(t)
			ctx := context.Background()
			if overwrite {
				if err := l.Save(ctx, strings.NewReader("old"), "sub/file.txt"); err != nil {
					t.Fatal(err)
				}
				ctx = context.WithValue(ctx, ctxkey.OverwriteExisting, true)
			}
			src := filepath.Join(t.TempDir(), "cache.bin")
			if err := os.WriteFile(src, []byte("moved-payload"), 0o600); err != nil {
				t.Fatal(err)
			}
			srcInfo, err := os.Stat(src)
			if err != nil {
				t.Fatal(err)
			}
			gotPath, err := l.saveLocalFile(ctx, src, "sub/file.txt", storagetypes.LocalFileMove, ops)
			if err != nil {
				t.Fatalf("saveLocalFile move fallback: %v", err)
			}
			if gotPath != filepath.Join("sub", "file.txt") {
				t.Fatalf("path = %q, want sub/file.txt", gotPath)
			}
			if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("source should have been moved away, stat err = %v", err)
			}
			dst := filepath.Join(l.config.BasePath, gotPath)
			dstInfo, err := os.Stat(dst)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(srcInfo, dstInfo) {
				t.Fatal("expected moved dst to keep original inode")
			}
			if runtime.GOOS != "windows" && dstInfo.Mode().Perm() != 0o644 {
				t.Fatalf("dst mode = %o, want 0644", dstInfo.Mode().Perm())
			}
			got, err := os.ReadFile(dst)
			if err != nil || string(got) != "moved-payload" {
				t.Fatalf("dst = %q, %v; want moved-payload", got, err)
			}
		})
	}
}

func TestLocalSaveLocalFileCrossDeviceSkipsRename(t *testing.T) {
	l := newTestLocal(t)
	src := filepath.Join(t.TempDir(), "cache.bin")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	renameCalled := false
	ops := localIngestOps{
		link: func(*dirHandle, string, string) error {
			return crossDeviceErr()
		},
		rename: func(*dirHandle, string, string) error {
			renameCalled = true
			return nil
		},
		renameNoReplace: func(*os.Root, *dirHandle, string, string, string) error {
			renameCalled = true
			return nil
		},
	}
	_, err := l.saveLocalFile(context.Background(), src, "file.txt", storagetypes.LocalFileMove, ops)
	if !errors.Is(err, storagetypes.ErrLocalFileUnsupported) {
		t.Fatalf("err = %v, want ErrLocalFileUnsupported", err)
	}
	if renameCalled {
		t.Fatal("rename should not be attempted after EXDEV")
	}
}

func TestLocalRenameNoReplaceDoesNotOverwrite(t *testing.T) {
	l := newTestLocal(t)
	root, err := l.openRoot(true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	dirFile, err := openDestDir(root, l.config.BasePath, ".")
	if err != nil {
		t.Fatal(err)
	}
	defer dirFile.Close()

	dst := filepath.Join(l.config.BasePath, "file.txt")
	if err := os.WriteFile(dst, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "incoming.bin")
	if err := os.WriteFile(src, []byte("replacement"), 0o644); err != nil {
		t.Fatal(err)
	}

	err = renameNoReplaceIntoDir(root, dirFile, src, "file.txt", "file.txt")
	if !errors.Is(err, storagetypes.ErrAlreadyExists) {
		t.Fatalf("err = %v, want ErrAlreadyExists", err)
	}
	gotDst, err := os.ReadFile(dst)
	if err != nil || string(gotDst) != "original" {
		t.Fatalf("dst = %q, %v; want original", gotDst, err)
	}
	gotSrc, err := os.ReadFile(src)
	if err != nil || string(gotSrc) != "replacement" {
		t.Fatalf("src = %q, %v; want replacement", gotSrc, err)
	}
}

func TestLocalSaveLocalFileCancellationDoesNotPublish(t *testing.T) {
	for _, tc := range []struct {
		name string
		ops  localIngestOps
	}{
		{name: "link", ops: defaultLocalIngestOps()},
		{name: "rename fallback", ops: localIngestOps{
			link:            func(*dirHandle, string, string) error { return errors.New("operation not permitted") },
			rename:          renameIntoDir,
			renameNoReplace: renameNoReplaceIntoDir,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newTestLocal(t)
			src := filepath.Join(t.TempDir(), "cache.bin")
			if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			// Cancel inside Publish guard just before publication runs.
			guarded := storagetypes.WithPublishGuard(ctx, func(fn func() error) error {
				cancel()
				return fn()
			})
			_, err := l.saveLocalFile(guarded, src, "file.txt", storagetypes.LocalFileMove, tc.ops)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
			entries, err := os.ReadDir(l.config.BasePath)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("destination entries = %v, want empty", entries)
			}
			if _, err := os.Stat(src); err != nil {
				t.Fatalf("source file lost on cancel: %v", err)
			}
		})
	}
}

func TestLocalSaveLocalFileSecurity(t *testing.T) {
	t.Run("rejects traversal", func(t *testing.T) {
		l := newTestLocal(t)
		src := filepath.Join(t.TempDir(), "cache.bin")
		if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := l.SaveLocalFile(context.Background(), src, "../escape.txt", storagetypes.LocalFileMove)
		if err == nil || errors.Is(err, storagetypes.ErrLocalFileUnsupported) {
			t.Fatalf("err = %v, want hard error", err)
		}
	})

	t.Run("rejects symlinked parent outside root", func(t *testing.T) {
		l := newTestLocal(t)
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(l.config.BasePath, "linked")); err != nil {
			t.Skipf("create symlink: %v", err)
		}
		src := filepath.Join(t.TempDir(), "cache.bin")
		if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := l.SaveLocalFile(context.Background(), src, "linked/escape.txt", storagetypes.LocalFileMove)
		if err == nil || errors.Is(err, storagetypes.ErrLocalFileUnsupported) {
			t.Fatalf("err = %v, want hard error", err)
		}
		if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
			t.Fatalf("outside dir = %v, %v; want empty", entries, err)
		}
	})

	t.Run("allows symlinked parent inside root", func(t *testing.T) {
		l := newTestLocal(t)
		inside := filepath.Join(l.config.BasePath, "inside")
		if err := os.Mkdir(inside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("inside", filepath.Join(l.config.BasePath, "linked")); err != nil {
			t.Skipf("create symlink: %v", err)
		}
		src := filepath.Join(t.TempDir(), "cache.bin")
		if err := os.WriteFile(src, []byte("inside-ok"), 0o644); err != nil {
			t.Fatal(err)
		}
		srcInfo, err := os.Stat(src)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.SaveLocalFile(context.Background(), src, "linked/file.txt", storagetypes.LocalFileMove); err != nil {
			t.Fatalf("SaveLocalFile: %v", err)
		}
		dstInfo, err := os.Stat(filepath.Join(inside, "file.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(srcInfo, dstInfo) {
			t.Fatal("expected zero-copy link inside symlinked subdir")
		}
	})

	t.Run("symlink source falls back to copy", func(t *testing.T) {
		l := newTestLocal(t)
		srcDir := t.TempDir()
		realFile := filepath.Join(srcDir, "real.txt")
		if err := os.WriteFile(realFile, []byte("real"), 0o644); err != nil {
			t.Fatal(err)
		}
		sym := filepath.Join(srcDir, "sym.txt")
		if err := os.Symlink(realFile, sym); err != nil {
			t.Skipf("create symlink: %v", err)
		}
		_, err := l.SaveLocalFile(context.Background(), sym, "file.txt", storagetypes.LocalFileMove)
		if !errors.Is(err, storagetypes.ErrLocalFileUnsupported) {
			t.Fatalf("err = %v, want ErrLocalFileUnsupported", err)
		}
	})

	t.Run("overwrite same inode falls back", func(t *testing.T) {
		l := newTestLocal(t)
		target := filepath.Join(l.config.BasePath, "same.txt")
		if err := os.WriteFile(target, []byte("same"), 0o644); err != nil {
			t.Fatal(err)
		}
		ctx := context.WithValue(context.Background(), ctxkey.OverwriteExisting, true)
		_, err := l.SaveLocalFile(ctx, target, "same.txt", storagetypes.LocalFileMove)
		if !errors.Is(err, storagetypes.ErrLocalFileUnsupported) {
			t.Fatalf("err = %v, want ErrLocalFileUnsupported", err)
		}
	})
}
