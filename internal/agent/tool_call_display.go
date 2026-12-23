package agent

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"hmj-agent/v2/internal/chat"
	"hmj-agent/v2/internal/diff"
	"hmj-agent/v2/internal/session"
	"hmj-agent/v2/internal/terminal"
	"hmj-agent/v2/internal/terminal/theme"
	"hmj-agent/v2/internal/tools"
	"os"
	"strings"
	"time"
)

// PrintConversationHistory prints the transcript of a resumed conversation in the order a turn
// prints it: the model's text, then each tool call with its result. A compaction is shown as a
// notice, followed by its summary when the provider's summary can be read.
func PrintConversationHistory(conv *session.Conversation) {
	// The latest step's calls by ID. Steps are kept apart because where a provider sends no IDs,
	// each step numbers its calls from call_1.
	var calls map[string]chat.ToolCall

	var printedAny bool
	var lastRole string
	for i, m := range conv.Messages {
		switch m.Role {
		case "system":
			continue
		case "user":
			// hmj wrote it after compacting mid-turn, which the compaction line already says.
			if m.Content == session.ContinueAfterCompaction {
				continue
			}
			// As in a turn, the prompt is printed first and then the first line of each job
			// notice it came with. A notice prints its own blank line.
			notices, input := session.SplitJobNotices(m.Content)
			if input != "" {
				if lastRole != "" && lastRole != "user" {
					fmt.Println()
				}
				fmt.Printf("%s %s %s\n", theme.Prompt(">"), theme.User("you:"), theme.Text(theme.Sanitize(input)))
			}
			if len(notices) > 0 {
				fmt.Println()
				printJobNotices(notices)
			}
			lastRole = "user"
			printedAny = true
		case "assistant":
			if b := m.CompactionBlock(); b != nil {
				fmt.Println(theme.Muted("[the earlier conversation was compacted]"))
				if summary := b.ReadableSummary(); summary != "" {
					fmt.Printf("\n%s\n", theme.Muted(theme.Sanitize(summary)))
				}
				lastRole = "assistant"
				printedAny = true
				continue
			}
			if m.Content != "" {
				fmt.Printf("\n%s\n", terminal.RenderMarkdown(theme.Sanitize(m.Content)))
			}
			// A call is printed with its result, in the order it ran. A call that never got a
			// result is printed here.
			calls = make(map[string]chat.ToolCall, len(m.ToolCalls))
			answered := make(map[string]bool, len(m.ToolCalls))
			for _, result := range conv.Messages[i+1:] {
				if result.Role != "tool" {
					break
				}
				answered[result.ToolCallID] = true
			}
			for _, tc := range m.ToolCalls {
				calls[tc.ID] = tc
				if !answered[tc.ID] && !quietTools[tc.Function.Name] {
					printResumedToolCall(tc)
				}
			}
			lastRole = "assistant"
			printedAny = true
		case "tool":
			tc := calls[m.ToolCallID]
			// Jobs that finished while the tool ran are told after its result, as in the turn.
			output, notices := session.SplitTrailingJobNotices(m.Content)
			if quietTools[tc.Function.Name] {
				printQuietToolResult(tc.Function.Name, tc.Function.Arguments, output, m.IsError, len(m.Images) > 0, 0)
			} else {
				printResumedToolCall(tc)
				printExpandedToolResult(tc.Function.Name, output, m.IsError)
			}
			printJobNotices(notices)
			lastRole = "tool"
			printedAny = true
		}
	}
	if printedAny {
		fmt.Println()
	}
	printLostJobs(conv)
}

// printLostJobs tells the user of a resumed conversation's jobs whose end the model never
// heard of, which it is told of with the next message.
func printLostJobs(conv *session.Conversation) {
	lost := tools.Jobs.LostJobs(conv.ScratchDir, conv.Messages)
	if len(lost) == 0 {
		return
	}
	ids := make([]string, len(lost))
	for i, id := range lost {
		ids[i] = fmt.Sprint(id)
	}
	what := "background job " + ids[0] + " never reported its end"
	if len(ids) > 1 {
		what = "background jobs " + strings.Join(ids, ", ") + " never reported their end"
	}
	fmt.Printf("%s\n\n", theme.Info("["+what+", as hmj stopped first; the model hears of it with your next message]"))
}

