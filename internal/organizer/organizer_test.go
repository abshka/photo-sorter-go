package organizer

import (
	"archive/zip"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"photo-sorter-go/internal/config"
	"photo-sorter-go/internal/extractor"
	"photo-sorter-go/internal/statistics"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func mustWriteFile(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func newTestOrganizer(t *testing.T, root string, configure func(*config.Config)) (*FileOrganizer, *config.Config, *statistics.Statistics) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.SourceDirectory = root
	cfg.Logging.Level = "debug"
	if configure != nil {
		configure(cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	log := testLogger()
	stats := statistics.NewStatistics()
	org := NewFileOrganizer(cfg, log, stats, extractor.NewEXIFExtractor(log))
	return org, cfg, stats
}

func TestDiscoverTopLevelOnly(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "a.jpg"), "a", time.Time{})
	mustWriteFile(t, filepath.Join(root, "sub", "b.jpg"), "b", time.Time{})

	org, _, _ := newTestOrganizer(t, root, func(c *config.Config) {
		c.Processing.TopLevelOnly = true
		c.Processing.SkipOrganized = false
	})
	files, err := org.discoverFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || filepath.Base(files[0].Path) != "a.jpg" {
		t.Fatalf("top_level_only discovery = %v, want only a.jpg", files)
	}

	org, _, _ = newTestOrganizer(t, root, func(c *config.Config) {
		c.Processing.TopLevelOnly = false
		c.Processing.SkipOrganized = false
	})
	files, err = org.discoverFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("full discovery found %d files, want 2", len(files))
	}
}

func TestOrganizeMovesLooseFileByModTimeAndIsIdempotent(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "a.jpg")
	mustWriteFile(t, src, "photo", time.Date(2024, 5, 6, 12, 0, 0, 0, time.Local))

	org, _, stats := newTestOrganizer(t, root, nil)
	if err := org.OrganizeFiles(); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(root, "2024", "05", "06", "a.jpg")
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("expected %s to exist: %v", dest, err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("source file still exists")
	}
	if stats.Count(statistics.FilesOrganized) != 1 || stats.Count(statistics.FilesMoved) != 1 {
		t.Fatalf("stats organized=%d moved=%d, want 1/1",
			stats.Count(statistics.FilesOrganized), stats.Count(statistics.FilesMoved))
	}
	if stats.Count(statistics.DateFromModTime) != 1 || stats.Count(statistics.DateFromEXIF) != 0 {
		t.Fatalf("date stats fromModTime=%d fromEXIF=%d, want 1/0",
			stats.Count(statistics.DateFromModTime), stats.Count(statistics.DateFromEXIF))
	}

	// Second run must find nothing to do.
	org2, _, stats2 := newTestOrganizer(t, root, nil)
	if err := org2.OrganizeFiles(); err != nil {
		t.Fatal(err)
	}
	if found := stats2.Count(statistics.FilesFound); found != 0 {
		t.Fatalf("second run found %d files, want 0", found)
	}
}

func TestConcurrentDuplicatesGetUniqueNames(t *testing.T) {
	root := t.TempDir()
	mtime := time.Date(2024, 5, 6, 12, 0, 0, 0, time.Local)
	mustWriteFile(t, filepath.Join(root, "d1", "same.jpg"), "one", mtime)
	mustWriteFile(t, filepath.Join(root, "d2", "same.jpg"), "two", mtime)

	org, _, stats := newTestOrganizer(t, root, func(c *config.Config) {
		c.Processing.DuplicateHandling = "rename"
	})
	if err := org.OrganizeFiles(); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(root, "2024", "05", "06")
	contents := map[string]bool{}
	for _, name := range []string{"same.jpg", "same_1.jpg"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("expected %s: %v", name, err)
		}
		contents[string(b)] = true
	}
	if !contents["one"] || !contents["two"] {
		t.Fatalf("unexpected contents: %v", contents)
	}
	if renamed := stats.Count(statistics.DuplicatesRenamed); renamed != 1 {
		t.Fatalf("DuplicatesRenamed = %d, want 1", renamed)
	}
	if _, err := os.Stat(filepath.Join(root, "d1", "same.jpg")); !os.IsNotExist(err) {
		t.Fatal("source d1/same.jpg still exists")
	}
	if _, err := os.Stat(filepath.Join(root, "d2", "same.jpg")); !os.IsNotExist(err) {
		t.Fatal("source d2/same.jpg still exists")
	}
}

