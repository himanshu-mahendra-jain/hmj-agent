package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"hmj-agent/v2/internal/chat"
	"hmj-agent/v2/internal/config"
	"hmj-agent/v2/internal/session"
	"hmj-agent/v2/internal/terminal"
	"hmj-agent/v2/internal/terminal/theme"
	"hmj-agent/v2/internal/tools"
)

func TestCompareHealthResultsOrder(t *testing.T) {
	r := func(prov, model string, status chat.HealthStatus, ms int) chat.ModelHealthResult {
		return chat.ModelHealthResult{
			Ref:     config.ModelRef{Provider: prov, Model: model},
			Status:  status,
			Latency: time.Duration(ms) * time.Millisecond,
		}
	}
	results := []chat.ModelHealthResult{
		r("z", "m", chat.StatusFailed, 5),
		r("b", "slow", chat.StatusHealthy, 300),
		r("a", "tieB", chat.StatusHealthy, 100),
		r("a", "tieA", chat.StatusHealthy, 100),
		r("m", "x", chat.StatusAuthError, 0),
		r("b", "fast", chat.StatusHealthy, 10),
		r("a", "y", chat.StatusTimeout, 9000),
		r("a", "x", chat.StatusRateLimited, 1),
	}
	slices.SortFunc(results, compareHealthResults)
	var got []string
	for _, x := range results {
		got = append(got, x.Ref.Provider+"/"+x.Ref.Model)
	}
	want := []string{"b/fast", "a/tieA", "a/tieB", "b/slow", "a/x", "a/y", "m/x", "z/m"}
	if !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	if compareHealthResults(results[0], results[0]) != 0 {
		t.Error("a result must compare equal to itself")
	}
	if compareHealthResults(r("a", "m", chat.StatusHealthy, 1), r("a", "m", chat.StatusFailed, 1)) != -1 ||
		compareHealthResults(r("a", "m", chat.StatusFailed, 1), r("a", "m", chat.StatusHealthy, 1)) != 1 {
		t.Error("healthy must sort before non-healthy in both argument orders")
	}
}

func TestHealthLabels(t *testing.T) {
	defer theme.SetAccessibility(false)
	statuses := []struct {
		status          chat.HealthStatus
		plain, accessib string
	}{
		{chat.StatusHealthy, "✔ OK", "[OK] OK"},
		{chat.StatusAuthError, "✗ AUTH", "[ERROR] AUTH"},
		{chat.StatusRateLimited, "⚠ RATE", "[WARN] RATE"},
		{chat.StatusTimeout, "⚠ TIMEOUT", "[WARN] TIMEOUT"},
		{chat.StatusFailed, "✗ FAIL", "[ERROR] FAIL"},
		{chat.HealthStatus("???"), "✗ FAIL", "[ERROR] FAIL"},
	}
	for _, accessible := range []bool{false, true} {
		theme.SetAccessibility(accessible)
		for _, tc := range statuses {
			want := tc.plain
			if accessible {
				want = tc.accessib
			}
			if got := healthStatusLabel(tc.status); got != want {
				t.Errorf("accessible=%v healthStatusLabel(%q) = %q, want %q", accessible, tc.status, got, want)
			}
		}
		badge := map[string][2]string{
			"all":  {"✔ health:", "[OK] health:"},
			"some": {"⚠ health:", "[WARN] health:"},
			"none": {"✗ health:", "[ERROR] health:"},
		}
		idx := 0
		if accessible {
			idx = 1
		}
		for name, args := range map[string][2]int{"all": {3, 3}, "some": {2, 3}, "none": {0, 3}} {
			if got := healthSummaryBadge(args[0], args[1]); got != badge[name][idx] {
				t.Errorf("accessible=%v badge(%d,%d) = %q, want %q", accessible, args[0], args[1], got, badge[name][idx])
			}
		}
		if got := healthSummaryBadge(0, 0); got != badge["all"][idx] {
			t.Errorf("no models at all counts as healthy, got %q", got)
		}
	}
}

