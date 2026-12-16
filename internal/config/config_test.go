package config

import (
	"os"
	"path/filepath"
	"testing"
)

func isolateConfigSearch(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func TestDefaultExtensionsHaveNoVideo(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.IsImageExtension(".mp4") {
		t.Fatal("default config must not include video extensions")
	}
	if !cfg.IsImageExtension(".jpg") || !cfg.IsImageExtension(".NEF") {
		t.Fatal("default config must include jpg and nef")
	}
}

func TestValidateRequiresExistingSource(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error when source_directory is empty")
	}

	cfg.SourceDirectory = filepath.Join(t.TempDir(), "missing")
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error when source_directory does not exist")
	}

	cfg.SourceDirectory = t.TempDir()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestLoadConfigDoesNotValidate(t *testing.T) {
	isolateConfigSearch(t)
	cfg, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if cfg.SourceDirectory != "" {
		t.Fatalf("SourceDirectory = %q, want empty", cfg.SourceDirectory)
	}
}

func TestLoadConfigFromEnvWithoutFile(t *testing.T) {
	isolateConfigSearch(t)
	src := t.TempDir()
	t.Setenv("PHOTO_SORTER_SOURCE_DIRECTORY", filepath.ToSlash(src))
	t.Setenv("PHOTO_SORTER_PROCESSING_TOP_LEVEL_ONLY", "true")
	t.Setenv("PHOTO_SORTER_LOGGING_FILE_PATH", "custom.log")
	t.Setenv("PHOTO_SORTER_SUPPORTED_EXTENSIONS", ".jpg, .nef")

	cfg, err := LoadConfig("")
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if cfg.SourceDirectory != filepath.ToSlash(src) {
		t.Fatalf("SourceDirectory = %q, want env value %q", cfg.SourceDirectory, filepath.ToSlash(src))
	}
	if !cfg.Processing.TopLevelOnly {
		t.Fatal("processing.top_level_only env not applied")
	}
	if cfg.Logging.FilePath != "custom.log" {
		t.Fatalf("logging.file_path = %q, want custom.log", cfg.Logging.FilePath)
	}
	if len(cfg.SupportedExtensions) != 2 || cfg.SupportedExtensions[0] != ".jpg" || cfg.SupportedExtensions[1] != ".nef" {
		t.Fatalf("supported_extensions = %v, want [.jpg .nef]", cfg.SupportedExtensions)
	}
	// Untouched defaults must survive when env is absent.
	if !cfg.Processing.MoveFiles || cfg.DateFormat != "2006/01/02" {
		t.Fatalf("defaults lost: %+v", cfg)
	}
}

func TestLoadConfigFromFile(t *testing.T) {
	isolateConfigSearch(t)
	src := t.TempDir()
	path := filepath.Join(t.TempDir(), "my.yaml")
	content := "source_directory: \"" + filepath.ToSlash(src) + "\"\n" +
		"processing:\n  top_level_only: true\n  archive_finished_months: true\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if cfg.SourceDirectory != filepath.ToSlash(src) {
		t.Fatalf("SourceDirectory = %q", cfg.SourceDirectory)
	}
	if !cfg.Processing.TopLevelOnly || !cfg.Processing.ArchiveFinishedMonths {
		t.Fatalf("processing flags not loaded: %+v", cfg.Processing)
	}
	// Omitted nested fields must keep their defaults.
	if !cfg.Processing.MoveFiles || !cfg.Processing.SkipOrganized {
		t.Fatalf("defaults lost on partial config: %+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestLoadConfigRejectsInvalidEnvValue(t *testing.T) {
	isolateConfigSearch(t)
	t.Setenv("PHOTO_SORTER_PROCESSING_TOP_LEVEL_ONLY", "maybe")
	if _, err := LoadConfig(""); err == nil {
		t.Fatal("expected error for invalid bool env value")
	}
	t.Setenv("PHOTO_SORTER_PROCESSING_TOP_LEVEL_ONLY", "false")
	t.Setenv("PHOTO_SORTER_SECURITY_MAX_FILES_PER_RUN", "many")
	if _, err := LoadConfig(""); err == nil {
		t.Fatal("expected error for invalid int env value")
	}
}

func TestValidateRejectsBadValues(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SourceDirectory = t.TempDir()

	cfg.DateFormat = "no-date-directives"
	if err := cfg.Validate(); err == nil {
		t.Error("expected invalid date format error")
	}
	cfg.DateFormat = "2006/01/02"

	cfg.Processing.DuplicateHandling = "explode"
	if err := cfg.Validate(); err == nil {
		t.Error("expected invalid duplicate_handling error")
	}
	cfg.Processing.DuplicateHandling = "rename"

	cfg.Logging.Level = "loud"
	if err := cfg.Validate(); err == nil {
		t.Error("expected invalid log level error")
	}
}

func TestValidateExpandsTildeAndEnv(t *testing.T) {
	home := t.TempDir()
	sub := filepath.Join(home, "pics")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MY_PHOTOS_DIR", sub)

	cfg := DefaultConfig()
	cfg.SourceDirectory = filepath.Join("~", "pics")
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate(~) error = %v", err)
	}
	if cfg.SourceDirectory != sub {
		t.Fatalf("SourceDirectory = %q, want %q", cfg.SourceDirectory, sub)
	}

	cfg.SourceDirectory = "$MY_PHOTOS_DIR"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate($VAR) error = %v", err)
	}
	if cfg.SourceDirectory != sub {
		t.Fatalf("SourceDirectory = %q, want %q", cfg.SourceDirectory, sub)
	}
}