func TestCopyFilePreservesModTime(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src.jpg")
	mtime := time.Date(2024, 5, 6, 12, 34, 56, 0, time.Local)
	mustWriteFile(t, src, "content", mtime)

	org, _, _ := newTestOrganizer(t, root, nil)
	dest := filepath.Join(root, "dest.jpg")
	if err := org.copyFile(src, dest); err != nil {
		t.Fatal(err)
	}

	srcInfo, _ := os.Stat(src)
	destInfo, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !destInfo.ModTime().Equal(srcInfo.ModTime()) {
		t.Fatalf("dest mtime = %v, want %v", destInfo.ModTime(), srcInfo.ModTime())
	}
	b, _ := os.ReadFile(dest)
	if string(b) != "content" {
		t.Fatalf("dest content = %q", b)
	}
}

func TestCopyFileAtomicOverwrite(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src.jpg")
	dst := filepath.Join(root, "dst.jpg")
	mustWriteFile(t, src, "new", time.Time{})
	mustWriteFile(t, dst, "old", time.Time{})

	org, _, _ := newTestOrganizer(t, root, nil)
	if err := org.copyFile(src, dst); err != nil {
		t.Fatalf("copyFile() error = %v", err)
	}
	b, _ := os.ReadFile(dst)
	if string(b) != "new" {
		t.Fatalf("dest content = %q, want new", b)
	}
	if _, err := os.Stat(dst + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temp file left behind")
	}

	// A failed copy must leave the existing destination untouched.
	if err := org.copyFile(filepath.Join(root, "missing.jpg"), dst); err == nil {
		t.Fatal("expected error for missing source")
	}
	b, _ = os.ReadFile(dst)
	if string(b) != "new" {
		t.Fatalf("dest content after failed copy = %q, want new", b)
	}
}

func TestDryRunDoesNotModify(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "a.jpg")
	mustWriteFile(t, src, "photo", time.Date(2024, 5, 6, 12, 0, 0, 0, time.Local))

	org, _, stats := newTestOrganizer(t, root, func(c *config.Config) {
		c.Security.DryRun = true
	})
	if err := org.OrganizeFiles(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(src); err != nil {
		t.Fatalf("dry-run must not move source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "2024")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not create target directories")
	}
	if organized := stats.Count(statistics.FilesOrganized); organized != 1 {
		t.Fatalf("FilesOrganized = %d, want 1", organized)
	}
}

func TestDryRunDuplicateStatsMatchRealRun(t *testing.T) {
	mtime := time.Date(2024, 5, 6, 12, 0, 0, 0, time.Local)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "a.jpg"), "new", mtime)
	mustWriteFile(t, filepath.Join(root, "2024", "05", "06", "a.jpg"), "old", time.Time{})

	org, _, stats := newTestOrganizer(t, root, func(c *config.Config) {
		c.Security.DryRun = true
		c.Processing.DuplicateHandling = "rename"
	})
	if err := org.OrganizeFiles(); err != nil {
		t.Fatal(err)
	}
	if stats.Count(statistics.DuplicatesRenamed) != 1 || stats.Count(statistics.FilesOrganized) != 1 {
		t.Fatalf("dry-run duplicate stats: renamed=%d organized=%d, want 1/1",
			stats.Count(statistics.DuplicatesRenamed), stats.Count(statistics.FilesOrganized))
	}
}

func TestDryRunSameRunDuplicateRenamesSecond(t *testing.T) {
	root := t.TempDir()
	mtime := time.Date(2024, 5, 6, 12, 0, 0, 0, time.Local)
	mustWriteFile(t, filepath.Join(root, "d1", "same.jpg"), "one", mtime)
	mustWriteFile(t, filepath.Join(root, "d2", "same.jpg"), "two", mtime)

	org, _, stats := newTestOrganizer(t, root, func(c *config.Config) {
		c.Security.DryRun = true
		c.Processing.DuplicateHandling = "rename"
	})
	if err := org.OrganizeFiles(); err != nil {
		t.Fatal(err)
	}
	if stats.Count(statistics.DuplicatesFound) != 1 || stats.Count(statistics.DuplicatesRenamed) != 1 || stats.Count(statistics.FilesOrganized) != 2 {
		t.Fatalf("dry-run same-run duplicates: found=%d renamed=%d organized=%d, want 1/1/2",
			stats.Count(statistics.DuplicatesFound), stats.Count(statistics.DuplicatesRenamed), stats.Count(statistics.FilesOrganized))
	}
}