func TestHealthDetailsAndLatencyLabels(t *testing.T) {
	long := strings.Repeat("e", 61)
	exact := strings.Repeat("e", 60)
	cjk := strings.Repeat("日", 70)
	tests := []struct {
		name string
		r    chat.ModelHealthResult
		want string
	}{
		{"healthy ignores details", chat.ModelHealthResult{Status: chat.StatusHealthy, Details: "whatever"}, "healthy"},
		{"short details kept", chat.ModelHealthResult{Status: chat.StatusFailed, Details: "HTTP 500"}, "HTTP 500"},
		{"exactly 60 runes kept", chat.ModelHealthResult{Status: chat.StatusFailed, Details: exact}, exact},
		{"61 runes truncated", chat.ModelHealthResult{Status: chat.StatusFailed, Details: long}, strings.Repeat("e", 57) + "..."},
		{"truncates by rune not byte", chat.ModelHealthResult{Status: chat.StatusAuthError, Details: cjk}, strings.Repeat("日", 57) + "..."},
		{"empty details", chat.ModelHealthResult{Status: chat.StatusTimeout}, ""},
		{"escapes and line breaks dropped", chat.ModelHealthResult{Status: chat.StatusFailed, Details: "HTTP 500:\x1b]52;c;eA==\x07 bad\n\x1b[2Jgateway"}, "HTTP 500: bad gateway"},
	}
	for _, tc := range tests {
		if got := healthDetailsLabel(tc.r); got != tc.want {
			t.Errorf("%s: healthDetailsLabel = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := healthLatencyLabel(chat.ModelHealthResult{Status: chat.StatusHealthy, Latency: 1234 * time.Millisecond}); got != "1234ms" {
		t.Errorf("latency label = %q", got)
	}
	if got := healthLatencyLabel(chat.ModelHealthResult{Status: chat.StatusTimeout, Latency: time.Second}); got != "—" {
		t.Errorf("timeout latency = %q, want a dash", got)
	}
	if got := healthLatencyLabel(chat.ModelHealthResult{Status: chat.StatusFailed}); got != "—" {
		t.Errorf("zero latency = %q, want a dash", got)
	}
}

func newResumeManager(t *testing.T, names ...string) (*session.SessionManager, string) {
	t.Helper()
	path := t.TempDir()
	model := config.ModelRef{Provider: "p", Model: "m"}
	sm := session.LoadSessionManager(path, model)
	sm.Rename(sm.ActiveID, names[0])
	for _, n := range names[1:] {
		newConversation(t, sm, n)
	}
	if err := sm.Save(); err != nil {
		t.Fatal(err)
	}
	return sm, path
}

func TestResumeCallbacksRename(t *testing.T) {
	sm, path := newResumeManager(t, "first", "second")
	var msgs []string
	cb := resumeCallbacks(sm, &msgs)
	target := terminal.SelectItem{ID: "2"}

	label, err := cb.OnRename(target, "  renamed  ")
	if err != nil {
		t.Fatal(err)
	}
	if sm.Conversations["2"].Name != "renamed" {
		t.Errorf("name = %q, want trimmed 'renamed'", sm.Conversations["2"].Name)
	}
	if !strings.Contains(label, "[2] renamed (0 user messages, model: p/m)") {
		t.Errorf("label = %q", label)
	}
	if !slices.Equal(msgs, []string{"renamed conversation to:   renamed  "}) {
		t.Errorf("msgs = %q", msgs)
	}
	if reloaded := session.LoadSessionManager(path, config.ModelRef{}); reloaded.Conversations["2"].Name != "renamed" {
		t.Error("rename was not saved to disk")
	}

	msgs = nil
	if _, err := cb.OnRename(target, "   "); err == nil {
		t.Error("blank name must be rejected")
	}
	if _, err := cb.OnRename(terminal.SelectItem{ID: "nope"}, "x"); err == nil {
		t.Error("unknown conversation must be rejected")
	}
	if len(msgs) != 0 || sm.Conversations["2"].Name != "renamed" {
		t.Errorf("failed renames changed state: msgs=%v name=%q", msgs, sm.Conversations["2"].Name)
	}
}

// TestResumeConfirmationCountsTypedPrompts checks the line printed for a resumed conversation:
// it counts the prompts the user typed and words a count of one as one message.
func TestResumeConfirmationCountsTypedPrompts(t *testing.T) {
	conv := &session.Conversation{ID: "7", Name: "notes", Model: config.ModelRef{Provider: "p", Model: "m"}}
	for _, tc := range []struct {
		prompts int
		want    string
	}{{0, "(id: 7, 0 user messages) model: p/m"}, {1, "(id: 7, 1 user message) model: p/m"}, {2, "(id: 7, 2 user messages) model: p/m"}} {
		conv.Messages = nil
		for range tc.prompts {
			conv.Messages = append(conv.Messages, chat.Message{Role: "user", Content: "hi"}, chat.Message{Role: "assistant", Content: "hello"})
		}
		out := theme.StripANSI(captureOutput(t, func() { printResumedConversation(conv) }))
		if !strings.Contains(out, "resumed conversation notes "+tc.want) {
			t.Errorf("%d prompts: printed %q, want %q in it", tc.prompts, out, tc.want)
		}
	}
}

func TestResumeCallbacksDelete(t *testing.T) {
	t.Run("inactive conversation", func(t *testing.T) {
		sm, path := newResumeManager(t, "first", "second", "third")
		active := sm.ActiveID
		var msgs []string
		cb := resumeCallbacks(sm, &msgs)
		if err := cb.OnDelete(terminal.SelectItem{ID: "2"}); err != nil {
			t.Fatal(err)
		}
		if _, ok := sm.Conversations["2"]; ok || len(sm.Conversations) != 2 || sm.ActiveID != active {
			t.Errorf("conversations=%v active=%s (was %s)", sm.Conversations, sm.ActiveID, active)
		}
		if !slices.Equal(msgs, []string{"deleted conversation: second"}) {
			t.Errorf("msgs = %q", msgs)
		}
		if reloaded := session.LoadSessionManager(path, config.ModelRef{}); len(reloaded.Conversations) != 2 {
			t.Errorf("deletion not saved: %d conversations on disk", len(reloaded.Conversations))
		}
	})
	t.Run("the conversation's background jobs are stopped", func(t *testing.T) {
		sm, _ := newResumeManager(t, "first", "second")
		scratch := sm.Conversations["1"].ScratchDir
		pidFile := filepath.Join(t.TempDir(), "pid")
		_, err := (&tools.RunCommandTool{}).Execute(tools.WithScratchDir(context.Background(), scratch),
			`{"background":true,"command":"sleep 60 & echo $! > `+pidFile+`; wait"}`)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tools.Jobs.DropOwner(scratch) })
		var pid int
		for range 500 {
			if data, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(data), "\n") {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if pid == 0 || syscall.Kill(pid, 0) != nil {
			t.Fatalf("the background job did not start (pid %d)", pid)
		}

		var msgs []string
		if err := resumeCallbacks(sm, &msgs).OnDelete(terminal.SelectItem{ID: "1"}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(msgs, []string{"deleted conversation: first (stopped its background job)"}) {
			t.Errorf("msgs = %q", msgs)
		}
		for range 500 {
			if syscall.Kill(pid, 0) != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if syscall.Kill(pid, 0) == nil {
			t.Errorf("the deleted conversation's job (pid %d) is still running", pid)
		}
		if n := tools.Jobs.Running(scratch); n != 0 || len(tools.Jobs.TakeFinished(scratch)) != 0 {
			t.Errorf("the deleted conversation still has jobs: %d running", n)
		}
	})
	t.Run("active conversation moves the active pointer", func(t *testing.T) {
		sm, _ := newResumeManager(t, "first", "second")
		if sm.ActiveID != "2" {
			t.Fatalf("expected the newest conversation to be active, got %s", sm.ActiveID)
		}
		var msgs []string
		if err := resumeCallbacks(sm, &msgs).OnDelete(terminal.SelectItem{ID: "2"}); err != nil {
			t.Fatal(err)
		}
		if sm.ActiveID != "1" || sm.Active().Name != "first" {
			t.Errorf("active = %s %q, want the remaining conversation", sm.ActiveID, sm.Active().Name)
		}
	})
	t.Run("deleting the only conversation creates a fresh one", func(t *testing.T) {
		sm, _ := newResumeManager(t, "only")
		var msgs []string
		if err := resumeCallbacks(sm, &msgs).OnDelete(terminal.SelectItem{ID: sm.ActiveID}); err != nil {
			t.Fatal(err)
		}
		if len(sm.Conversations) != 1 || sm.Active() == nil || sm.Active().Name != "default" {
			t.Errorf("conversations=%v active=%q", sm.Conversations, sm.ActiveID)
		}
		if !slices.Equal(msgs, []string{"deleted conversation: only"}) {
			t.Errorf("msgs = %q", msgs)
		}
	})
	t.Run("unknown conversation", func(t *testing.T) {
		sm, _ := newResumeManager(t, "first")
		var msgs []string
		if err := resumeCallbacks(sm, &msgs).OnDelete(terminal.SelectItem{ID: "zzz"}); err == nil {
			t.Error("expected an error for an unknown conversation")
		}
		if len(msgs) != 0 || len(sm.Conversations) != 1 {
			t.Errorf("state changed: msgs=%v conversations=%d", msgs, len(sm.Conversations))
		}
	})
}

// newConversation starts a conversation with sm.New, which must succeed, and returns it.
func newConversation(t testing.TB, sm *session.SessionManager, name string) *session.Conversation {
	t.Helper()
	conv, err := sm.New(name)
	if err != nil {
		t.Fatal(err)
	}
	return conv
}
