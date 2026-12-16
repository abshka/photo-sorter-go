package extractor

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestParseEXIFDateTime(t *testing.T) {
	e := NewEXIFExtractor(testLogger())

	got := e.parseEXIFDateTime("2024:03:15 12:34:56")
	want := time.Date(2024, 3, 15, 12, 34, 56, 0, time.UTC)
	if got == nil || !got.Equal(want) {
		t.Fatalf("parseEXIFDateTime() = %v, want %v", got, want)
	}

	for _, bad := range []string{"", "garbage", "2024:13:40 99:00:00"} {
		if d := e.parseEXIFDateTime(bad); d != nil {
			t.Errorf("parseEXIFDateTime(%q) = %v, want nil", bad, d)
		}
	}
}

func TestSupportsFile(t *testing.T) {
	e := NewEXIFExtractor(testLogger())
	cases := map[string]bool{
		"a.jpg":  true,
		"a.JPG":  true,
		"a.nef":  true,
		"a.cr2":  true,
		"a.mp4":  false,
		"a.nksc": false,
		"a.txt":  false,
	}
	for name, want := range cases {
		if got := e.SupportsFile(name); got != want {
			t.Errorf("SupportsFile(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestExtractDateUnsupportedFile(t *testing.T) {
	e := NewEXIFExtractor(testLogger())
	path := filepath.Join(t.TempDir(), "video.mp4")
	if err := os.WriteFile(path, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ExtractDate(path); err == nil {
		t.Fatal("expected error for unsupported file type")
	}
}

func TestExtractDateFallsBackToModTime(t *testing.T) {
	e := NewEXIFExtractor(testLogger())
	path := filepath.Join(t.TempDir(), "noexif.jpg")
	if err := os.WriteFile(path, []byte("not a real jpeg"), 0644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2024, 3, 15, 10, 20, 30, 0, time.Local)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	ed, err := e.ExtractDate(path)
	if err != nil {
		t.Fatalf("ExtractDate() error = %v", err)
	}
	if ed.Source != DateSourceFileModTime {
		t.Fatalf("Source = %v, want %v", ed.Source, DateSourceFileModTime)
	}
	if !ed.Date.Equal(info.ModTime()) {
		t.Fatalf("Date = %v, want %v", ed.Date, info.ModTime())
	}
}

func TestExtractDateFromEXIFDateTimeOriginal(t *testing.T) {
	e := NewEXIFExtractor(testLogger())
	path := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(path, makeEXIFJPEG("2024:03:15 12:34:56"), 0644); err != nil {
		t.Fatal(err)
	}

	ed, err := e.ExtractDate(path)
	if err != nil {
		t.Fatalf("ExtractDate() error = %v", err)
	}
	if ed.Source != DateSourceEXIFDateTimeOriginal {
		t.Fatalf("Source = %v, want %v", ed.Source, DateSourceEXIFDateTimeOriginal)
	}
	want := time.Date(2024, 3, 15, 12, 34, 56, 0, time.UTC)
	if !ed.Date.Equal(want) {
		t.Fatalf("Date = %v, want %v", ed.Date, want)
	}
}

// makeEXIFJPEG builds a minimal JPEG containing one EXIF DateTimeOriginal tag.
func makeEXIFJPEG(dt string) []byte {
	tiff := []byte{'I', 'I', 0x2A, 0x00, 0x08, 0x00, 0x00, 0x00}

	// IFD0 at offset 8: one entry pointing to Exif IFD at offset 26.
	tiff = append(tiff, 0x01, 0x00)
	tiff = append(tiff, 0x69, 0x87, 0x04, 0x00, 0x01, 0x00, 0x00, 0x00, 0x1A, 0x00, 0x00, 0x00)
	tiff = append(tiff, 0x00, 0x00, 0x00, 0x00)

	// Exif IFD at offset 26: DateTimeOriginal (0x9003), ASCII, count len+1, value at offset 44.
	val := append([]byte(dt), 0)
	tiff = append(tiff, 0x01, 0x00)
	tiff = append(tiff, 0x03, 0x90, 0x02, 0x00, byte(len(val)), 0x00, 0x00, 0x00, 0x2C, 0x00, 0x00, 0x00)
	tiff = append(tiff, 0x00, 0x00, 0x00, 0x00)
	tiff = append(tiff, val...)

	app1 := append([]byte("Exif\x00\x00"), tiff...)
	out := []byte{0xFF, 0xD8, 0xFF, 0xE1}
	l := len(app1) + 2
	out = append(out, byte(l>>8), byte(l))
	out = append(out, app1...)
	out = append(out, 0xFF, 0xD9)
	return out
}

func makePaddedEXIFJPEG(dt string, pad int) []byte {
	out := []byte{0xFF, 0xD8}
	for total := 0; total < pad; {
		chunk := min(60000, pad-total)
		l := chunk + 2
		out = append(out, 0xFF, 0xE2, byte(l>>8), byte(l))
		out = append(out, make([]byte, chunk)...)
		total += chunk
	}
	inner := makeEXIFJPEG(dt)
	return append(out, inner[2:]...)
}

func makeFarOffsetTIFF(dt string, offset int) []byte {
	tiff := []byte{'I', 'I', 0x2A, 0x00, 0x08, 0x00, 0x00, 0x00}
	tiff = append(tiff, 0x01, 0x00)
	tiff = append(tiff, 0x32, 0x01, 0x02, 0x00, 20, 0x00, 0x00, 0x00,
		byte(offset), byte(offset>>8), byte(offset>>16), byte(offset>>24))
	tiff = append(tiff, 0x00, 0x00, 0x00, 0x00)
	for len(tiff) < offset {
		tiff = append(tiff, 0)
	}
	return append(tiff, append([]byte(dt), 0)...)
}

func TestExtractDateUsesFullFileFallback(t *testing.T) {
	e := NewEXIFExtractor(testLogger())
	want := time.Date(2024, 3, 15, 12, 34, 56, 0, time.UTC)

	// APP1 EXIF lies beyond the buffered prefix, so the prefix decode fails.
	jpegPath := filepath.Join(t.TempDir(), "big.jpg")
	if err := os.WriteFile(jpegPath, makePaddedEXIFJPEG("2024:03:15 12:34:56", exifPrefixSize+10000), 0644); err != nil {
		t.Fatal(err)
	}
	ed, err := e.ExtractDate(jpegPath)
	if err != nil || !ed.Date.Equal(want) || ed.Source != DateSourceEXIFDateTimeOriginal {
		t.Fatalf("large JPEG: date=%v source=%v err=%v", ed, ed.Source, err)
	}

	// TIFF DateTime value sits past the prefix; the fallback must read it.
	tiffPath := filepath.Join(t.TempDir(), "big.nef")
	if err := os.WriteFile(tiffPath, makeFarOffsetTIFF("2024:03:15 12:34:56", exifPrefixSize+1000), 0644); err != nil {
		t.Fatal(err)
	}
	ed, err = e.ExtractDate(tiffPath)
	if err != nil || !ed.Date.Equal(want) || ed.Source != DateSourceEXIFDateTime {
		t.Fatalf("far-offset TIFF: date=%v source=%v err=%v", ed, ed.Source, err)
	}
}
