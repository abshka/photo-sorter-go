package organizer

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"photo-sorter-go/internal/config"
	"photo-sorter-go/internal/extractor"
	"photo-sorter-go/internal/statistics"

	"github.com/sirupsen/logrus"
)

// FileInfo represents a media file to be processed.
type FileInfo struct {
	Path      string
	Size      int64
	ModTime   time.Time
	Extension string
}

// FileOrganizer organizes media files by date.
type FileOrganizer struct {
	config    *config.Config
	logger    *logrus.Logger
	stats     *statistics.Statistics
	extractor extractor.DateExtractor
	workers   int
	// targetMu serializes target-path resolution and the subsequent move/copy so
	// parallel workers cannot pick the same duplicate name or overwrite each other.
	targetMu sync.Mutex
}

// NewFileOrganizer creates a new FileOrganizer.
func NewFileOrganizer(cfg *config.Config, logger *logrus.Logger, stats *statistics.Statistics, ex extractor.DateExtractor) *FileOrganizer {
	return &FileOrganizer{
		config:    cfg,
		logger:    logger,
		stats:     stats,
		extractor: ex,
		workers:   cfg.Performance.WorkerThreads,
	}
}

// OrganizeFiles discovers and organizes files according to the configuration.
func (fo *FileOrganizer) OrganizeFiles() error {
	fo.logger.Info("Starting file organization process")
	fo.stats.StartTime = time.Now()

	files, err := fo.discoverFiles()
	if err != nil {
		return fmt.Errorf("failed to discover files: %w", err)
	}

	if len(files) == 0 {
		fo.logger.Info("No media files found to organize")
	} else {
		fo.logger.Infof("Found %d media files to process", len(files))
		if fo.config.Security.DryRun {
			fo.logger.Info("Running in dry-run mode - no files will be moved or modified")
			if err := fo.dryRunProcess(files); err != nil {
				return err
			}
		} else if err := fo.processFiles(files); err != nil {
			return err
		}
	}

	if fo.config.Processing.ArchiveFinishedMonths {
		archived, err := archiveFinishedMonths(
			fo.config.GetTargetDirectory(),
			time.Now(),
			fo.config.Security.DryRun,
			fo.logger,
		)
		if err != nil {
			fo.logger.Warnf("Archiving finished months failed: %v", err)
		} else if archived > 0 && !fo.config.Security.DryRun {
			fo.logger.Infof("Archived %d finished month folder(s)", archived)
		}
	}

	fo.stats.Finalize()
	return nil
}

// discoverFiles walks the source directory and collects files to process.
func (fo *FileOrganizer) discoverFiles() ([]FileInfo, error) {
	var files []FileInfo

	cleanSource := filepath.Clean(fo.config.SourceDirectory)
	err := filepath.Walk(fo.config.SourceDirectory, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			fo.logger.Warnf("Error accessing path %s: %v", path, err)
			return nil
		}

		if info.IsDir() {
			if fo.config.Processing.TopLevelOnly && filepath.Clean(path) != cleanSource {
				fo.logger.Debugf("Skipping subdirectory (top_level_only): %s", path)
				return filepath.SkipDir
			}

			fo.stats.IncrementDirectoriesScanned()

			if fo.config.Processing.SkipOrganized && fo.isAlreadyOrganized(path) {
				fo.logger.Debugf("Skipping already organized directory: %s", path)
				return filepath.SkipDir
			}
			return nil
		}

		ext := strings.ToLower(filepath.Ext(path))
		if !fo.isSupportedFile(ext) {
			return nil
		}

		files = append(files, FileInfo{
			Path:      path,
			Size:      info.Size(),
			ModTime:   info.ModTime(),
			Extension: ext,
		})

		fo.stats.IncrementFilesFound()
		fo.stats.IncrementFileType(strings.ToUpper(strings.TrimPrefix(ext, ".")))

		if fo.config.Security.MaxFilesPerRun > 0 && len(files) >= fo.config.Security.MaxFilesPerRun {
			fo.logger.Warnf("Reached max files per run limit (%d)", fo.config.Security.MaxFilesPerRun)
			return filepath.SkipAll
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return files, nil
}

// isAlreadyOrganized checks whether the directory matches the configured date layout.
func (fo *FileOrganizer) isAlreadyOrganized(dirPath string) bool {
	base := filepath.Base(dirPath)
	if base == "." || base == string(filepath.Separator) {
		return false
	}

	// YYYY/MM/DD, YYYY/MM, YYYY-MM-DD, YYYY-MM, YYYY
	patterns := []string{"2006", "2006-01", "2006-01-02"}
	for _, p := range patterns {
		if _, err := time.Parse(p, base); err == nil {
			return true
		}
	}
	return false
}

// isSupportedFile checks if the file extension is supported.
func (fo *FileOrganizer) isSupportedFile(ext string) bool {
	return fo.config.IsImageExtension(ext)
}

// processFiles organizes files using a worker pool.
func (fo *FileOrganizer) processFiles(files []FileInfo) error {
	numWorkers := fo.workers
	if numWorkers > len(files) {
		numWorkers = len(files)
	}
	if numWorkers < 1 {
		numWorkers = 1
	}

	fileChan := make(chan FileInfo, len(files))
	var wg sync.WaitGroup

	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for file := range fileChan {
				fo.processFile(file)
			}
		}()
	}

	for _, file := range files {
		fileChan <- file
	}
	close(fileChan)
	wg.Wait()
	return nil
}