// printResumedToolCall prints a non-quiet tool call of a resumed transcript. The files it
// changed have changed since, so a write_file call shows no diff and an edit_file call shows
// its old and new text.
func printResumedToolCall(tc chat.ToolCall) {
	switch tc.Function.Name {
	case "":
		// A result whose call is missing has no call line.
	case "write_file":
		fmt.Printf("\n%s\n", toolCallLine(tc.Function.Name, tc.Function.Arguments))
	case "edit_file":
		printResumedEditCall(tc.Function.Arguments)
	default:
		printExpandedToolCall(tc.Function.Name, tc.Function.Arguments)
	}
}

func printExpandedToolCall(name, argsJSON string) {
	if name == "edit_file" {
		var raw map[string]any
		if json.Unmarshal([]byte(argsJSON), &raw) == nil {
			printEditCall(argsJSON, raw)
			return
		}
	}
	fmt.Printf("\n%s\n", toolCallLine(name, argsJSON))
	if name == "write_file" {
		var in struct {
			Path    string  `json:"path"`
			Content *string `json:"content"`
		}
		// Without a content the tool refuses the call, so there is no change to show.
		if json.Unmarshal([]byte(argsJSON), &in) == nil && in.Path != "" && in.Content != nil {
			printWriteFileDiff(in.Path, *in.Content)
		}
	}
}

// printWriteFileDiff prints what a write_file call is about to change, before it runs: the
// file's content against the new content, or every line as added for a new file. A file that
// cannot be read, or is larger than what write_file may write, gets no diff.
func printWriteFileDiff(path, content string) {
	absPath, err := tools.ResolvePath(path)
	if err != nil {
		return
	}
	var d *diff.File
	info, err := os.Stat(absPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		d = diff.Text(path, "", EnsureTrailingNewline(content), diff.Options{Inline: false, MaxLines: maxDiffRows})
	case err != nil || !info.Mode().IsRegular() || info.Size() > tools.MaxWritableFileSize:
		return
	default:
		old, err := os.ReadFile(absPath)
		if err != nil {
			return
		}
		d = diff.Text(path, string(old), content, diff.Options{Inline: true, MaxLines: maxDiffRows})
	}
	if d.Empty() {
		fmt.Printf("  %s\n", theme.Muted("[no change: the file already has this content]"))
		return
	}
	printDiff(d)
}

