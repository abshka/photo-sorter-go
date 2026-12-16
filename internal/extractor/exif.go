package extractor

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bep/imagemeta"
)

// EXIFExtractor extracts dates from image files using EXIF metadata.
type EXIFExtractor struct {
	logger *slog.Logger
}

// NewEXIFExtractor returns a new EXIFExtractor. A nil logger discards logs.
func NewEXIFExtractor(logger *slog.Logger) *EXIFExtractor {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &EXIFExtractor{logger: logger}
}

// ExtractDate returns the date from an image file using EXIF metadata.
// If EXIF data is not available, it falls back to the file modification time.
// ExtractedDate.Source reports which one was used.
func (e *EXIFExtractor) ExtractDate(filePath string) (*ExtractedDate, error) {
	if !e.SupportsFile(filePath) {
		return nil, fmt.Errorf("file type not supported by extractor: %s", filePath)
	}

	if ed, err := e.extractWithImagemeta(filePath); err == nil && ed != nil {
		return ed, nil
	} else {
		e.logger.Debug("no EXIF date, using modification time", "file", filePath, "reason", err)
	}

	fileInfo, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to stat file: %w", err)
	}

	modTime := fileInfo.ModTime()
	return &ExtractedDate{Date: modTime, Source: DateSourceFileModTime}, nil
}

var supportedExts = map[string]struct{}{
	".jpg": {}, ".jpeg": {}, ".png": {}, ".tiff": {}, ".tif": {},
	".cr2": {}, ".nef": {}, ".arw": {}, ".dng": {}, ".raw": {},
}

var formatByExt = map[string]imagemeta.ImageFormat{
	".jpg":  imagemeta.JPEG,
	".jpeg": imagemeta.JPEG,
	".png":  imagemeta.PNG,
	".tiff": imagemeta.TIFF,
	".tif":  imagemeta.TIFF,
	".cr2":  imagemeta.CR2,
	".nef":  imagemeta.NEF,
	".arw":  imagemeta.ARW,
	".dng":  imagemeta.DNG,
}

// SupportsFile reports whether the file is supported by this extractor.
func (e *EXIFExtractor) SupportsFile(filePath string) bool {
	_, ok := supportedExts[strings.ToLower(filepath.Ext(filePath))]
	return ok
}

var exifDateTags = map[string]struct{}{
	"DateTimeOriginal": {},
	"CreateDate":       {},
	"ModifyDate":       {},
}

var exifDateCandidates = []struct {
	tag    string
	source DateSource
}{
	{"DateTimeOriginal", DateSourceEXIFDateTimeOriginal},
	{"CreateDate", DateSourceEXIFDateTimeDigitized},
	{"ModifyDate", DateSourceEXIFDateTime},
}

// extractWithImagemeta extracts the date using bep/imagemeta. The decoder
// streams through the container and only reads the date tags requested below.
func (e *EXIFExtractor) extractWithImagemeta(filePath string) (*ExtractedDate, error) {
	format, ok := formatByExt[strings.ToLower(filepath.Ext(filePath))]
	if !ok {
		return nil, fmt.Errorf("no imagemeta format for file: %s", filePath)
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()

	values := make(map[string]string, len(exifDateTags))
	_, err = imagemeta.Decode(imagemeta.Options{
		R:           file,
		ImageFormat: format,
		Sources:     imagemeta.EXIF,
		ShouldHandleTag: func(ti imagemeta.TagInfo) bool {
			_, ok := exifDateTags[ti.Tag]
			return ti.Source == imagemeta.EXIF && ok
		},
		HandleTag: func(ti imagemeta.TagInfo) error {
			if s, ok := ti.Value.(string); ok {
				values[ti.Tag] = s
			}
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to decode EXIF: %w", err)
	}

	for _, c := range exifDateCandidates {
		dateStr := values[c.tag]
		if dateStr == "" {
			continue
		}
		if date := e.parseEXIFDateTime(dateStr); date != nil {
			e.logger.Debug("extracted EXIF date", "file", filePath, "tag", c.tag, "date", *date)
			return &ExtractedDate{Date: *date, Source: c.source, Raw: dateStr}, nil
		}
	}

	return nil, fmt.Errorf("no valid date found in EXIF")
}

// parseEXIFDateTime parses an EXIF date time string and returns a time.Time pointer.
// Returns nil if parsing fails.
func (e *EXIFExtractor) parseEXIFDateTime(dateStr string) *time.Time {
	if dateStr == "" {
		return nil
	}

	formats := []string{
		"2006:01:02 15:04:05",
		"2006-01-02 15:04:05",
		"2006:01:02",
		"2006-01-02",
		time.RFC3339,
		time.RFC3339Nano,
	}

	for _, format := range formats {
		if date, err := time.Parse(format, dateStr); err == nil {
			return &date
		}
	}

	e.logger.Debug("failed to parse date string", "value", dateStr)
	return nil
}