func TestArchiveFinishedMonths(t *testing.T) {
	root := t.TempDir()
	wantMod := time.Date(2023, 5, 6, 14, 30, 0, 0, time.Local)
	mustWriteFile(t, filepath.Join(root, "2023", "05", "06", "a.jpg"), "may-photo", wantMod)
	mustWriteFile(t, filepath.Join(root, "2023", "06", "07", "c.jpg"), "june-photo", time.Time{})

	now := time.Date(2023, 6, 15, 0, 0, 0, 0, time.UTC)
	n, err := archiveFinishedMonths(root, now, false, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("archived = %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(root, "2023", "05")); !os.IsNotExist(err) {
		t.Fatal("archived month folder still exists")
	}
	if _, err := os.Stat(filepath.Join(root, "2023", "06", "07", "c.jpg")); err != nil {
		t.Fatalf("current month must stay untouched: %v", err)
	}

	zr, err := zip.OpenReader(filepath.Join(root, "2023", "05.zip"))
	if err != nil {
		t.Fatalf("archive missing: %v", err)
	}
	defer zr.Close()
	if len(zr.File) != 1 || zr.File[0].Name != "06/a.jpg" {
		t.Fatalf("unexpected zip entries: %v", zr.File)
	}
	if zr.File[0].Modified.Year() != 2023 || zr.File[0].Modified.Month() != time.May || zr.File[0].Modified.Day() != 6 {
		t.Fatalf("zip entry mtime = %v, want 2023-05-06", zr.File[0].Modified)
	}
	rc, _ := zr.File[0].Open()
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "may-photo" {
		t.Fatalf("zip content = %q", b)
	}

	// Second run is a no-op.
	n, err = archiveFinishedMonths(root, now, false, testLogger())
	if err != nil || n != 0 {
		t.Fatalf("second archive run = (%d, %v), want (0, nil)", n, err)
	}
}

func TestArchiveDryRunDoesNotModify(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "2020", "01", "02", "a.jpg"), "photo", time.Time{})

	now := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	n, err := archiveFinishedMonths(root, now, true, testLogger())
	if err != nil || n != 1 {
		t.Fatalf("dry-run archive = (%d, %v), want (1, nil)", n, err)
	}
	if _, err := os.Stat(filepath.Join(root, "2020", "01", "02", "a.jpg")); err != nil {
		t.Fatalf("dry-run must keep source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "2020", "01.zip")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not create archive")
	}
}

func TestOrganizeArchivesFinishedMonthsWhenEnabled(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "a.jpg"), "photo", time.Date(2020, 1, 15, 12, 0, 0, 0, time.Local))

	org, _, _ := newTestOrganizer(t, root, func(c *config.Config) {
		c.Processing.ArchiveFinishedMonths = true
	})
	if err := org.OrganizeFiles(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(root, "2020", "01")); !os.IsNotExist(err) {
		t.Fatal("expected 2020/01 folder to be archived")
	}
	if _, err := os.Stat(filepath.Join(root, "2020", "01.zip")); err != nil {
		t.Fatalf("expected 2020/01.zip: %v", err)
	}
}

func TestSkipSelfWhenAlreadyAtTarget(t *testing.T) {
	root := t.TempDir()
	mtime := time.Date(2024, 5, 6, 12, 0, 0, 0, time.Local)
	inPlace := filepath.Join(root, "2024", "05", "06", "a.jpg")
	mustWriteFile(t, inPlace, "photo", mtime)

	org, _, stats := newTestOrganizer(t, root, func(c *config.Config) {
		c.Processing.SkipOrganized = false
		c.Processing.MoveFiles = false
	})
	if err := org.OrganizeFiles(); err != nil {
		t.Fatal(err)
	}
	if stats.Count(statistics.FilesSkipped) != 1 || stats.Count(statistics.FilesOrganized) != 0 {
		t.Fatalf("expected 1 skipped and 0 organized, got skipped=%d organized=%d",
			stats.Count(statistics.FilesSkipped), stats.Count(statistics.FilesOrganized))
	}
}

func TestCaseInsensitiveDuplicateRename(t *testing.T) {
	root := t.TempDir()
	mtime := time.Date(2024, 5, 6, 12, 0, 0, 0, time.Local)
	existing := filepath.Join(root, "2024", "05", "06", "photo.JPG")
	mustWriteFile(t, existing, "existing", time.Time{})
	mustWriteFile(t, filepath.Join(root, "photo.jpg"), "incoming", mtime)

	org, _, stats := newTestOrganizer(t, root, func(c *config.Config) {
		c.Processing.DuplicateHandling = "rename"
	})
	if err := org.OrganizeFiles(); err != nil {
		t.Fatal(err)
	}

	b, err := os.ReadFile(existing)
	if err != nil || string(b) != "existing" {
		t.Fatalf("existing file altered: content=%q err=%v", b, err)
	}
	if stats.Count(statistics.DuplicatesRenamed) != 1 {
		t.Fatalf("DuplicatesRenamed = %d, want 1", stats.Count(statistics.DuplicatesRenamed))
	}
}
