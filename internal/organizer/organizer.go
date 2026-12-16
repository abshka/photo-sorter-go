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
	// It also guards the caches below.
	targetMu       sync.Mutex
	targetDirNames map[string]map[string]struct{}
	checkedDirs    map[string]struct{}
}

// NewFileOrganizer creates a new FileOrganizer.
func NewFileOrganizer(cfg *config.Config, logger *slog.Logger, stats *statistics.Statistics, ex extractor.DateExtractor) *FileOrganizer {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &FileOrganizer{
		config:    cfg,
		logger:    logger,
		stats:     stats,
		extractor: ex,
	}
}

// OrganizeFiles streams discovered files to workers and organizes them according to the configuration.
func (fo *FileOrganizer) OrganizeFiles() error {
	fo.logger.Info("starting file organization")

	worker := fo.processFile
	if fo.config.Security.DryRun {
		fo.logger.Info("running in dry-run mode, no files will be moved or modified")
		worker = fo.processDryRunFile
	}

	jobs := make(chan FileInfo)
	var wg sync.WaitGroup
	for range min(runtime.NumCPU(), maxWorkers) {
		wg.Go(func() {
			for file := range jobs {
				worker(file)
			}
		})
	}

	discoverErr := fo.walkFiles(func(file FileInfo) { jobs <- file })
	close(jobs)
	wg.Wait()
	if discoverErr != nil {
		return fmt.Errorf("failed to discover files: %w", discoverErr)
	}

	if found := fo.stats.Count(statistics.FilesFound); found == 0 {
		fo.logger.Info("no media files found to organize")
	} else {
		fo.logger.Info("processed media files", "count", found)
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
	err := fo.walkFiles(func(file FileInfo) { files = append(files, file) })
	return files, err
}

// walkFiles calls emit for every supported file found under the source directory.
func (fo *FileOrganizer) walkFiles(emit func(FileInfo)) error {
	cleanSource := filepath.Clean(fo.config.SourceDirectory)
	found := 0
	return filepath.WalkDir(fo.config.SourceDirectory, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			fo.logger.Warn("error accessing path", "path", path, "error", err)
			return nil
		}

		if d.IsDir() {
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

		info, err := d.Info()
		if err != nil {
			fo.logger.Warn("error reading file info", "path", path, "error", err)
			return nil
		}

		found++
		fo.stats.Add(statistics.FilesFound)
		fo.stats.RecordFileType(strings.ToUpper(strings.TrimPrefix(ext, ".")))
		emit(FileInfo{
			Path:      path,
			Size:      info.Size(),
			ModTime:   info.ModTime(),
			Extension: ext,
		})

		if fo.config.Security.MaxFilesPerRun > 0 && found >= fo.config.Security.MaxFilesPerRun {
			fo.logger.Warn("reached max files per run limit", "limit", fo.config.Security.MaxFilesPerRun)
			return filepath.SkipAll
		}

		return nil
	})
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

// maxWorkers caps concurrency: EXIF parsing saturates memory bandwidth well
// before very high core counts, and more workers only add CPU/GC pressure.
const maxWorkers = 8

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

	if samePath(file.Path, targetPath) {
		fo.stats.Add(statistics.FilesSkipped)
		fo.logger.Debug("file already at target path, skipping", "path", file.Path)
		return
	}

	var organizedTarget string
	func() {
		// Lock around duplicate resolution and the move/copy itself, but not the
		// per-file INFO log: logging is slow and would serialize all workers.
		fo.targetMu.Lock()
		defer fo.targetMu.Unlock()

		if fo.targetOccupied(file.Path, targetPath) {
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
				fo.forgetTargetDir(targetDir)
				fo.logger.Error("error moving file", "source", file.Path, "target", targetPath, "error", err)
				fo.stats.Add(statistics.FilesWithErrors)
				fo.stats.AddError(file.Path, "move", err.Error())
				return
			}
			fo.stats.Add(statistics.FilesMoved)
		} else {
			if err := fo.copyFile(file.Path, targetPath); err != nil {
				fo.forgetTargetDir(targetDir)
				fo.logger.Error("error copying file", "source", file.Path, "target", targetPath, "error", err)
				fo.stats.Add(statistics.FilesWithErrors)
				fo.stats.AddError(file.Path, "copy", err.Error())
				return
			}
			fo.stats.Add(statistics.FilesCopied)
		}
		fo.markTarget(targetPath)
		organizedTarget = targetPath
	}()

	if organizedTarget == "" {
		return
	}
	fo.stats.Add(statistics.FilesOrganized)
	fo.stats.AddBytes(file.Size)
	fo.logger.Info("organized file", "source", file.Path, "target", organizedTarget)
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
		if err := fo.transferFile(file, newTargetPath); err != nil {
			fo.forgetTargetDir(filepath.Dir(newTargetPath))
			return err
		}
		fo.markTarget(newTargetPath)
		return nil

	case "overwrite":
		fo.logger.Info("overwriting duplicate file", "source", file.Path, "target", targetPath)
		fo.stats.Add(statistics.DuplicatesReplaced)
		if err := fo.transferFile(file, targetPath); err != nil {
			fo.forgetTargetDir(filepath.Dir(targetPath))
			return err
		}
		fo.markTarget(targetPath)
		return nil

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
	if !fo.targetOccupied("", targetPath) {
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
		if !fo.targetOccupied("", newPath) {
			return newPath
		}
		counter++
	}
}