// toolCallLine is the transcript's line for a tool call: the tool's badge and the arguments
// that say what it does.
func toolCallLine(name, argsJSON string) string {
	// Every displayed field comes from the model, so escape sequences are stripped
	// before printing: a command must not be able to redraw itself as something else.
	badge := theme.ToolBadge(theme.Sanitize(name))
	var raw map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &raw); err != nil {
		return fmt.Sprintf("%s %s %s", badge, theme.Muted("(unparseable arguments)"), theme.Muted(theme.Sanitize(argsJSON)))
	}

	// The arguments are read here for display only: a missing or non-string field is shown as an
	// empty string. The tool parses the arguments strictly when it runs, and reports what is
	// wrong with them.
	get := func(key string) string {
		s, ok := raw[key].(string)
		if !ok {
			return ""
		}
		return s
	}
	show := func(key string) string { return theme.Sanitize(get(key)) }

	switch name {
	case "read_file":
		path := show("path")
		if off, hasOff := raw["offset"]; hasOff {
			return fmt.Sprintf("%s %s %s", badge, theme.FilePath(path), theme.Muted(fmt.Sprintf("(offset: %s)", theme.Sanitize(fmt.Sprint(off)))))
		}
		return fmt.Sprintf("%s %s", badge, theme.FilePath(path))

	case "write_file":
		path, content := show("path"), get("content")
		return fmt.Sprintf("%s %s %s", badge, theme.FilePath(path), theme.Muted(fmt.Sprintf("(%d bytes)", len(content))))

	case "list_files":
		path := show("path")
		if path == "" {
			path = "."
		}
		if p := show("pattern"); p != "" {
			return fmt.Sprintf("%s %s %s", badge, theme.FilePath(path), theme.Muted("(pattern: "+p+")"))
		}
		return fmt.Sprintf("%s %s", badge, theme.FilePath(path))

	case "grep":
		var where []string
		for _, key := range []string{"path", "glob", "output_mode"} {
			if v := show(key); v != "" {
				where = append(where, key+": "+v)
			}
		}
		if len(where) > 0 {
			return fmt.Sprintf("%s %s %s", badge, theme.Info(show("pattern")), theme.Muted("("+strings.Join(where, ", ")+")"))
		}
		return fmt.Sprintf("%s %s", badge, theme.Info(show("pattern")))

	case "run_command":
		head, more := commandHead(show("command"))
		if raw["background"] == true {
			head += theme.Muted(" (background)")
		}
		if more > 0 {
			return fmt.Sprintf("%s %s\n%s", badge, theme.Info(head), theme.Muted(theme.ASCII("… ")+plural(more, "more line")))
		}
		return fmt.Sprintf("%s %s", badge, theme.Info(head))

	case "check_command":
		what := "job " + theme.Sanitize(fmt.Sprint(raw["job"]))
		if raw["stop"] == true {
			what += " (stop)"
		} else if w, ok := raw["wait_seconds"].(float64); ok && w > 0 {
			what += fmt.Sprintf(" (wait up to %ds)", int(w))
		}
		return fmt.Sprintf("%s %s", badge, theme.Info(what))

	case "web_search":
		var filters []string
		for _, f := range []struct{ key, label string }{{"allowed_domains", "only"}, {"blocked_domains", "not"}} {
			if list, ok := raw[f.key].([]any); ok && len(list) > 0 {
				names := make([]string, len(list))
				for i, d := range list {
					names[i] = theme.Sanitize(fmt.Sprint(d))
				}
				filters = append(filters, f.label+": "+strings.Join(names, ", "))
			}
		}
		if r := show("recency"); r != "" {
			filters = append(filters, "past "+r)
		}
		if len(filters) > 0 {
			return fmt.Sprintf("%s %s %s", badge, theme.Info(show("query")), theme.Muted("("+strings.Join(filters, "; ")+")"))
		}
		return fmt.Sprintf("%s %s", badge, theme.Info(show("query")))

	case "fetch_url":
		return fmt.Sprintf("%s %s", badge, theme.Info(show("url")))

	default:
		return fmt.Sprintf("%s %s", badge, theme.Muted(theme.Sanitize(argsJSON)))
	}
}

// printEditFileDiff prints an edit_file call's change as a line-numbered diff with word-level
// highlighting. When the old text cannot be located in the file (or the call is a creation),
// it falls back to simple minus/plus blocks so the user always sees what will change.
func printEditFileDiff(path, oldStr, newStr string) {
	if oldStr == "" && newStr == "" {
		return
	}

	oldText, haveOld := readFileForDiff(path)
	var d *diff.File
	if haveOld && oldStr != "" && strings.Contains(oldText, oldStr) {
		newText := strings.Replace(oldText, oldStr, newStr, 1)
		d = diff.Text(path, oldText, newText, diff.Options{Inline: true, MaxLines: maxDiffRows})
	} else if !haveOld && oldStr == "" {
		// A new file shows every line as an addition.
		d = diff.Text(path, "", EnsureTrailingNewline(newStr), diff.Options{Inline: false, MaxLines: maxDiffRows})
	}

	if d != nil && !d.Empty() {
		printDiff(d)
		return
	}

	// The path cannot be read or old_string is not in it, so the change is shown as minus and
	// plus blocks.
	printEditBlocks(oldStr, newStr)
}

// printEditCall renders an edit_file call as one diff of the whole call, worked out as the
// tool will apply it, so replace_all, ignore_whitespace and every one of several edits show.
// When that fails (the tool will report why), it falls back to printEditFileDiff for a
// single edit, or minus/plus blocks for each of several. raw is the decoded argsJSON.
func printEditCall(argsJSON string, raw map[string]any) {
	path, _ := raw["path"].(string)
	edits, _ := raw["edits"].([]any)
	printEditCallLine(path, len(edits))
	if before, after, err := tools.PreviewEdit(argsJSON); err == nil {
		if d := diff.Text(path, before, after, diff.Options{Inline: true, MaxLines: maxDiffRows}); !d.Empty() {
			printDiff(d)
			return
		}
	}
	if len(edits) == 0 {
		if oldStr, newStr, ok := editTexts(raw); ok {
			printEditFileDiff(path, oldStr, newStr)
		}
		return
	}
	printEachEditBlocks(edits)
}

