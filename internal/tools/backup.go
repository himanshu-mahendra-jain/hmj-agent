package tools

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"hmj-agent/v2/internal/logging"
)

const (
	// maxBackups and maxBackupBytes bound the backup directory; the oldest
	// backups are removed first.
	maxBackups     = 200
	maxBackupBytes = 256 * 1024 * 1024
	// maxBackupNameBytes keeps backup file names under the 255-byte limit.
	maxBackupNameBytes = 200
)

var (
	backupMu  sync.Mutex
	backupDir string
)

// SetBackupDir makes edit_file and write_file save a copy of a file's previous content
// in dir before changing it. An empty dir turns backups off, which is the default.
func SetBackupDir(dir string) {
	backupMu.Lock()
	defer backupMu.Unlock()
	backupDir = dir
}

// backupFile saves old, the current content of absPath, to the backup directory. It returns a
// note for the tool result when the backup could not be saved; the edit goes ahead regardless.
func backupFile(absPath string, old []byte) string {
	return backupNote(func() error { return writeBackup(absPath, bytes.NewReader(old)) })
}

// backupFileOnDisk does what backupFile does with the content absPath has on disk, without
// reading it into memory. A file over maxBackupBytes is not backed up, since pruning would remove
// its backup at once, and every other one with it.
func backupFileOnDisk(absPath string) string {
	return backupNote(func() error {
		f, err := os.Open(absPath)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if info.Size() > maxBackupBytes {
			return errors.New("the file was over 256MB")
		}
		return writeBackup(absPath, f)
	})
}

// backupNote runs save, unless backups are off, and returns the note for its failure.
func backupNote(save func() error) string {
	backupMu.Lock()
	defer backupMu.Unlock()
	if backupDir == "" {
		return ""
	}
	if err := save(); err != nil {
		return fmt.Sprintf("\n\n[warning: no backup of the previous content was saved: %v]", err)
	}
	return ""
}

// writeBackup writes what old reads to a file in the backup directory. The name is a timestamp
// followed by absPath with "/" written as "%", so backups sort oldest first and name the file
// they came from. A backup that cannot be written in full is removed.
func writeBackup(absPath string, old io.Reader) error {
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return err
	}
	encoded := strings.ReplaceAll(strings.TrimPrefix(absPath, "/"), "/", "%")
	if len(encoded) > maxBackupNameBytes {
		encoded = encoded[len(encoded)-maxBackupNameBytes:] // keep the file name end
		for encoded != "" && !utf8.RuneStart(encoded[0]) {
			encoded = encoded[1:] // the rest of a character the cut went through
		}
	}
	path := filepath.Join(backupDir, time.Now().Format("20060102-150405.000000")+"_"+encoded)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, old)
	if err = cmp.Or(err, f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	pruneDir(backupDir, maxBackups, maxBackupBytes)
	return nil
}

// pruneDir removes the oldest files of dir beyond maxFiles files or maxBytes in total. File
// names must start with a timestamp, so they sort by age. Failures are ignored: an
// oversized directory only costs disk space.
func pruneDir(dir string, maxFiles int, maxBytes int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(b.Name(), a.Name()) })
	files, total := 0, int64(0)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		files++
		total += info.Size()
		if files > maxFiles || total > maxBytes {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				logging.L().Warn("old backup not removed", "file", e.Name(), "error", err.Error())
			}
		}
	}
}
