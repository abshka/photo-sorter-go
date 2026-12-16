package extractor

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rwcarlsen/goexif/exif"
)

// exifPrefixSize is how much of a file is read first for EXIF parsing. For TIFF
// based formats goexif otherwise copies the whole file into memory.
const exifPrefixSize = 512 << 10

var exifBufPool = sync.Pool{New: func() any {
	b := make([]byte, exifPrefixSize)
	return &b
}}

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

	if ed, err := e.extractWithGoExif(filePath); err == nil && ed != nil {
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

// SupportsFile reports whether the file is supported by this extractor.
func (e *EXIFExtractor) SupportsFile(filePath string) bool {
	_, ok := supportedExts[strings.ToLower(filepath.Ext(filePath))]
	return ok
}

// extractWithGoExif extracts the date using the rwcarlsen/goexif library.
// It decodes from a buffered prefix of the file first (EXIF headers live at
// the start) and falls back to reading the whole file when the prefix is not enough.
func (e *EXIFExtractor) extractWithGoExif(filePath string) (*ExtractedDate, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()

	bufp := exifBufPool.Get().(*[]byte)
	n, _ := io.ReadFull(file, *bufp)
	prefix := (*bufp)[:n]
	ed, err := e.decodeExif(bytes.NewReader(prefix), filePath)
	exifBufPool.Put(bufp)
	if err == nil {
		return ed, nil
	}

	if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
		return nil, fmt.Errorf("failed to decode EXIF: %w", err)
	}
	return e.decodeExif(file, filePath)
}

func (e *EXIFExtractor) decodeExif(r io.ReadSeeker, filePath string) (*ExtractedDate, error) {
	x, err := exif.Decode(r)
	if err != nil {
		return nil, fmt.Errorf("failed to decode EXIF: %w", err)
	}

	candidates := []struct {
		tag    exif.FieldName
		source DateSource
	}{
		{exif.DateTimeOriginal, DateSourceEXIFDateTimeOriginal},
		{exif.DateTimeDigitized, DateSourceEXIFDateTimeDigitized},
		{exif.DateTime, DateSourceEXIFDateTime},
	}

	for _, c := range candidates {
		field, err := x.Get(c.tag)
		if err != nil {
			continue
		}
		dateStr, err := field.StringVal()
		if err != nil {
			continue
		}
		if date := e.parseEXIFDateTime(dateStr); date != nil {
			e.logger.Debug("extracted EXIF date", "file", filePath, "tag", string(c.tag), "date", *date)
			return &ExtractedDate{Date: *date, Source: c.source, Raw: dateStr}, nil
		}
	}

	return nil, fmt.Errorf("no valid date found in EXIF using goexif")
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
