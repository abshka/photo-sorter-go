package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"photo-sorter-go/internal/config"
	"photo-sorter-go/internal/extractor"
	"photo-sorter-go/internal/logger"
	"photo-sorter-go/internal/organizer"
	"photo-sorter-go/internal/statistics"
)

var (
	version   = "dev"
	buildTime = "unknown"
)

var (
	cfgFile   string
	sourceDir string
	targetDir string
	dryRun    bool
	topLevel  bool
	verbose   bool
	quiet     bool
)

func newFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("photo-sorter", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&cfgFile, "config", cfgFile, "config file (default is ./config.yaml)")
	fs.BoolVar(&verbose, "verbose", verbose, "enable verbose logging")
	fs.BoolVar(&quiet, "quiet", quiet, "suppress non-error output")
	fs.StringVar(&sourceDir, "source", sourceDir, "source directory containing photos")
	fs.StringVar(&targetDir, "target", targetDir, "target directory for organized files (default: organize in place)")
	fs.BoolVar(&dryRun, "dry-run", dryRun, "simulate organization without making changes")
	fs.BoolVar(&topLevel, "top-level", topLevel, "only process files directly in the source directory (do not descend into subdirectories)")
	return fs
}

func visitedFlags(fs *flag.FlagSet) map[string]bool {
	set := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

func printHelp(w io.Writer) {
	fmt.Fprint(w, `PhotoSorter organizes photos into date-based folders using EXIF metadata
or file modification time as a fallback.

Usage:
  photo-sorter [flags] [source-directory]
  photo-sorter scan [flags] [directory]
  photo-sorter test-exif <file>
  photo-sorter help

Commands:
  scan       Scan directory and show what would be organized (dry-run)
  test-exif  Test EXIF date extraction for a single file
  help       Show this help

Flags:
  --config string   config file (default is ./config.yaml)
  --verbose         enable verbose logging
  --quiet           suppress non-error output
  --source string   source directory containing photos
  --target string   target directory for organized files (default: organize in place)
  --dry-run         simulate organization without making changes
  --top-level       only process files directly in the source directory
`)
}

// run dispatches the command line. Common flags may appear before or after a subcommand.
func run(args []string) error {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" || a == "help" {
			printHelp(os.Stdout)
			return nil
		}
	}

	rootFS := newFlagSet()
	if err := rootFS.Parse(args); err != nil {
		return err
	}
	set := visitedFlags(rootFS)
	rest := rootFS.Args()

	if len(rest) == 0 {
		return runOrganize(nil, set)
	}

	switch rest[0] {
	case "help":
		printHelp(os.Stdout)
		return nil
	case "scan":
		fs := newFlagSet()
		if err := fs.Parse(rest[1:]); err != nil {
			return err
		}
		for k := range visitedFlags(fs) {
			set[k] = true
		}
		scanArgs := fs.Args()
		if len(scanArgs) > 1 {
			return fmt.Errorf("scan accepts at most one directory argument")
		}
		return runScan(scanArgs, set)
	case "test-exif":
		fs := newFlagSet()
		if err := fs.Parse(rest[1:]); err != nil {
			return err
		}
		exifArgs := fs.Args()
		if len(exifArgs) != 1 {
			return fmt.Errorf("test-exif requires exactly one file argument")
		}
		return runTestExif(exifArgs[0])
	default:
		// Not a subcommand: treat positional arguments as a source directory.
		return runOrganize(rest, set)
	}
}

// runOrganize executes the main organization process.
func runOrganize(args []string, flags map[string]bool) error {
	cfg, err := loadConfig(args, flags["top-level"])
	if err != nil {
		return err
	}
	if flags["dry-run"] {
		cfg.Security.DryRun = dryRun
	}

	log, err := setupLogger(cfg)
	if err != nil {
		return fmt.Errorf("failed to setup logger: %w", err)
	}

	printStartupInfo(cfg, log)

	stats := statistics.NewStatistics()
	dateExtractor := extractor.NewEXIFExtractor(log)
	org := organizer.NewFileOrganizer(cfg, log, stats, dateExtractor)

	if err := org.OrganizeFiles(); err != nil {
		return fmt.Errorf("organization failed: %w", err)
	}

	if cfg.Security.DryRun {
		log.Info("dry-run completed, no files were moved or modified")
	} else {
		log.Info("organization completed successfully")
	}

	printSummary(stats)
	return nil
}

