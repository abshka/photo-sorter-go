package organizer

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"photo-sorter-go/internal/config"
	"photo-sorter-go/internal/extractor"
	"photo-sorter-go/internal/statistics"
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
	logger    *slog.Logger
	stats     *statistics.Statistics
	extractor extractor.DateExtractor
	// targetMu serializes target-path resolution and the subsequent move/copy so
	// parallel workers cannot pick the same duplicate name or overwrite each other.
	targetMu sync.Mutex
}

// NewFileOrganizer creates a new FileOrganizer.
func NewFileOrganizer(cfg *config.Config, logger *slog.Logger, stats *statistics.Statistics, ex extractor.DateExtractor) *FileOrganizer {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &FileOrganizer{
		config:    cfg,
		logger:    logger,
		stats:     stats,
		extractor: ex,
	}
}

// OrganizeFiles discovers and organizes files according to the configuration.
func (fo *FileOrganizer) OrganizeFiles() error {
	fo.logger.Info("starting file organization")

	files, err := fo.discoverFiles()
	if err != nil {
		return fmt.Errorf("failed to discover files: %w", err)
	}

	if len(files) == 0 {
		fo.logger.Info("no media files found to organize")
	} else {
		fo.logger.Info("discovered media files", "count", len(files))
		if fo.config.Security.DryRun {
			fo.logger.Info("running in dry-run mode, no files will be moved or modified")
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
			fo.logger.Warn("archiving finished months failed", "error", err)
		} else if archived > 0 && !fo.config.Security.DryRun {
			fo.logger.Info("archived finished month folders", "count", archived)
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
			fo.logger.Warn("error accessing path", "path", path, "error", err)
			return nil
		}

		if info.IsDir() {
			if fo.config.Processing.TopLevelOnly && filepath.Clean(path) != cleanSource {
				fo.logger.Debug("skipping subdirectory (top_level_only)", "path", path)
				return filepath.SkipDir
			}

			fo.stats.Add(statistics.DirectoriesScanned)

			if fo.config.Processing.SkipOrganized && fo.isAlreadyOrganized(path) {
				fo.logger.Debug("skipping already organized directory", "path", path)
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

		fo.stats.Add(statistics.FilesFound)
		fo.stats.RecordFileType(strings.ToUpper(strings.TrimPrefix(ext, ".")))

		if fo.config.Security.MaxFilesPerRun > 0 && len(files) >= fo.config.Security.MaxFilesPerRun {
			fo.logger.Warn("reached max files per run limit", "limit", fo.config.Security.MaxFilesPerRun)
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

// processFiles organizes files using one worker per CPU.
func (fo *FileOrganizer) processFiles(files []FileInfo) error {
	runWorkers(files, fo.processFile)
	return nil
}

// dryRunProcess simulates organizing files without changing the filesystem.
func (fo *FileOrganizer) dryRunProcess(files []FileInfo) error {
	runWorkers(files, fo.processDryRunFile)
	return nil
}

func runWorkers(files []FileInfo, fn func(FileInfo)) {
	numWorkers := min(runtime.NumCPU(), len(files))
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
				fn(file)
			}
		}()
	}

	for _, file := range files {
		fileChan <- file
	}
	close(fileChan)
	wg.Wait()
}

// processFile processes a single file.
func (fo *FileOrganizer) processFile(file FileInfo) {
	fo.logger.Debug("processing file", "path", file.Path)
	fo.stats.Add(statistics.FilesProcessed)

	extracted, err := fo.extractDate(file)
	if err != nil {
		fo.logger.Warn("could not extract date", "path", file.Path, "error", err)
		fo.stats.Add(statistics.FilesWithoutDates)
		fo.stats.AddError(file.Path, "date_extraction", err.Error())
		return
	}

	targetPath, err := fo.generateTargetPath(file, extracted.Date)
	if err != nil {
		fo.logger.Error("error generating target path", "path", file.Path, "error", err)
		fo.stats.Add(statistics.FilesWithErrors)
		fo.stats.AddError(file.Path, "target_path", err.Error())
		return
	}

	// Lock around duplicate resolution and the move/copy itself.
	fo.targetMu.Lock()
	defer fo.targetMu.Unlock()

	if fo.fileExistsAtTarget(file.Path, targetPath) {
		if err := fo.handleDuplicate(file, targetPath); err != nil {
			fo.logger.Error("error handling duplicate", "path", file.Path, "error", err)
			fo.stats.Add(statistics.FilesWithErrors)
			fo.stats.AddError(file.Path, "duplicate_handling", err.Error())
		}
		return
	}

	targetDir := filepath.Dir(targetPath)
	if err := fo.createDirectory(targetDir); err != nil {
		fo.logger.Error("error creating target directory", "path", targetDir, "error", err)
		fo.stats.Add(statistics.FilesWithErrors)
		fo.stats.AddError(file.Path, "create_directory", err.Error())
		return
	}

	if fo.config.Processing.MoveFiles {
		if err := fo.moveFile(file.Path, targetPath); err != nil {
			fo.logger.Error("error moving file", "source", file.Path, "target", targetPath, "error", err)
			fo.stats.Add(statistics.FilesWithErrors)
			fo.stats.AddError(file.Path, "move", err.Error())
			return
		}
		fo.stats.Add(statistics.FilesMoved)
	} else {
		if err := fo.copyFile(file.Path, targetPath); err != nil {
			fo.logger.Error("error copying file", "source", file.Path, "target", targetPath, "error", err)
			fo.stats.Add(statistics.FilesWithErrors)
			fo.stats.AddError(file.Path, "copy", err.Error())
			return
		}
		fo.stats.Add(statistics.FilesCopied)
	}

	fo.stats.Add(statistics.FilesOrganized)
	fo.stats.AddBytes(file.Size)
	fo.logger.Info("organized file", "source", file.Path, "target", targetPath)
}

// extractDate extracts the date and records which source it came from.
func (fo *FileOrganizer) extractDate(file FileInfo) (*extractor.ExtractedDate, error) {
	if !fo.extractor.SupportsFile(file.Path) {
		return nil, fmt.Errorf("file type not supported by extractor")
	}

	extracted, err := fo.extractor.ExtractDate(file.Path)
	if err != nil {
		fo.stats.Add(statistics.DateExtractionErrors)
		return nil, err
	}

	if extracted.Source.IsEXIF() {
		fo.stats.Add(statistics.DateFromEXIF)
	} else {
		fo.stats.Add(statistics.DateFromModTime)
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
	fo.stats.Add(statistics.DuplicatesFound)

	switch fo.config.Processing.DuplicateHandling {
	case "skip":
		fo.logger.Info("skipping duplicate file", "path", file.Path, "existing", targetPath)
		fo.stats.Add(statistics.DuplicatesSkipped)
		fo.stats.Add(statistics.FilesSkipped)
		return nil

	case "rename":
		newTargetPath := fo.generateUniqueFilename(targetPath)
		fo.logger.Info("renaming duplicate file", "source", file.Path, "target", newTargetPath)
		fo.stats.Add(statistics.DuplicatesRenamed)
		return fo.transferFile(file, newTargetPath)

	case "overwrite":
		fo.logger.Info("overwriting duplicate file", "source", file.Path, "target", targetPath)
		fo.stats.Add(statistics.DuplicatesReplaced)
		return fo.transferFile(file, targetPath)

	default:
		return fmt.Errorf("unknown duplicate handling strategy: %s", fo.config.Processing.DuplicateHandling)
	}
}

// transferFile moves or copies a file to targetPath and updates the stats.
func (fo *FileOrganizer) transferFile(file FileInfo, targetPath string) error {
	if fo.config.Processing.MoveFiles {
		if err := fo.moveFile(file.Path, targetPath); err != nil {
			return err
		}
		fo.stats.Add(statistics.FilesMoved)
	} else {
		if err := fo.copyFile(file.Path, targetPath); err != nil {
			return err
		}
		fo.stats.Add(statistics.FilesCopied)
	}
	fo.stats.Add(statistics.FilesOrganized)
	fo.stats.AddBytes(file.Size)
	return nil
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
	fo.stats.Add(statistics.DirectoriesCreated)
	return nil
}

// moveFile moves a file, falling back to copy+remove when rename is not possible
// (for example across volumes/drives).
func (fo *FileOrganizer) moveFile(sourcePath, destPath string) error {
	if fo.config.Processing.CreateBackups {
		if err := fo.createBackup(sourcePath); err != nil {
			fo.logger.Warn("could not create backup", "path", sourcePath, "error", err)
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

// processDryRunFile logs what would happen to a single file without doing it.
func (fo *FileOrganizer) processDryRunFile(file FileInfo) {
	fo.stats.Add(statistics.FilesProcessed)

	extracted, err := fo.extractDate(file)
	if err != nil {
		fo.logger.Warn("DRY-RUN: could not extract date", "path", file.Path, "error", err)
		fo.stats.Add(statistics.FilesWithoutDates)
		fo.stats.AddError(file.Path, "date_extraction", err.Error())
		return
	}

	targetPath, err := fo.generateTargetPath(file, extracted.Date)
	if err != nil {
		fo.logger.Error("DRY-RUN: error generating target path", "path", file.Path, "error", err)
		fo.stats.Add(statistics.FilesWithErrors)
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
		fo.stats.Add(statistics.DuplicatesFound)
		switch fo.config.Processing.DuplicateHandling {
		case "skip":
			fo.stats.Add(statistics.DuplicatesSkipped)
			fo.stats.Add(statistics.FilesSkipped)
			fo.logger.Info("DRY-RUN: would skip duplicate", "path", file.Path, "existing", targetPath)
		case "rename":
			newTarget := fo.generateUniqueFilename(targetPath)
			fo.stats.Add(statistics.DuplicatesRenamed)
			fo.stats.Add(statistics.FilesOrganized)
			fo.stats.AddBytes(file.Size)
			fo.logger.Info("DRY-RUN: would "+action+" duplicate", "source", file.Path, "target", newTarget, "note", strings.TrimSpace(dateNote))
		default:
			fo.stats.Add(statistics.FilesOrganized)
			fo.stats.AddBytes(file.Size)
			fo.logger.Info("DRY-RUN: would overwrite", "source", file.Path, "target", targetPath, "note", strings.TrimSpace(dateNote))
		}
		return
	}

	fo.logger.Info("DRY-RUN: would "+action, "source", file.Path, "target", targetPath, "note", strings.TrimSpace(dateNote))
	fo.stats.Add(statistics.FilesOrganized)
	fo.stats.AddBytes(file.Size)
}
