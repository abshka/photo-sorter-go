package statistics

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// Counter identifies a numeric statistic tracked during a run.
type Counter int

const (
	FilesFound Counter = iota
	FilesProcessed
	FilesOrganized
	FilesMoved
	FilesCopied
	FilesSkipped
	FilesWithErrors
	FilesWithoutDates
	DuplicatesFound
	DuplicatesRenamed
	DuplicatesSkipped
	DuplicatesReplaced
	DirectoriesCreated
	DirectoriesScanned
	DateFromEXIF
	DateFromModTime
	DateExtractionErrors
	numCounters
)

// StatError represents an error that occurred during processing.
type StatError struct {
	FilePath  string
	Operation string
	Error     string
	Timestamp time.Time
}

// Statistics collects counters, timing and errors for the photo sorting operation.
type Statistics struct {
	mu             sync.RWMutex
	counters       [numCounters]int64
	bytesProcessed int64
	fileTypes      map[string]int64
	errors         []StatError

	startTime       time.Time
	endTime         time.Time
	duration        time.Duration
	filesPerSecond  float64
	averageFileSize int64
}

// NewStatistics returns a new Statistics instance.
func NewStatistics() *Statistics {
	return &Statistics{
		fileTypes: make(map[string]int64),
		startTime: time.Now(),
	}
}

// Add increments the given counter by 1.
func (s *Statistics) Add(c Counter) {
	s.mu.Lock()
	s.counters[c]++
	s.mu.Unlock()
}

// Count returns the current value of the given counter.
func (s *Statistics) Count(c Counter) int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.counters[c]
}

// AddBytes adds n to the total number of bytes processed.
func (s *Statistics) AddBytes(n int64) {
	s.mu.Lock()
	s.bytesProcessed += n
	s.mu.Unlock()
}

// RecordFileType counts one file of the given extension.
func (s *Statistics) RecordFileType(ext string) {
	s.mu.Lock()
	s.fileTypes[ext]++
	s.mu.Unlock()
}

// AddError records an error that occurred during processing.
func (s *Statistics) AddError(filePath, operation, errorMsg string) {
	s.mu.Lock()
	s.errors = append(s.errors, StatError{
		FilePath:  filePath,
		Operation: operation,
		Error:     errorMsg,
		Timestamp: time.Now(),
	})
	s.mu.Unlock()
}

// ErrorCount returns the number of recorded errors.
func (s *Statistics) ErrorCount() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return int64(len(s.errors))
}

// Finalize calculates duration, files per second and average file size.
func (s *Statistics) Finalize() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.endTime = time.Now()
	s.duration = s.endTime.Sub(s.startTime)
	if secs := s.duration.Seconds(); secs > 0 {
		s.filesPerSecond = float64(s.counters[FilesProcessed]) / secs
	}
	if processed := s.counters[FilesProcessed]; processed > 0 {
		s.averageFileSize = s.bytesProcessed / processed
	}
}

// GetSummary returns a formatted summary of all statistics.
func (s *Statistics) GetSummary() string {
	s.mu.RLock()
	c := s.counters
	duration, fps := s.duration, s.filesPerSecond
	bytesProcessed, avgSize := s.bytesProcessed, s.averageFileSize
	s.mu.RUnlock()

	return fmt.Sprintf(`Photo Sorter Statistics Summary:

Files:
		Total Found: %d
		Total Processed: %d
		Organized: %d
		Moved: %d
		Copied: %d
		Skipped: %d
		Errors: %d
		Without Dates: %d

Duplicates:
		Found: %d
		Renamed: %d
		Skipped: %d
		Replaced: %d

Performance:
		Duration: %v
		Files/Second: %.2f
		Bytes Processed: %s
		Average File Size: %s

Date Extraction:
		From EXIF: %d
		From ModTime: %d
		Extraction Errors: %d

Directories:
		Created: %d
		Scanned: %d`,
		c[FilesFound],
		c[FilesProcessed],
		c[FilesOrganized],
		c[FilesMoved],
		c[FilesCopied],
		c[FilesSkipped],
		c[FilesWithErrors],
		c[FilesWithoutDates],
		c[DuplicatesFound],
		c[DuplicatesRenamed],
		c[DuplicatesSkipped],
		c[DuplicatesReplaced],
		duration,
		fps,
		formatBytes(bytesProcessed),
		formatBytes(avgSize),
		c[DateFromEXIF],
		c[DateFromModTime],
		c[DateExtractionErrors],
		c[DirectoriesCreated],
		c[DirectoriesScanned])
}

// GetFileTypeBreakdown returns a formatted breakdown of file types processed.
func (s *Statistics) GetFileTypeBreakdown() string {
	s.mu.RLock()
	fileTypes := make(map[string]int64, len(s.fileTypes))
	for k, v := range s.fileTypes {
		fileTypes[k] = v
	}
	s.mu.RUnlock()

	if len(fileTypes) == 0 {
		return "No file type statistics available"
	}

	keys := make([]string, 0, len(fileTypes))
	for k := range fileTypes {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	result := "File Type Breakdown:\n"
	for _, k := range keys {
		result += fmt.Sprintf("  %s: %d\n", k, fileTypes[k])
	}
	return result
}

// GetErrorSummary returns a summary of errors that occurred during processing.
func (s *Statistics) GetErrorSummary() string {
	s.mu.RLock()
	errs := slices.Clone(s.errors)
	s.mu.RUnlock()

	if len(errs) == 0 {
		return "No errors occurred during processing"
	}

	result := fmt.Sprintf("Errors (%d total):\n", len(errs))
	for i, err := range errs {
		if i >= 10 {
			result += fmt.Sprintf("  ... and %d more errors\n", len(errs)-10)
			break
		}
		result += fmt.Sprintf("  [%s] %s: %s - %s\n",
			err.Timestamp.Format("15:04:05"),
			err.Operation,
			err.FilePath,
			err.Error)
	}
	return result
}

// formatBytes returns a human-readable string for a byte count.
func formatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
