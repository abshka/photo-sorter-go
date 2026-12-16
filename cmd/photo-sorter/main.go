package main

import (
	"fmt"
	"os"
	"strings"

	"photo-sorter-go/internal/config"
	"photo-sorter-go/internal/extractor"
	"photo-sorter-go/internal/logger"
	"photo-sorter-go/internal/organizer"
	"photo-sorter-go/internal/statistics"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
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

// rootCmd is the base command when called without subcommands.
var rootCmd = &cobra.Command{
	Use:   "photo-sorter",
	Short: "Automatically organize photos by date",
	Long: `PhotoSorter is a tool that automatically organizes your photos
into a folder structure based on EXIF metadata or file modification time.

Features:
- Extracts dates from EXIF metadata (DateTimeOriginal, DateTimeDigitized, DateTime)
- Falls back to file modification time when EXIF data is missing
- Supports common image formats including JPEG, PNG, TIFF, and RAW formats
- Handles duplicate filenames with configurable strategies
- Dry-run mode to preview changes
- Optional archiving of finished months into zip files`,
	RunE: runOrganize,
}

// scanCmd scans and reports what would be done without making changes.
var scanCmd = &cobra.Command{
	Use:   "scan [directory]",
	Short: "Scan directory and show what would be organized (dry-run)",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runScan,
}

// testExifCmd tests EXIF date extraction for a single file.
var testExifCmd = &cobra.Command{
	Use:   "test-exif [file]",
	Short: "Test EXIF date extraction for a single file",
	Args:  cobra.ExactArgs(1),
	RunE:  runTestExif,
}

func init() {
	rootCmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file (default is ./config.yaml)")
	rootCmd.PersistentFlags().BoolVar(&verbose, "verbose", false, "enable verbose logging")
	rootCmd.PersistentFlags().BoolVar(&quiet, "quiet", false, "suppress non-error output")
	rootCmd.PersistentFlags().StringVar(&sourceDir, "source", "", "source directory containing photos")
	rootCmd.PersistentFlags().StringVar(&targetDir, "target", "", "target directory for organized files (default: organize in place)")
	rootCmd.PersistentFlags().BoolVar(&dryRun, "dry-run", false, "simulate organization without making changes")
	rootCmd.PersistentFlags().BoolVar(&topLevel, "top-level", false, "only process files directly in the source directory (do not descend into subdirectories)")

	rootCmd.AddCommand(scanCmd, testExifCmd)
}

// runOrganize executes the main organization process.
func runOrganize(cmd *cobra.Command, args []string) error {
	cfg, err := loadConfig(args, cmd.Flags().Changed("top-level"))
	if err != nil {
		return err
	}
	if cmd.Flags().Changed("dry-run") {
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
		log.Info("Dry-run completed - no files were moved or modified")
	} else {
		log.Info("Organization completed successfully")
	}

	printSummary(cfg, stats)
	return nil
}

// runScan performs a dry-run scan of a directory.
func runScan(cmd *cobra.Command, args []string) error {
	cfg, err := loadConfig(args, cmd.Flags().Changed("top-level"))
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

	printSummary(cfg, stats)
	return nil
}

// runTestExif tests EXIF date extraction for a single file.
func runTestExif(cmd *cobra.Command, args []string) error {
	filePath := args[0]

	if _, err := os.Stat(filePath); err != nil {
		return fmt.Errorf("file does not exist: %s", filePath)
	}

	fmt.Printf("Testing EXIF extraction for: %s\n", filePath)

	log := logrus.New()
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
func setupLogger(cfg *config.Config) (*logrus.Logger, error) {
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

func printStartupInfo(cfg *config.Config, log *logrus.Logger) {
	log.Infof("PhotoSorter v%s (built: %s)", version, buildTime)
	log.Infof("Source directory: %s", cfg.SourceDirectory)
	log.Infof("Target directory: %s", cfg.GetTargetDirectory())
	log.Infof("Date format: %s", cfg.DateFormat)
	log.Infof("Top-level only: %v", cfg.Processing.TopLevelOnly)
}

func printSummary(cfg *config.Config, stats *statistics.Statistics) {
	fmt.Println()
	fmt.Println(stats.GetSummary())
	fmt.Println()
	fmt.Println(stats.GetFileTypeBreakdown())

	if errorsCount := stats.GetFilesWithErrors(); errorsCount > 0 {
		fmt.Println(stats.GetErrorSummary())
	}
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
