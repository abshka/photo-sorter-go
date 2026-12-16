package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the main configuration structure.
type Config struct {
	SourceDirectory     string            `yaml:"source_directory"`
	TargetDirectory     *string           `yaml:"target_directory"`
	DateFormat          string            `yaml:"date_format"`
	SupportedExtensions []string          `yaml:"supported_extensions"`
	Processing          ProcessingConfig  `yaml:"processing"`
	Performance         PerformanceConfig `yaml:"performance"`
	Security            SecurityConfig    `yaml:"security"`
	Logging             LoggingConfig     `yaml:"logging"`
}

// ProcessingConfig holds file processing settings.
type ProcessingConfig struct {
	MoveFiles             bool   `yaml:"move_files"`
	DuplicateHandling     string `yaml:"duplicate_handling"`
	SkipOrganized         bool   `yaml:"skip_organized"`
	TopLevelOnly          bool   `yaml:"top_level_only"`
	ArchiveFinishedMonths bool   `yaml:"archive_finished_months"`
	CreateBackups         bool   `yaml:"create_backups"`
}

// PerformanceConfig holds performance tuning settings.
type PerformanceConfig struct {
	BatchSize     int `yaml:"batch_size"`
	WorkerThreads int `yaml:"worker_threads"`
}

// SecurityConfig holds safety settings.
type SecurityConfig struct {
	DryRun         bool `yaml:"dry_run"`
	MaxFilesPerRun int  `yaml:"max_files_per_run"`
}

// LoggingConfig holds logging settings.
type LoggingConfig struct {
	Level      string `yaml:"level"`
	FilePath   string `yaml:"file_path"`
	MaxSize    int    `yaml:"max_size"`
	MaxBackups int    `yaml:"max_backups"`
	MaxAge     int    `yaml:"max_age"`
	Compress   bool   `yaml:"compress"`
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

// LoadConfig loads configuration from defaults, an optional YAML file and
// PHOTO_SORTER_* environment variables (in that order of precedence).
// It does not validate the result: callers may override fields from CLI flags
// and call Validate afterwards.
func LoadConfig(configPath string) (*Config, error) {
	cfg := DefaultConfig()

	data, err := readConfigFile(configPath)
	if err != nil {
		return nil, err
	}
	if data != nil {
		// yaml.Unmarshal merges into cfg, keeping defaults for omitted fields.
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("error parsing config file: %w", err)
		}
	}

	if err := applyEnvOverrides(cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

// readConfigFile returns the contents of the config file, or nil if no file was found.
func readConfigFile(configPath string) ([]byte, error) {
	var candidates []string
	if configPath != "" {
		candidates = []string{configPath}
	} else {
		candidates = []string{"config.yaml"}
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, filepath.Join(home, ".photo-sorter", "config.yaml"))
		}
		candidates = append(candidates, filepath.Join("/etc", "photo-sorter", "config.yaml"))
	}

	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err == nil {
			return data, nil
		}
		if configPath != "" || !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("error reading config file %s: %w", path, err)
		}
	}
	return nil, nil
}

func applyEnvOverrides(c *Config) error {
	envString("PHOTO_SORTER_SOURCE_DIRECTORY", &c.SourceDirectory)
	if v, ok := os.LookupEnv("PHOTO_SORTER_TARGET_DIRECTORY"); ok {
		c.TargetDirectory = &v
	}
	envString("PHOTO_SORTER_DATE_FORMAT", &c.DateFormat)
	if v, ok := os.LookupEnv("PHOTO_SORTER_SUPPORTED_EXTENSIONS"); ok {
		var exts []string
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				exts = append(exts, part)
			}
		}
		c.SupportedExtensions = exts
	}

	boolVars := []struct {
		name   string
		target *bool
	}{
		{"PHOTO_SORTER_PROCESSING_MOVE_FILES", &c.Processing.MoveFiles},
		{"PHOTO_SORTER_PROCESSING_SKIP_ORGANIZED", &c.Processing.SkipOrganized},
		{"PHOTO_SORTER_PROCESSING_TOP_LEVEL_ONLY", &c.Processing.TopLevelOnly},
		{"PHOTO_SORTER_PROCESSING_ARCHIVE_FINISHED_MONTHS", &c.Processing.ArchiveFinishedMonths},
		{"PHOTO_SORTER_PROCESSING_CREATE_BACKUPS", &c.Processing.CreateBackups},
		{"PHOTO_SORTER_SECURITY_DRY_RUN", &c.Security.DryRun},
		{"PHOTO_SORTER_LOGGING_COMPRESS", &c.Logging.Compress},
	}
	for _, b := range boolVars {
		if err := envBool(b.name, b.target); err != nil {
			return err
		}
	}

	intVars := []struct {
		name   string
		target *int
	}{
		{"PHOTO_SORTER_PERFORMANCE_BATCH_SIZE", &c.Performance.BatchSize},
		{"PHOTO_SORTER_PERFORMANCE_WORKER_THREADS", &c.Performance.WorkerThreads},
		{"PHOTO_SORTER_SECURITY_MAX_FILES_PER_RUN", &c.Security.MaxFilesPerRun},
		{"PHOTO_SORTER_LOGGING_MAX_SIZE", &c.Logging.MaxSize},
		{"PHOTO_SORTER_LOGGING_MAX_BACKUPS", &c.Logging.MaxBackups},
		{"PHOTO_SORTER_LOGGING_MAX_AGE", &c.Logging.MaxAge},
	}
	for _, i := range intVars {
		if err := envInt(i.name, i.target); err != nil {
			return err
		}
	}

	envString("PHOTO_SORTER_PROCESSING_DUPLICATE_HANDLING", &c.Processing.DuplicateHandling)
	envString("PHOTO_SORTER_LOGGING_LEVEL", &c.Logging.Level)
	envString("PHOTO_SORTER_LOGGING_FILE_PATH", &c.Logging.FilePath)
	return nil
}

func envString(name string, target *string) {
	if v, ok := os.LookupEnv(name); ok {
		*target = v
	}
}

func envBool(name string, target *bool) error {
	v, ok := os.LookupEnv(name)
	if !ok {
		return nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fmt.Errorf("invalid %s=%q: %w", name, v, err)
	}
	*target = b
	return nil
}

func envInt(name string, target *int) error {
	v, ok := os.LookupEnv(name)
	if !ok {
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fmt.Errorf("invalid %s=%q: %w", name, v, err)
	}
	*target = n
	return nil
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
