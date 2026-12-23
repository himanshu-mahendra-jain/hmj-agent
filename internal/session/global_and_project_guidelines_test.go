package session_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hmj-agent/v2/internal/session"
)

// setHome gives the test an empty home directory, so the ~/.claude/CLAUDE.md of the user who runs
// the tests is not read, and returns its .claude directory.
func setHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// writeGuidelines writes files, named by their keys, into dir.
func writeGuidelines(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestProjectGuidelineFileOrder checks that a project's AGENTS.md is read before its CLAUDE.md, and
// its CLAUDE.md before its README.md, and that only one of them is sent.
func TestProjectGuidelineFileOrder(t *testing.T) {
	setHome(t)
	for _, tc := range []struct {
		files map[string]string
		want  string
	}{
		{map[string]string{"AGENTS.md": "agents rules", "CLAUDE.md": "claude rules", "README.md": "readme text"}, "(AGENTS.md)\n\nagents rules"},
		{map[string]string{"CLAUDE.md": "claude rules", "README.md": "readme text"}, "(CLAUDE.md)\n\nclaude rules"},
		{map[string]string{"AGENTS.md": " \n", "CLAUDE.md": "claude rules"}, "(CLAUDE.md)\n\nclaude rules"},
		{map[string]string{"README.md": "readme text"}, "(README.md)\n\nreadme text"},
	} {
		dir := t.TempDir()
		writeGuidelines(t, dir, tc.files)
		want := session.DefaultSystemPrompt + "\n\n---\n# Project Context & Guidelines " + tc.want
		if got := session.LoadSystemPrompt(dir); got != want {
			t.Errorf("%v: guidelines = %q, want %q", tc.files, strings.TrimPrefix(got, session.DefaultSystemPrompt), tc.want)
		}
	}
}

// TestGlobalGuidelines checks that ~/.claude/CLAUDE.md, and no other file there, is sent before the
// project's guidelines, also in a project without any, and that an edit to it is picked up.
func TestGlobalGuidelines(t *testing.T) {
	global, project := setHome(t), t.TempDir()
	writeGuidelines(t, global, map[string]string{"AGENTS.md": "not read", "README.md": "not read"})
	if got := session.LoadSystemPrompt(project); got != session.DefaultSystemPrompt {
		t.Errorf("without a global CLAUDE.md: guidelines = %q, want none", strings.TrimPrefix(got, session.DefaultSystemPrompt))
	}

	writeGuidelines(t, global, map[string]string{"CLAUDE.md": "global rules"})
	got := session.LoadSystemPrompt(project)
	if !strings.Contains(got, "# Global Guidelines ("+filepath.Join(global, "CLAUDE.md")+")") || !strings.HasSuffix(got, "global rules") {
		t.Errorf("without project guidelines: prompt ends with %q", strings.TrimPrefix(got, session.DefaultSystemPrompt))
	}

	writeGuidelines(t, project, map[string]string{"CLAUDE.md": "project rules"})
	got = session.LoadSystemPrompt(project)
	if g, p := strings.Index(got, "global rules"), strings.Index(got, "project rules"); g < 0 || p < g {
		t.Errorf("global guidelines at %d and the project's at %d, want both, the global ones first", g, p)
	}

	writeGuidelines(t, global, map[string]string{"CLAUDE.md": "global rules with one more"})
	if got := session.LoadSystemPrompt(project); !strings.Contains(got, "global rules with one more") {
		t.Error("an edit to the global guidelines is not picked up")
	}
	if got := session.LoadSystemPrompt(""); !strings.HasSuffix(got, "global rules with one more") {
		t.Error("the global guidelines are missing when there is no project")
	}
}

// TestLongGuidelinesAreSentWhole checks that guideline files of many lines are not cut.
func TestLongGuidelinesAreSentWhole(t *testing.T) {
	global, project := setHome(t), t.TempDir()
	long := strings.Repeat("a rule\n", 1000)
	writeGuidelines(t, global, map[string]string{"CLAUDE.md": long + "last global rule"})
	writeGuidelines(t, project, map[string]string{"README.md": long + "last project rule"})
	got := session.LoadSystemPrompt(project)
	if strings.Count(got, "a rule\n") != 2000 || !strings.Contains(got, "last global rule") || !strings.HasSuffix(got, "last project rule") {
		t.Errorf("the prompt has %d of 2000 rules and ends with %q", strings.Count(got, "a rule\n"), got[len(got)-20:])
	}
}

// TestSameGuidelineFileIsSentOnce checks that a file that is both the global and the project's is
// sent once, as the project's: when hmj runs in ~/.claude, and when one file links to the other.
func TestSameGuidelineFileIsSentOnce(t *testing.T) {
	global := setHome(t)
	writeGuidelines(t, global, map[string]string{"CLAUDE.md": "shared rules"})
	linked := t.TempDir()
	if err := os.Symlink(filepath.Join(global, "CLAUDE.md"), filepath.Join(linked, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{global, linked} {
		got := session.LoadSystemPrompt(project)
		if strings.Count(got, "shared rules") != 1 || strings.Contains(got, "# Global Guidelines") {
			t.Errorf("guidelines = %q, want them once, as the project's", strings.TrimPrefix(got, session.DefaultSystemPrompt))
		}
	}
}

// TestDefaultSystemPromptLeavesGuidelineLengthToTheUser checks that the prompt has no rule about
// the length of a project's README.md or AGENTS.md, which belongs in the user's own guidelines.
func TestDefaultSystemPromptLeavesGuidelineLengthToTheUser(t *testing.T) {
	for _, unwanted := range []string{"160 lines", "README.md", "AGENTS.md"} {
		if strings.Contains(session.DefaultSystemPrompt, unwanted) {
			t.Errorf("DefaultSystemPrompt mentions %q", unwanted)
		}
	}
}