// processFile processes a single file.
func (fo *FileOrganizer) processFile(file FileInfo) {
	fo.logger.Debugf("Processing file: %s", file.Path)
	fo.stats.IncrementFilesProcessed()

	extracted, err := fo.extractDate(file)
	if err != nil {
		fo.logger.Warnf("Could not extract date for %s: %v", file.Path, err)
		fo.stats.IncrementFilesWithoutDates()
		fo.stats.AddError(file.Path, "date_extraction", err.Error())
		return
	}

	targetPath, err := fo.generateTargetPath(file, extracted.Date)
	if err != nil {
		fo.logger.Errorf("Error generating target path for %s: %v", file.Path, err)
		fo.stats.IncrementFilesWithErrors()
		fo.stats.AddError(file.Path, "target_path", err.Error())
		return
	}

	// Lock around duplicate resolution and the move/copy itself.
	fo.targetMu.Lock()
	defer fo.targetMu.Unlock()

	if fo.fileExistsAtTarget(file.Path, targetPath) {
		if err := fo.handleDuplicate(file, targetPath); err != nil {
			fo.logger.Errorf("Error handling duplicate %s: %v", file.Path, err)
			fo.stats.IncrementFilesWithErrors()
			fo.stats.AddError(file.Path, "duplicate_handling", err.Error())
		}
		return
	}

	targetDir := filepath.Dir(targetPath)
	if err := fo.createDirectory(targetDir); err != nil {
		fo.logger.Errorf("Error creating target directory %s: %v", targetDir, err)
		fo.stats.IncrementFilesWithErrors()
		fo.stats.AddError(file.Path, "create_directory", err.Error())
		return
	}

	if fo.config.Processing.MoveFiles {
		if err := fo.moveFile(file.Path, targetPath); err != nil {
			fo.logger.Errorf("Error moving file %s to %s: %v", file.Path, targetPath, err)
			fo.stats.IncrementFilesWithErrors()
			fo.stats.AddError(file.Path, "move", err.Error())
			return
		}
		fo.stats.IncrementFilesMoved()
	} else {
		if err := fo.copyFile(file.Path, targetPath); err != nil {
			fo.logger.Errorf("Error copying file %s to %s: %v", file.Path, targetPath, err)
			fo.stats.IncrementFilesWithErrors()
			fo.stats.AddError(file.Path, "copy", err.Error())
			return
		}
		fo.stats.IncrementFilesCopied()
	}

	fo.stats.IncrementFilesOrganized()
	fo.stats.AddBytesProcessed(file.Size)
	fo.logger.Infof("Organized file: %s -> %s", file.Path, targetPath)
}

// extractDate extracts the date and records which source it came from.
func (fo *FileOrganizer) extractDate(file FileInfo) (*extractor.ExtractedDate, error) {
	if !fo.extractor.SupportsFile(file.Path) {
		return nil, fmt.Errorf("file type not supported by extractor")
	}

	extracted, err := fo.extractor.ExtractDate(file.Path)
	if err != nil {
		fo.stats.IncrementDateExtractionErrors()
		return nil, err
	}

	if extracted.Source.IsEXIF() {
		fo.stats.IncrementDateFromEXIF()
	} else {
		fo.stats.IncrementDateFromModTime()
	}
	return extracted, nil
}

