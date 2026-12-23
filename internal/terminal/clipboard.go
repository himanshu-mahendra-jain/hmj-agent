package terminal

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"hmj-agent/v2/internal/terminal/theme"
)

const maxOSC52Bytes = 100 * 1024

// clipboardCommandTimeout bounds the desktop's clipboard command, which never ends when its
// display server does not answer. Tests lower it.
var clipboardCommandTimeout = 2 * time.Second

// CopyToClipboard copies text to the system clipboard with an OSC 52 escape sequence and
// with the desktop's clipboard command. It returns an error when neither accepted the text,
// so callers never report a false success. Escape sequences and control characters are
// removed first: pasted into a shell, an ESC [201~ in the model's text would end the
// bracketed paste and run what follows as typed.
func CopyToClipboard(text string) error {
	text = theme.StripControls(text)
	var (
		osc52Sent  bool
		osc52Skips []string
	)

	// OSC 52 is written only to a terminal and only for text within the size limit. In a
	// pipe the sequence would become part of the output, and a large one can freeze a
	// terminal.
	switch {
	case !theme.IsTerminal(os.Stdout.Fd()):
		osc52Skips = append(osc52Skips, "stdout is not a terminal")
	case len(text) > maxOSC52Bytes:
		osc52Skips = append(osc52Skips, fmt.Sprintf("text exceeds the %dKB OSC 52 limit", maxOSC52Bytes/1024))
	default:
		encoded := base64.StdEncoding.EncodeToString([]byte(text))
		osc52 := fmt.Sprintf("\x1b]52;c;%s\x07", encoded)
		if _, err := os.Stdout.WriteString(osc52); err != nil {
			osc52Skips = append(osc52Skips, fmt.Sprintf("OSC 52 write failed: %v", err))
		} else {
			osc52Sent = true
		}
	}

	// The desktop's clipboard command is tried as well: wl-copy on Wayland, xclip or xsel
	// on X11.
	ctx, cancel := context.WithTimeout(context.Background(), clipboardCommandTimeout)
	defer cancel()
	var cmd *exec.Cmd
	wayland, x11 := os.Getenv("WAYLAND_DISPLAY") != "", os.Getenv("DISPLAY") != ""
	if wayland {
		if path, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.CommandContext(ctx, path)
		}
	}
	if cmd == nil && x11 {
		if path, err := exec.LookPath("xclip"); err == nil {
			cmd = exec.CommandContext(ctx, path, "-selection", "clipboard")
		} else if path, err := exec.LookPath("xsel"); err == nil {
			cmd = exec.CommandContext(ctx, path, "-b", "-i")
		}
	}

	if cmd != nil {
		cmd.Stdin = strings.NewReader(text)
		cmd.WaitDelay = time.Second
		nativeErr := cmd.Run()
		if nativeErr != nil && ctx.Err() != nil {
			nativeErr = fmt.Errorf("%s did not finish within %s", filepath.Base(cmd.Path), clipboardCommandTimeout)
		}
		if nativeErr == nil {
			return nil
		}
		// A failing clipboard command must not hide a successful OSC 52 copy: the display
		// server it needs may be gone, as in a tmux session that outlived its desktop, while
		// the OSC 52 sequence has already reached the user's terminal.
		if osc52Sent {
			return nil
		}
		return fmt.Errorf("native clipboard command failed: %w", nativeErr)
	}

	if osc52Sent {
		return nil
	}
	why := "no native clipboard utility (wl-copy, xclip, xsel) found"
	if !wayland && !x11 {
		why = "no desktop to copy to (neither WAYLAND_DISPLAY nor DISPLAY is set)"
	}
	return fmt.Errorf("clipboard unavailable: %s and %s", strings.Join(osc52Skips, "; "), why)
}
