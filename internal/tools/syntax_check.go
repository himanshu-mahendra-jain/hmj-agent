package tools

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// python3Path resolves the python3 interpreter once per process instead of
// scanning $PATH on every edited .py file.
var python3Path = sync.OnceValue(func() string {
	p, err := exec.LookPath("python3")
	if err != nil {
		return ""
	}
	return p
})

// pythonSyntaxCheck parses the source on its standard input and prints the first syntax error as
// ":line: message", or nothing for valid source. It reads bytes, because the source may declare
// an encoding of its own. A ValueError is how some versions report a NUL byte. Any other failure,
// such as running out of memory, says nothing about the source and is not printed.
const pythonSyntaxCheck = `import ast, sys
try:
    ast.parse(sys.stdin.buffer.read())
except SyntaxError as e:
    print(f":{e.lineno}: {e.msg}" if e.lineno else f": {e.msg}")
except ValueError as e:
    print(f": {e}")
`

// FastSyntaxCheck inspects file content for immediate syntax errors after write_file
// or edit_file. It returns an empty string when the content is valid or its language
// is not checked, and a warning to add to the tool's result when it finds a syntax
// error.
func FastSyntaxCheck(ctx context.Context, relPath string, content []byte) string {
	ext := strings.ToLower(filepath.Ext(relPath))
	switch ext {
	case ".go":
		fset := token.NewFileSet()
		// parser.AllErrors reports all syntax issues found in the file.
		_, err := parser.ParseFile(fset, relPath, content, parser.AllErrors)
		if err != nil {
			// The error is a scanner.ErrorList, whose Error() names only the first entry.
			errLines := []string{err.Error()}
			if list, ok := errors.AsType[scanner.ErrorList](err); ok {
				errLines = errLines[:0]
				for _, e := range list {
					errLines = append(errLines, e.Error())
				}
			}
			if len(errLines) > 5 {
				errLines = append(errLines[:5], fmt.Sprintf("... and %d more error(s)", len(errLines)-5))
			}
			return fmt.Sprintf("[syntax warning: %s]", strings.Join(errLines, "\n"))
		}
		return ""

	case ".json":
		var v any
		if err := json.Unmarshal(content, &v); err != nil {
			return fmt.Sprintf("[syntax warning: invalid JSON in %s: %v]", relPath, err)
		}
		return ""

	case ".py":
		py := python3Path()
		if py == "" {
			return ""
		}
		checkCtx, cancel := context.WithTimeout(ctx, 1*time.Second)
		defer cancel()

		// -I keeps the project's own files off the import path, where an ast.py would run in place
		// of Python's module, and -X utf8 prints messages the same way in every locale.
		cmd := exec.CommandContext(checkCtx, py, "-I", "-X", "utf8", "-c", pythonSyntaxCheck)
		cmd.Stdin = bytes.NewReader(content)
		// Bound pipe drains after a context kill so a wedged interpreter
		// cannot hang the tool beyond the timeout.
		cmd.WaitDelay = 2 * time.Second
		// Only standard output counts: Python writes warnings about valid source, such as an
		// unknown escape sequence, to standard error.
		out, err := cmd.Output()
		msg := strings.TrimSpace(string(out))
		if err != nil || msg == "" {
			return ""
		}
		return fmt.Sprintf("[syntax warning: %s%s]", relPath, msg)

	default:
		return ""
	}
}