// normalizeName folds filenames on Windows so the targetDirNames cache
// matches NTFS/FAT case-insensitive semantics.
func normalizeName(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(name)
	}
	return name
}

func samePath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// loadTargetDir returns the occupied file names in dir, reading the directory
// once and caching the result (a missing directory is cached as empty).
// Callers must hold targetMu.
func (fo *FileOrganizer) loadTargetDir(dir string) (map[string]struct{}, error) {
	if names, ok := fo.targetDirNames[dir]; ok {
		return names, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if fo.targetDirNames == nil {
		fo.targetDirNames = make(map[string]map[string]struct{})
	}
	names := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			names[normalizeName(e.Name())] = struct{}{}
		}
	}
	fo.targetDirNames[dir] = names
	return names, nil
}

// targetOccupied reports whether targetPath is occupied by a file other than
// sourcePath, using the per-directory name cache. Callers must hold targetMu.
func (fo *FileOrganizer) targetOccupied(sourcePath, targetPath string) bool {
	if samePath(sourcePath, targetPath) {
		return false
	}
	names, err := fo.loadTargetDir(filepath.Dir(targetPath))
	if err != nil {
		return fo.fileExists(targetPath)
	}
	_, exists := names[normalizeName(filepath.Base(targetPath))]
	return exists
}

// markTarget records a newly created target file in the name cache.
// Callers must hold targetMu.
func (fo *FileOrganizer) markTarget(targetPath string) {
	dir := filepath.Dir(targetPath)
	names, err := fo.loadTargetDir(dir)
	if err != nil {
		fo.forgetTargetDir(dir)
		return
	}
	names[normalizeName(filepath.Base(targetPath))] = struct{}{}
}

// forgetTargetDir drops cached state for dir so the next check re-reads the disk.
// Used on transfer errors, where the target may or may not exist.
// Callers must hold targetMu.
func (fo *FileOrganizer) forgetTargetDir(dir string) {
	delete(fo.targetDirNames, dir)
	delete(fo.checkedDirs, dir)
}

// fileExists checks if a file or directory exists at the given path.
func (fo *FileOrganizer) fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// createDirectory creates a directory and all necessary parents.
// Callers must hold targetMu.
func (fo *FileOrganizer) createDirectory(dir string) error {
	if _, ok := fo.checkedDirs[dir]; ok {
		return nil
	}
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("path exists and is not a directory: %s", dir)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		fo.stats.Add(statistics.DirectoriesCreated)
	} else {
		return err
	}
	if fo.checkedDirs == nil {
		fo.checkedDirs = make(map[string]struct{})
	}
	fo.checkedDirs[dir] = struct{}{}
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

	if samePath(file.Path, targetPath) {
		fo.stats.Add(statistics.FilesSkipped)
		fo.logger.Debug("DRY-RUN: file already at target path, skipping", "path", file.Path)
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

	if fo.targetOccupied(file.Path, targetPath) {
		fo.stats.Add(statistics.DuplicatesFound)
		switch fo.config.Processing.DuplicateHandling {
		case "skip":
			fo.stats.Add(statistics.DuplicatesSkipped)
			fo.stats.Add(statistics.FilesSkipped)
			fo.logger.Info("DRY-RUN: would skip duplicate", "path", file.Path, "existing", targetPath)
		case "rename":
			newTarget := fo.generateUniqueFilename(targetPath)
			fo.markTarget(newTarget)
			fo.stats.Add(statistics.DuplicatesRenamed)
			fo.stats.Add(statistics.FilesOrganized)
			fo.stats.AddBytes(file.Size)
			fo.logger.Info("DRY-RUN: would "+action+" duplicate", "source", file.Path, "target", newTarget, "note", strings.TrimSpace(dateNote))
		default:
			fo.markTarget(targetPath)
			fo.stats.Add(statistics.FilesOrganized)
			fo.stats.AddBytes(file.Size)
			fo.logger.Info("DRY-RUN: would overwrite", "source", file.Path, "target", targetPath, "note", strings.TrimSpace(dateNote))
		}
		return
	}

	if file.Path != targetPath {
		fo.markTarget(targetPath)
	}
	fo.logger.Info("DRY-RUN: would "+action, "source", file.Path, "target", targetPath, "note", strings.TrimSpace(dateNote))
	fo.stats.Add(statistics.FilesOrganized)
	fo.stats.AddBytes(file.Size)
}