// runScan performs a dry-run scan of a directory.
func runScan(args []string, flags map[string]bool) error {
	cfg, err := loadConfig(args, flags["top-level"])
	if err != nil {
		return err
	}
	if len(args) > 0 {
		cfg.SourceDirectory = args[0]
		if err := cfg.Validate(); err != nil {
			return err
		}
	}
	cfg.Security.DryRun = true

	log, err := setupLogger(cfg)
	if err != nil {
		return fmt.Errorf("failed to setup logger: %w", err)
	}

	printStartupInfo(cfg, log)

	stats := statistics.NewStatistics()
	dateExtractor := extractor.NewEXIFExtractor(log)
	org := organizer.NewFileOrganizer(cfg, log, stats, dateExtractor)

	if err := org.OrganizeFiles(); err != nil {
		return fmt.Errorf("scan failed: %w", err)
	}

	printSummary(stats)
	return nil
}

// runTestExif tests EXIF date extraction for a single file.
func runTestExif(filePath string) error {
	if _, err := os.Stat(filePath); err != nil {
		return fmt.Errorf("file does not exist: %s", filePath)
	}

	fmt.Printf("Testing EXIF extraction for: %s\n", filePath)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dateExtractor := extractor.NewEXIFExtractor(log)

	extracted, err := dateExtractor.ExtractDate(filePath)
	if err != nil {
		fmt.Printf("Error extracting date: %v\n", err)
		return nil
	}

	fmt.Printf("Extracted date: %s\n", extracted.Date.Format("2006-01-02 15:04:05"))
	fmt.Printf("Date source: %s\n", extracted.Source)
	return nil
}

// loadConfig loads configuration, applies CLI overrides and validates the result.
// topLevelSet reports whether --top-level was explicitly passed, so it can also
// override a true value from the config file with false.
func loadConfig(args []string, topLevelSet bool) (*config.Config, error) {
	cfg, err := config.LoadConfig(cfgFile)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}

	if sourceDir != "" {
		cfg.SourceDirectory = sourceDir
	}
	if targetDir != "" {
		cfg.TargetDirectory = &targetDir
	}
	if topLevelSet {
		cfg.Processing.TopLevelOnly = topLevel
	}

	if cfg.SourceDirectory == "" && len(args) > 0 {
		cfg.SourceDirectory = args[0]
	}
	if cfg.SourceDirectory == "" {
		cfg.SourceDirectory = "."
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}

	return cfg, nil
}

// setupLogger creates the logger from configuration with CLI overrides.
func setupLogger(cfg *config.Config) (*slog.Logger, error) {
	level := cfg.Logging.Level
	if verbose {
		level = "debug"
	}
	if quiet {
		level = "error"
	}

	return logger.NewLogger(logger.LoggerConfig{
		Level:      strings.ToLower(level),
		FilePath:   cfg.Logging.FilePath,
		MaxSize:    cfg.Logging.MaxSize,
		MaxBackups: cfg.Logging.MaxBackups,
		MaxAge:     cfg.Logging.MaxAge,
		Compress:   cfg.Logging.Compress,
		Console:    true,
	})
}

func printStartupInfo(cfg *config.Config, log *slog.Logger) {
	log.Info("photo-sorter starting", "version", version, "built", buildTime)
	log.Info("source directory", "path", cfg.SourceDirectory)
	log.Info("target directory", "path", cfg.GetTargetDirectory())
	log.Info("date format", "format", cfg.DateFormat)
	log.Info("top-level only", "enabled", cfg.Processing.TopLevelOnly)
}

func printSummary(stats *statistics.Statistics) {
	fmt.Println()
	fmt.Println(stats.GetSummary())
	fmt.Println()
	fmt.Println(stats.GetFileTypeBreakdown())

	if errorsCount := stats.ErrorCount(); errorsCount > 0 {
		fmt.Println(stats.GetErrorSummary())
	}
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
