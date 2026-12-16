package main

import (
	"os"
	"path/filepath"
	"testing"
)

func resetFlags(t *testing.T) {
	t.Helper()
	cfgFile, sourceDir, targetDir = "", "", ""
	dryRun, topLevel, verbose, quiet = false, false, false, false
}

func isolate(t *testing.T) {
	t.Helper()
	resetFlags(t)
	t.Cleanup(func() { resetFlags(t) })
	oldWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWd) })
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func TestLoadConfigWithSourceFlagAndNoConfigFile(t *testing.T) {
	isolate(t)
	src := t.TempDir()
	sourceDir = src
	topLevel = true

	cfg, err := loadConfig(nil, true)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.SourceDirectory != src {
		t.Fatalf("SourceDirectory = %q, want %q", cfg.SourceDirectory, src)
	}
	if !cfg.Processing.TopLevelOnly {
		t.Fatal("topLevel flag not applied")
	}

	// Explicit --top-level=false must override top_level_only: true from config.
	topLevel = false
	cfg, err = loadConfig(nil, true)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.Processing.TopLevelOnly {
		t.Fatal("--top-level=false did not override config value")
	}
}

func TestLoadConfigUsesConfigFlag(t *testing.T) {
	isolate(t)
	srcA, srcB := t.TempDir(), t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "custom.yaml")
	content := "source_directory: \"" + filepath.ToSlash(srcA) + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	cfgFile = cfgPath
	topLevel = true

	cfg, err := loadConfig(nil, true)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.SourceDirectory != filepath.ToSlash(srcA) {
		t.Fatalf("SourceDirectory = %q, want %q", cfg.SourceDirectory, filepath.ToSlash(srcA))
	}
	if !cfg.Processing.TopLevelOnly {
		t.Fatal("topLevel flag not applied over config file")
	}

	// --source overrides the file.
	sourceDir = srcB
	cfg, err = loadConfig(nil, true)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.SourceDirectory != srcB {
		t.Fatalf("SourceDirectory = %q, want %q", cfg.SourceDirectory, srcB)
	}
}

func TestLoadConfigDefaultsToCurrentDir(t *testing.T) {
	isolate(t)
	cfg, err := loadConfig(nil, false)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.SourceDirectory != "." {
		t.Fatalf("SourceDirectory = %q, want .", cfg.SourceDirectory)
	}
}

func TestLoadConfigRejectsMissingSource(t *testing.T) {
	isolate(t)
	sourceDir = filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := loadConfig(nil, false); err == nil {
		t.Fatal("expected error for missing source directory")
	}
}
