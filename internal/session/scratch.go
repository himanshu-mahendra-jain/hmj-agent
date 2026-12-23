package session

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hmj-agent/v2/internal/logging"
)

// A scratch directory contains one conversation's temporary files: logs, saved command output,
// copies of files and throwaway scripts, which would otherwise go to /tmp under names that other
// sessions reuse, or into the project. Tests lower these limits.
var (
	// scratchMaxIdle is how long a scratch directory is kept after its last change.
	scratchMaxIdle = 7 * 24 * time.Hour
	// orphanScratchMaxIdle is how long the directory of a deleted conversation is kept: another
	// hmj may be creating a conversation, whose file is not there yet.
	orphanScratchMaxIdle = time.Hour
)

// ScratchPrompt is the system prompt's paragraph naming the conversation's scratch directory.
func ScratchPrompt(dir string) string {
	// A path with bytes that are not UTF-8 would keep the conversation from being sent and saved.
	return strings.ToValidUTF8(fmt.Sprintf("\n\nYour scratch directory for this conversation is %s (also $HMJ_SCRATCH in run_command). "+
		"Put temporary files there, such as logs, saved command output, copies of files and throwaway scripts, "+
		"not in /tmp or the project. It is kept while the conversation exists, until 7 days after its last change. "+
		"When you tell the user about a file there, give its full path: $HMJ_SCRATCH is not set in the user's shell.", dir), "\uFFFD")
}

// scratchRoot returns the directory that contains the conversations' scratch directories, next to
// the conversation files, or "" when the conversations are not saved.
func (sm *SessionManager) scratchRoot() string {
	if sm.dir == "" {
		return ""
	}
	return filepath.Join(sm.dir, "scratch")
}

// attachFiles sets conv's scratch directory and history file from the session directory.
func (sm *SessionManager) attachFiles(conv *Conversation) {
	conv.ScratchDir = ""
	if root := sm.scratchRoot(); root != "" {
		conv.ScratchDir = filepath.Join(root, conv.ID)
	}
	conv.HistoryPath = sm.historyPath(conv.ID)
}

// orphans returns a function that reports whether conversation id was deleted, so that what is
// left of it can be removed. A conversation that could not be loaded was not: it still has its
// file, or a damaged copy that was set aside for recovery. One that another hmj has locked is
// being created. When the conversations cannot be listed, nothing counts as deleted.
func (sm *SessionManager) orphans() func(id string) bool {
	entries, err := os.ReadDir(sm.conversationsDir())
	if err != nil {
		logging.L().Warn("conversations not listed; files of deleted ones kept", "error", err.Error())
		return func(string) bool { return false }
	}
	present := make(map[string]bool, len(entries))
	for _, e := range entries {
		if id, _, damaged := strings.Cut(e.Name(), ".json.corrupt."); damaged {
			present[id] = true
		} else if id, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			present[id] = true
		}
	}
	return func(id string) bool {
		if present[id] || sm.Conversations[id] != nil {
			return false
		}
		_, locked := lockedElsewhere(sm.lockPath(id))
		return !locked
	}
}

// pruneScratch removes the scratch directories not changed for scratchMaxIdle, unless another hmj
// has the conversation open, and those of deleted conversations (orphan reports which those are)
// once orphanScratchMaxIdle has passed.
func (sm *SessionManager) pruneScratch(orphan func(id string) bool) {
	root := sm.scratchRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	now := time.Now()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		changed, err := lastChange(dir)
		if err != nil {
			logging.L().Warn("scratch directory unreadable, kept", "dir", dir, "error", err.Error())
			continue
		}
		idle := now.Sub(changed)
		if idle > scratchMaxIdle && sm.openElsewhereLocked(e.Name()) {
			continue
		}
		if idle > scratchMaxIdle || idle > orphanScratchMaxIdle && orphan(e.Name()) {
			if err := os.RemoveAll(dir); err != nil {
				logging.L().Warn("idle scratch directory not removed", "dir", dir, "error", err.Error())
			}
		}
	}
}

// lastChange returns the newest modification time of dir and everything in it. Entries that
// cannot be read are passed over; dir itself not being readable is an error, since its age
// is then unknown.
func lastChange(dir string) (time.Time, error) {
	var newest time.Time
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir {
				return err
			}
			return nil
		}
		if info, err := d.Info(); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	return newest, err
}