// generateTargetPath builds the destination path for a file based on its date.
func (fo *FileOrganizer) generateTargetPath(file FileInfo, date time.Time) (string, error) {
	dateDir := date.Format(fo.config.DateFormat)
	targetDir := filepath.Join(fo.config.GetTargetDirectory(), dateDir)
	fileName := filepath.Base(file.Path)
	return filepath.Join(targetDir, fileName), nil
}

// handleDuplicate resolves a name collision according to the configured strategy.
func (fo *FileOrganizer) handleDuplicate(file FileInfo, targetPath string) error {
	fo.stats.IncrementDuplicatesFound()

	switch fo.config.Processing.DuplicateHandling {
	case "skip":
		fo.logger.Infof("Skipping duplicate file: %s (already exists at %s)", file.Path, targetPath)
		fo.stats.IncrementDuplicatesSkipped()
		fo.stats.IncrementFilesSkipped()
		return nil

	case "rename":
		newTargetPath := fo.generateUniqueFilename(targetPath)
		fo.logger.Infof("Renaming duplicate file: %s -> %s", file.Path, newTargetPath)
		fo.stats.IncrementDuplicatesRenamed()

		if fo.config.Processing.MoveFiles {
			if err := fo.moveFile(file.Path, newTargetPath); err != nil {
				return err
			}
			fo.stats.IncrementFilesMoved()
		} else {
			if err := fo.copyFile(file.Path, newTargetPath); err != nil {
				return err
			}
			fo.stats.IncrementFilesCopied()
		}
		fo.stats.IncrementFilesOrganized()
		fo.stats.AddBytesProcessed(file.Size)
		return nil

	case "overwrite":
		fo.logger.Infof("Overwriting duplicate file: %s -> %s", file.Path, targetPath)
		fo.stats.IncrementDuplicatesReplaced()

		if fo.config.Processing.MoveFiles {
			if err := fo.moveFile(file.Path, targetPath); err != nil {
				return err
			}
			fo.stats.IncrementFilesMoved()
		} else {
			if err := fo.copyFile(file.Path, targetPath); err != nil {
				return err
			}
			fo.stats.IncrementFilesCopied()
		}
		fo.stats.IncrementFilesOrganized()
		fo.stats.AddBytesProcessed(file.Size)
		return nil

	default:
		return fmt.Errorf("unknown duplicate handling strategy: %s", fo.config.Processing.DuplicateHandling)
	}
}

// generateUniqueFilename appends _1, _2, ... until a free name is found.
// Callers must hold targetMu.
func (fo *FileOrganizer) generateUniqueFilename(targetPath string) string {
	if !fo.fileExists(targetPath) {
		return targetPath
	}

	dir := filepath.Dir(targetPath)
	base := filepath.Base(targetPath)
	ext := filepath.Ext(base)
	nameWithoutExt := strings.TrimSuffix(base, ext)

	counter := 1
	for {
		newName := fmt.Sprintf("%s_%d%s", nameWithoutExt, counter, ext)
		newPath := filepath.Join(dir, newName)
		if !fo.fileExists(newPath) {
			return newPath
		}
		counter++
	}
}

// fileExistsAtTarget reports whether the target path is occupied by another file.
func (fo *FileOrganizer) fileExistsAtTarget(sourcePath, targetPath string) bool {
	if sourcePath == targetPath {
		return false
	}
	return fo.fileExists(targetPath)
}

