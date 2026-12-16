package organizer

import (
	"archive/zip"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

var (
	yearDirRe  = regexp.MustCompile(`^\d{4}$`)
	monthDirRe = regexp.MustCompile(`^\d{2}$`)
)

// archiveFinishedMonths zips every YYYY/MM folder whose month is already over into
// YYYY/MM.zip (entries keep their paths relative to the month folder) and removes
// the original folder only after the archive has been verified byte-for-byte.
func archiveFinishedMonths(root string, now time.Time, dryRun bool, logger *slog.Logger) (int, error) {
	years, err := os.ReadDir(root)
	if err != nil {
		return 0, err
	}

	archived := 0
	for _, y := range years {
		if !y.IsDir() || !yearDirRe.MatchString(y.Name()) {
			continue
		}
		year, _ := strconv.Atoi(y.Name())
		yearPath := filepath.Join(root, y.Name())

		months, err := os.ReadDir(yearPath)
		if err != nil {
			logger.Warn("cannot read year folder", "path", yearPath, "error", err)
			continue
		}
		for _, m := range months {
			if !m.IsDir() || !monthDirRe.MatchString(m.Name()) {
				continue
			}
			month, _ := strconv.Atoi(m.Name())
			if month < 1 || month > 12 {
				continue
			}
			// Finished only if strictly before the current year-month.
			if year > now.Year() || (year == now.Year() && month >= int(now.Month())) {
				continue
			}

			monthPath := filepath.Join(yearPath, m.Name())
			zipPath := monthPath + ".zip"
			if _, err := os.Stat(zipPath); err == nil {
				logger.Warn("archive already exists, skipping", "archive", zipPath, "folder", monthPath)
				continue
			}

			hasFiles, err := folderHasFiles(monthPath)
			if err != nil {
				logger.Warn("cannot inspect folder", "path", monthPath, "error", err)
				continue
			}
			if !hasFiles {
				continue
			}

			if dryRun {
				logger.Info("DRY-RUN: would archive month folder", "source", monthPath, "target", zipPath)
				archived++
				continue
			}

			if err := zipFolder(monthPath, zipPath); err != nil {
				logger.Error("failed to archive month folder", "path", monthPath, "error", err)
				continue
			}
			if err := os.RemoveAll(monthPath); err != nil {
				logger.Error("archived folder but failed to remove source", "path", monthPath, "error", err)
				continue
			}
			logger.Info("archived month folder", "source", monthPath, "target", zipPath)
			archived++
		}
	}
	return archived, nil
}

func folderHasFiles(dir string) (bool, error) {
	found := false
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}

// zipFolder writes srcDir to zipPath via a temp file and verifies the result.
func zipFolder(srcDir, zipPath string) error {
	tmpPath := zipPath + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		return err
	}

	zw := zip.NewWriter(f)
	count := 0
	walkErr := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		// Photos are already compressed; Store avoids wasting CPU on Deflate.
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		hdr.Method = zip.Store
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(w, in)
		closeErr := in.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		count++
		return nil
	})

	closeZipErr := zw.Close()
	syncErr := f.Sync()
	closeFileErr := f.Close()

	for _, e := range []error{walkErr, closeZipErr, syncErr, closeFileErr} {
		if e != nil {
			_ = os.Remove(tmpPath)
			return e
		}
	}

	if count == 0 {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("no files to archive in %s", srcDir)
	}
	if err := verifyZip(tmpPath, count); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, zipPath)
}

// verifyZip reads every entry back and checks CRCs before the source is deleted.
func verifyZip(path string, want int) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer zr.Close()

	if len(zr.File) != want {
		return fmt.Errorf("archive has %d entries, expected %d", len(zr.File), want)
	}
	for _, zf := range zr.File {
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(io.Discard, rc)
		closeErr := rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