// editTexts returns the texts of one replacement in an edit_file call's arguments. It is not ok
// without a new_string: the tool refuses such an edit, and showing it would look like a deletion.
func editTexts(edit map[string]any) (oldStr, newStr string, ok bool) {
	oldStr, _ = edit["old_string"].(string)
	newStr, ok = edit["new_string"].(string)
	return oldStr, newStr, ok
}

// printResumedEditCall renders an edit_file call of a resumed transcript from its arguments
// alone, as minus/plus blocks: the file has changed since, so a diff against it would be wrong.
func printResumedEditCall(argsJSON string) {
	var raw map[string]any
	if json.Unmarshal([]byte(argsJSON), &raw) != nil {
		fmt.Printf("\n%s\n", toolCallLine("edit_file", argsJSON))
		return
	}
	path, _ := raw["path"].(string)
	edits, _ := raw["edits"].([]any)
	printEditCallLine(path, len(edits))
	if len(edits) == 0 {
		edits = []any{raw}
	}
	printEachEditBlocks(edits)
}

// printEditCallLine prints an edit_file call's line: its path and, for a call with an edits
// list, how many edits it makes.
func printEditCallLine(path string, edits int) {
	if edits == 0 {
		fmt.Printf("\n%s %s\n", theme.ToolBadge("edit_file"), theme.FilePath(theme.Sanitize(path)))
		return
	}
	fmt.Printf("\n%s %s %s\n", theme.ToolBadge("edit_file"), theme.FilePath(theme.Sanitize(path)), theme.Muted("("+plural(edits, "edit")+")"))
}

// printEachEditBlocks shows each of an edits list's replacements as minus/plus blocks.
func printEachEditBlocks(edits []any) {
	for _, e := range edits {
		m, _ := e.(map[string]any)
		if oldStr, newStr, ok := editTexts(m); ok {
			printEditBlocks(oldStr, newStr)
		}
	}
}

// printEditBlocks shows a replacement as the old lines in minus blocks and the new lines in
// plus blocks.
func printEditBlocks(oldStr, newStr string) {
	if oldStr != "" {
		for l := range strings.SplitSeq(strings.TrimRight(oldStr, "\n"), "\n") {
			fmt.Printf("  %s %s\n", theme.DelGlyph(), theme.RemovedBlock(" "+theme.Sanitize(l)+" "))
		}
	}
	if newStr != "" {
		for l := range strings.SplitSeq(strings.TrimRight(newStr, "\n"), "\n") {
			fmt.Printf("  %s %s\n", theme.AddGlyph(), theme.Added(theme.Sanitize(l)))
		}
	}
}

// maxDiffRows caps how many diff rows one tool call prints inline.
const maxDiffRows = 120