// fileExists checks if a file or directory exists at the given path.
func (fo *FileOrganizer) fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// createDirectory creates a directory and all necessary parents.
func (fo *FileOrganizer) createDirectory(dir string) error {
	info, err := os.Stat(dir)
	if err == nil {
		if info.IsDir() {
			return nil
		}
		return fmt.Errorf("path exists and is not a directory: %s", dir)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	fo.stats.IncrementDirectoriesCreated()
	return nil
}

// moveFile moves a file, falling back to copy+remove when rename is not possible
// (for example across volumes/drives).
func (fo *FileOrganizer) moveFile(sourcePath, destPath string) error {
	if fo.config.Processing.CreateBackups {
		if err := fo.createBackup(sourcePath); err != nil {
			fo.logger.Warnf("Could not create backup for %s: %v", sourcePath, err)
		}
	}

	if err := os.Rename(sourcePath, destPath); err == nil {
		return nil
	}

	if err := fo.copyFile(sourcePath, destPath); err != nil {
		return err
	}
	if err := os.Remove(sourcePath); err != nil {
		return fmt.Errorf("copied to %s but failed to remove source: %w", destPath, err)
	}
	return nil
}

// copyFile copies a file atomically (via a temp file + rename) and preserves its
// modification time. An existing destination is never truncated before the copy succeeds.
func (fo *FileOrganizer) copyFile(sourcePath, destPath string) error {
	sourceInfo, err := os.Stat(sourcePath)
	if err != nil {
		return err
	}

	sourceFile, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer sourceFile.Close()

	tmpPath := destPath + ".tmp"
	destFile, err := os.Create(tmpPath)
	if err != nil {
		return err
	}

	cleanup := func() {
		_ = destFile.Close()
		_ = os.Remove(tmpPath)
	}

	if _, err := io.Copy(destFile, sourceFile); err != nil {
		cleanup()
		return err
	}
	if err := destFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chtimes(tmpPath, sourceInfo.ModTime(), sourceInfo.ModTime()); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, sourceInfo.Mode()); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// createBackup copies the file to "sourcePath.backup" before it is moved.
func (fo *FileOrganizer) createBackup(filePath string) error {
	backupPath := filePath + ".backup"
	if fo.fileExists(backupPath) {
		return errors.New("backup already exists: " + backupPath)
	}
	return fo.copyFile(filePath, backupPath)
}

// dryRunProcess simulates organizing files without changing the filesystem.
func (fo *FileOrganizer) dryRunProcess(files []FileInfo) error {
	numWorkers := fo.workers
	if numWorkers > len(files) {
		numWorkers = len(files)
	}
	if numWorkers < 1 {
		numWorkers = 1
	}

	fileChan := make(chan FileInfo, len(files))
	var wg sync.WaitGroup

	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for file := range fileChan {
				fo.processDryRunFile(file)
			}
		}()
	}

	for _, file := range files {
		fileChan <- file
	}
	close(fileChan)
	wg.Wait()
	return nil
}

// processDryRunFile logs what would happen to a single file without doing it.
func (fo *FileOrganizer) processDryRunFile(file FileInfo) {
	fo.stats.IncrementFilesProcessed()

	extracted, err := fo.extractDate(file)
	if err != nil {
		fo.logger.Warnf("DRY-RUN: Could not extract date for %s: %v", file.Path, err)
		fo.stats.IncrementFilesWithoutDates()
		fo.stats.AddError(file.Path, "date_extraction", err.Error())
		return
	}

	targetPath, err := fo.generateTargetPath(file, extracted.Date)
	if err != nil {
		fo.logger.Errorf("DRY-RUN: Error generating target path for %s: %v", file.Path, err)
		fo.stats.IncrementFilesWithErrors()
		fo.stats.AddError(file.Path, "target_path", err.Error())
		return
	}

	dateNote := ""
	if !extracted.Source.IsEXIF() {
		dateNote = " (no EXIF date, using file modification time)"
	}
	action := "move"
	if !fo.config.Processing.MoveFiles {
		action = "copy"
	}

	fo.targetMu.Lock()
	defer fo.targetMu.Unlock()

	if fo.fileExistsAtTarget(file.Path, targetPath) {
		fo.stats.IncrementDuplicatesFound()
		switch fo.config.Processing.DuplicateHandling {
		case "skip":
			fo.stats.IncrementDuplicatesSkipped()
			fo.stats.IncrementFilesSkipped()
			fo.logger.Infof("DRY-RUN: Would skip duplicate %s (already exists at %s)", file.Path, targetPath)
		case "rename":
			newTarget := fo.generateUniqueFilename(targetPath)
			fo.stats.IncrementDuplicatesRenamed()
			fo.stats.IncrementFilesOrganized()
			fo.stats.AddBytesProcessed(file.Size)
			fo.logger.Infof("DRY-RUN: Would %s duplicate %s -> %s (renamed)%s", action, file.Path, newTarget, dateNote)
		default:
			fo.stats.IncrementFilesOrganized()
			fo.stats.AddBytesProcessed(file.Size)
			fo.logger.Infof("DRY-RUN: Would overwrite %s -> %s%s", file.Path, targetPath, dateNote)
		}
		return
	}

	fo.logger.Infof("DRY-RUN: Would %s %s -> %s%s", action, file.Path, targetPath, dateNote)
	fo.stats.IncrementFilesOrganized()
	fo.stats.AddBytesProcessed(file.Size)
}
