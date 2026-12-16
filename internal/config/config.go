package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// Config is the main configuration structure.
type Config struct {
	SourceDirectory     string            `mapstructure:"source_directory"`
	TargetDirectory     *string           `mapstructure:"target_directory"`
	DateFormat          string            `mapstructure:"date_format"`
	SupportedExtensions []string          `mapstructure:"supported_extensions"`
	Processing          ProcessingConfig  `mapstructure:"processing"`
	Performance         PerformanceConfig `mapstructure:"performance"`
	Security            SecurityConfig    `mapstructure:"security"`
	Logging             LoggingConfig     `mapstructure:"logging"`
}

// ProcessingConfig holds file processing settings.
type ProcessingConfig struct {
	MoveFiles             bool   `mapstructure:"move_files"`
	DuplicateHandling     string `mapstructure:"duplicate_handling"`
	SkipOrganized         bool   `mapstructure:"skip_organized"`
	TopLevelOnly          bool   `mapstructure:"top_level_only"`
	ArchiveFinishedMonths bool   `mapstructure:"archive_finished_months"`
	CreateBackups         bool   `mapstructure:"create_backups"`
}

// PerformanceConfig holds performance tuning settings.
type PerformanceConfig struct {
	BatchSize     int `mapstructure:"batch_size"`
	WorkerThreads int `mapstructure:"worker_threads"`
}

// SecurityConfig holds safety settings.
type SecurityConfig struct {
	DryRun         bool `mapstructure:"dry_run"`
	MaxFilesPerRun int  `mapstructure:"max_files_per_run"`
}

// LoggingConfig holds logging settings.
type LoggingConfig struct {
	Level      string `mapstructure:"level"`
	FilePath   string `mapstructure:"file_path"`
	MaxSize    int    `mapstructure:"max_size"`
	MaxBackups int    `mapstructure:"max_backups"`
	MaxAge     int    `mapstructure:"max_age"`
	Compress   bool   `mapstructure:"compress"`
}

// DefaultConfig returns a configuration with default values.
func DefaultConfig() *Config {
	return &Config{
		DateFormat: "2006/01/02",
		SupportedExtensions: []string{
			".jpg", ".jpeg", ".png", ".tiff", ".tif",
			".cr2", ".nef", ".arw", ".dng", ".raw",
		},
		Processing: ProcessingConfig{
			MoveFiles:             true,
			DuplicateHandling:     "rename",
			SkipOrganized:         true,
			TopLevelOnly:          false,
			ArchiveFinishedMonths: false,
			CreateBackups:         false,
		},
		Performance: PerformanceConfig{
			BatchSize:     100,
			WorkerThreads: 4,
		},
		Security: SecurityConfig{
			DryRun:         false,
			MaxFilesPerRun: 0,
		},
		Logging: LoggingConfig{
			Level:      "info",
			FilePath:   "photo-sorter.log",
			MaxSize:    10,
			MaxBackups: 3,
			MaxAge:     30,
			Compress:   true,
		},
	}
}

// LoadConfig loads configuration from file and environment variables.
// It does not validate the result: callers may override fields from CLI flags
// and call Validate afterwards.
func LoadConfig(configPath string) (*Config, error) {
	defaults := DefaultConfig()

	v := viper.New()
	v.SetConfigType("yaml")
	if configPath != "" {
		v.SetConfigFile(configPath)
	} else {
		v.SetConfigName("config")
		v.AddConfigPath(".")
		v.AddConfigPath("$HOME/.photo-sorter")
		v.AddConfigPath("/etc/photo-sorter")
	}

	// Defaults must live in viper (not only in the struct) so that bound
	// environment variables and config file values merge on top of them.
	v.SetDefault("source_directory", defaults.SourceDirectory)
	v.SetDefault("target_directory", "")
	v.SetDefault("date_format", defaults.DateFormat)
	v.SetDefault("supported_extensions", defaults.SupportedExtensions)
	v.SetDefault("processing.move_files", defaults.Processing.MoveFiles)
	v.SetDefault("processing.duplicate_handling", defaults.Processing.DuplicateHandling)
	v.SetDefault("processing.skip_organized", defaults.Processing.SkipOrganized)
	v.SetDefault("processing.top_level_only", defaults.Processing.TopLevelOnly)
	v.SetDefault("processing.archive_finished_months", defaults.Processing.ArchiveFinishedMonths)
	v.SetDefault("processing.create_backups", defaults.Processing.CreateBackups)
	v.SetDefault("performance.batch_size", defaults.Performance.BatchSize)
	v.SetDefault("performance.worker_threads", defaults.Performance.WorkerThreads)
	v.SetDefault("security.dry_run", defaults.Security.DryRun)
	v.SetDefault("security.max_files_per_run", defaults.Security.MaxFilesPerRun)
	v.SetDefault("logging.level", defaults.Logging.Level)
	v.SetDefault("logging.file_path", defaults.Logging.FilePath)
	v.SetDefault("logging.max_size", defaults.Logging.MaxSize)
	v.SetDefault("logging.max_backups", defaults.Logging.MaxBackups)
	v.SetDefault("logging.max_age", defaults.Logging.MaxAge)
	v.SetDefault("logging.compress", defaults.Logging.Compress)

	v.SetEnvPrefix("PHOTO_SORTER")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	for _, key := range []string{
		"source_directory", "target_directory", "date_format", "supported_extensions",
		"processing.move_files", "processing.duplicate_handling", "processing.skip_organized",
		"processing.top_level_only", "processing.archive_finished_months", "processing.create_backups",
		"performance.batch_size", "performance.worker_threads",
		"security.dry_run", "security.max_files_per_run",
		"logging.level", "logging.file_path", "logging.max_size", "logging.max_backups",
		"logging.max_age", "logging.compress",
	} {
		if err := v.BindEnv(key); err != nil {
			return nil, fmt.Errorf("error binding env %s: %w", key, err)
		}
	}

	if err := v.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
			return nil, fmt.Errorf("error reading config file: %w", err)
		}
	}

	config := &Config{}
	if err := v.Unmarshal(config); err != nil {
		return nil, fmt.Errorf("error unmarshaling config: %w", err)
	}

	return config, nil
}