// readFileForDiff reads a file for diffing, returning ok=false when it does not exist, cannot be
// read or is one the edit will refuse: not a regular file, or too large. It never returns an
// error, because the display must stay best-effort.
func readFileForDiff(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	absPath, err := tools.ResolvePath(path)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(absPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > tools.MaxEditableFileSize {
		return "", false
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return "", false
	}
	return string(data), true
}

// EnsureTrailingNewline appends a newline to s unless s is empty or already ends with one. It is
// exported for tests.
func EnsureTrailingNewline(s string) string {
	if s == "" || strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}

// printDiff renders a computed diff with the theme palette.
func printDiff(d *diff.File) {
	paint := func(s string, kind diff.SegmentStyle) string {
		// Diff text is file content or model output: strip escape sequences so a
		// line cannot drive the terminal (cursor moves, OSC 52 clipboard writes).
		s = theme.Sanitize(s)
		switch kind {
		case diff.StyleLineNum:
			return theme.Faint(s)
		case diff.StyleGlyphAdd:
			return theme.AddGlyph()
		case diff.StyleGlyphDel:
			return theme.DelGlyph()
		case diff.StyleTextAdd:
			return s
		case diff.StyleMarkAdd:
			return theme.Mark(s)
		case diff.StyleTextDel:
			return s
		case diff.StyleMarkDel:
			return theme.Mark(s)
		case diff.StyleRule, diff.StyleFaint:
			return theme.Faint(s)
		case diff.StyleAccent:
			return theme.Accent(s)
		case diff.StylePath:
			return theme.FilePath(s)
		default:
			// Everything else is a context line, shown in bright white.
			return theme.BrightWhite(s)
		}
	}

	// The diff has one header, indented by 2 spaces. DiffHeader chooses the separator glyph that
	// suits accessibility mode.
	stats := theme.FormatDiffStats(d.Added, d.Removed)
	if d.Added == 0 && d.Removed == 0 {
		// Only the newline at the end of the file changes, and the diff's last row says how.
		stats = d.StatSummary()
	}
	fmt.Printf("  %s\n", theme.DiffHeader(theme.Sanitize(d.Path), stats))

	for i, row := range d.Render(paint) {
		if i == 0 {
			// d.Render emits a header row too, which the header printed above replaces.
			continue
		}
		if row.HunkHeader {
			continue
		}
		if row.Kind == diff.Del {
			fmt.Printf("  %s\n", theme.RemovedLine(row.Number, row.Glyph, row.Body))
		} else if row.Kind == diff.Add {
			fmt.Printf("  %s\n", theme.AddedLine(row.Number, row.Glyph, row.Body))
		} else {
			if row.Notice && row.Body == "" {
				// A hunk separator has its "···" in Raw, not in Body.
				fmt.Printf("  %s\n", theme.Faint(theme.ASCII(row.Raw)))
				continue
			}
			cleanNum := strings.TrimRight(theme.StripANSI(row.Number), " ")
			cleanBody := strings.TrimRight(theme.StripANSI(row.Body), " \t\r\n")
			if row.Notice {
				cleanBody = theme.ASCII(cleanBody)
			}
			fmt.Printf("  %s   %s\n", theme.Faint(cleanNum), theme.BrightWhite(cleanBody))
		}
	}
}

// printExpandedToolResult prints a tool's output under its call. failed says that output is
// the tool's error, which is printed whole on stderr; the text cannot say so, since a
// command's or a file's first line may be "error: ..." too.
func printExpandedToolResult(toolName string, output string, failed bool, duration ...time.Duration) {
	output = strings.TrimRight(output, "\r\n")
	var durStr string
	if len(duration) > 0 && duration[0] > 0 {
		durStr = theme.Muted(fmt.Sprintf("(%s)", FormatDuration(duration[0])))
	}

	if output == "" {
		if durStr != "" {
			fmt.Printf("  %s\n", durStr)
		}
		return
	}

	if failed {
		fmt.Fprintf(os.Stderr, "  %s\n", theme.Danger(theme.Sanitize(output)))
		if durStr != "" {
			fmt.Printf("  %s\n", durStr)
		}
		return
	}

	hidden := 0
	if toolName == "run_command" || toolName == "check_command" {
		output, hidden = commandTail(output)
	}
	if theme.Accessibility() {
		if hidden > 0 {
			output = fmt.Sprintf("... %s hidden\n%s", plural(hidden, "line"), output)
		}
		fmt.Println(resultBlock(toolName, output))
	} else {
		if hidden > 0 {
			fmt.Printf("  %s %s\n", theme.Faint("│"), theme.Muted("… "+plural(hidden, "line")+" hidden"))
		}
		for l := range strings.SplitSeq(output, "\n") {
			fmt.Printf("  %s %s\n", theme.Faint("│"), theme.Sanitize(l))
		}
	}
	if durStr != "" {
		fmt.Printf("  %s\n", durStr)
	}
}

// resultBlock frames a tool result for accessibility mode: a [RESULT name] header, the
// output indented by two spaces with no gutter, and an [END RESULT] footer. Without a name
// the header is [OUTPUT].
func resultBlock(name, output string) string {
	header := "[OUTPUT]"
	if name != "" {
		header = "[RESULT " + name + "]"
	}
	var sb strings.Builder
	sb.WriteString(header + "\n")
	for l := range strings.SplitSeq(output, "\n") {
		sb.WriteString("  " + theme.Sanitize(l) + "\n")
	}
	sb.WriteString("[END RESULT]")
	return sb.String()
}
