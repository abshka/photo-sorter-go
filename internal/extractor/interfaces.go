package extractor

import (
	"time"
)

// DateExtractor extracts dates from files.
type DateExtractor interface {
	ExtractDate(filePath string) (*ExtractedDate, error)
	SupportsFile(filePath string) bool
}

// DateSource represents the source of the extracted date.
type DateSource int

const (
	DateSourceUnknown DateSource = iota
	DateSourceEXIFDateTime
	DateSourceEXIFDateTimeOriginal
	DateSourceEXIFDateTimeDigitized
	DateSourceFileModTime
)

// ExtractedDate contains the extracted date and its source.
type ExtractedDate struct {
	Date   time.Time
	Source DateSource
	Raw    string
}

// IsEXIF reports whether the date was taken from EXIF metadata.
func (ds DateSource) IsEXIF() bool {
	switch ds {
	case DateSourceEXIFDateTime, DateSourceEXIFDateTimeOriginal, DateSourceEXIFDateTimeDigitized:
		return true
	default:
		return false
	}
}

// String returns a human-readable description of the date source.
func (ds DateSource) String() string {
	switch ds {
	case DateSourceEXIFDateTime:
		return "EXIF DateTime"
	case DateSourceEXIFDateTimeOriginal:
		return "EXIF DateTimeOriginal"
	case DateSourceEXIFDateTimeDigitized:
		return "EXIF DateTimeDigitized"
	case DateSourceFileModTime:
		return "File Modification Time"
	default:
		return "Unknown"
	}
}
