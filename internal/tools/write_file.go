package tools

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"hmj-agent/v2/internal/chat"
)

type WriteFileTool struct{}

func (t *WriteFileTool) Name() string { return "write_file" }

func (t *WriteFileTool) Definition() chat.ToolDefinition {
	return chat.ToolDefinition{
		Type:            "function",
		StreamArguments: true, // a whole file can take tens of seconds to write
		Function: chat.FunctionDefinition{
			Name:        "write_file",
			Description: "Create a new file or overwrite an existing file with the provided content. Automatically creates parent directories.",
			Parameters: map[string]any{
				"type":             "object",
				chat.PropertyOrder: []string{"path", "content"},
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "Path to the file to create or overwrite: relative to the current working directory, or absolute (~ is expanded). Any path on the machine is allowed.",
					},
					"content": map[string]any{
						"type":        "string",
						"description": "Full file content to write.",
					},
				},
				"required":             []string{"path", "content"},
				"additionalProperties": false,
			},
		},
	}
}

// writeFileInput has the tool's arguments. Content is a pointer to tell a call that leaves it out,
// which is an error, from one that sends "" to make the file empty.
type writeFileInput struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

func (t *WriteFileTool) Execute(ctx context.Context, argsJSON string) (string, error) {
	var in writeFileInput
	if err := json.Unmarshal([]byte(argsJSON), &in); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if in.Path == "" {
		return "", fmt.Errorf("path is required")
	}
	if in.Content == nil {
		return "", errors.New(`content is required; send "" to make the file empty`)
	}
	content := []byte(*in.Content)
	if len(content) > MaxWritableFileSize {
		return "", fmt.Errorf("content too large (>10MB): %d bytes", len(content))
	}

	absPath, err := ResolvePath(in.Path)
	if err != nil {
		return "", err
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}
	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("failed to create directory %s: %w", dir, err)
	}

	var backupNote string
	if info, err := os.Stat(absPath); err == nil {
		// Opening a named pipe that nothing reads waits forever, and a device is not a file to
		// replace.
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("failed to write %s: it exists and is not a regular file", in.Path)
		}
		backupNote = backupFileOnDisk(absPath)
	}
	if err := ctx.Err(); err != nil { // Backing up a large file takes a while.
		return "", err
	}
	if err := os.WriteFile(absPath, content, 0o644); err != nil {
		return "", fmt.Errorf("failed to write %s: %w", in.Path, err)
	}

	msg := fmt.Sprintf("wrote %d bytes to %s", len(content), in.Path) + backupNote
	if warn := FastSyntaxCheck(ctx, absPath, content); warn != "" {
		msg += "\n\n" + warn
	}
	return msg, nil
}
