# PhotoSorter

A command-line tool that organizes photos into a date-based folder structure (`YYYY/MM/DD`) using EXIF metadata, falling back to file modification time when EXIF is missing.

## Features

- Extracts dates from EXIF (`DateTimeOriginal`, `DateTimeDigitized`, `DateTime`), falls back to file modification time
- Supports JPEG, PNG, TIFF and RAW formats (NEF, CR2, ARW, DNG, RAW)
- Move or copy files
- Configurable duplicate handling: `rename`, `skip`, `overwrite`
- Skips already-organized date folders
- `top_level_only` mode: process only loose files in the source directory, leaving subfolders untouched
- Optional cross-volume move fallback (copy + remove)
- Optional archiving of finished months (`YYYY/MM` -> `YYYY/MM.zip`)
- Dry-run mode, file logging with rotation

## Installation

Requires Go 1.26+.

```bash
go build -o photo-sorter ./cmd/photo-sorter
```

## Usage

```bash
photo-sorter [flags]                 # organize files (config-based)
photo-sorter scan [directory]        # dry-run scan
photo-sorter test-exif <file>        # check which date/source is extracted
```

### Flags

| Flag | Description |
|------|-------------|
| `--config <path>` | Config file path (default: `./config.yaml`, `~/.photo-sorter/config.yaml`, `/etc/photo-sorter/config.yaml`) |
| `--source <dir>` | Override source directory |
| `--target <dir>` | Override target directory |
| `--dry-run` | Simulate without changing files |
| `--top-level` | Only process files directly in the source directory |
| `--verbose` | Debug logging |
| `--quiet` | Errors only |

## Configuration

See `config.example.yaml`. Key options:

- `processing.move_files` — move (`true`) or copy (`false`)
- `processing.duplicate_handling` — `rename`, `skip`, `overwrite`
- `processing.skip_organized` — skip folders that already match the date format
- `processing.top_level_only` — ignore subdirectories (e.g. only sort loose files in the library root)
- `processing.archive_finished_months` — zip each past `YYYY/MM` folder into `YYYY/MM.zip` on run (verified via CRC before the folder is removed)
- `date_format` — Go time layout, e.g. `2006/01/02`

## Date extraction

1. EXIF `DateTimeOriginal`
2. EXIF `DateTimeDigitized`
3. EXIF `DateTime`
4. File modification time (reported separately in statistics as `From ModTime`)

## Safety

- A race-free duplicate check ensures two files with the same name never overwrite each other under `rename`
- Moves across volumes fall back to copy + remove, preserving modification time
- Archiving writes to a `.tmp` file, verifies CRCs, and only then removes the source folder

## Development

```bash
go test ./...
go vet ./...
```