// Validate checks the configuration for correctness and fills defaults.
func (c *Config) Validate() error {
	if c.SourceDirectory == "" {
		return fmt.Errorf("source_directory is required")
	}

	if !isValidPath(c.SourceDirectory) {
		return fmt.Errorf("source_directory does not exist or is not accessible: %s", c.SourceDirectory)
	}

	if c.TargetDirectory != nil && *c.TargetDirectory != "" {
		if !isValidPath(*c.TargetDirectory) {
			return fmt.Errorf("target_directory does not exist or is not accessible: %s", *c.TargetDirectory)
		}
	}

	if c.DateFormat == "" {
		c.DateFormat = "2006/01/02"
	}

	testTime := time.Date(2023, 12, 25, 15, 30, 45, 0, time.UTC)
	testFormatted := testTime.Format(c.DateFormat)
	if testFormatted == c.DateFormat {
		return fmt.Errorf("invalid date format: %s", c.DateFormat)
	}

	validStrategies := map[string]bool{
		"rename":    true,
		"skip":      true,
		"overwrite": true,
	}
	if !validStrategies[c.Processing.DuplicateHandling] {
		return fmt.Errorf("invalid duplicate_handling strategy: %s (valid: rename, skip, overwrite)",
			c.Processing.DuplicateHandling)
	}

	c.SupportedExtensions = normalizeExtensions(c.SupportedExtensions)

	if c.Performance.BatchSize <= 0 {
		c.Performance.BatchSize = 100
	}
	if c.Performance.WorkerThreads <= 0 {
		c.Performance.WorkerThreads = 4
	}

	validLogLevels := map[string]bool{
		"debug": true,
		"info":  true,
		"warn":  true,
		"error": true,
	}
	if !validLogLevels[strings.ToLower(c.Logging.Level)] {
		return fmt.Errorf("invalid log level: %s (valid: debug, info, warn, error)", c.Logging.Level)
	}

	return nil
}

// GetTargetDirectory returns the target directory or the source directory if target is not set.
func (c *Config) GetTargetDirectory() string {
	if c.TargetDirectory != nil && *c.TargetDirectory != "" {
		return *c.TargetDirectory
	}
	return c.SourceDirectory
}

// IsImageExtension returns true if the extension is for an image file.
func (c *Config) IsImageExtension(ext string) bool {
	ext = strings.ToLower(ext)
	return slices.Contains(c.SupportedExtensions, ext)
}

// IsValidPath reports whether the given path exists and is a directory.
func isValidPath(path string) bool {
	if path == "" {
		return false
	}

	expandedPath := os.ExpandEnv(path)
	if strings.HasPrefix(expandedPath, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		expandedPath = filepath.Join(home, expandedPath[1:])
	}

	stat, err := os.Stat(expandedPath)
	return err == nil && stat.IsDir()
}

// normalizeExtensions returns a normalized slice of file extensions.
func normalizeExtensions(extensions []string) []string {
	normalized := make([]string, len(extensions))
	for i, ext := range extensions {
		ext = strings.ToLower(ext)
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		normalized[i] = ext
	}
	return normalized
}
