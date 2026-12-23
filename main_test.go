package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

func TestRunFlags(t *testing.T) {
	// Both spellings of the version flag print the version and exit 0.
	for _, flag := range []string{"--version", "-v"} {
		var stdout, stderr bytes.Buffer
		code := run([]string{flag}, strings.NewReader(""), &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected exit code 0 for %s, got %d", flag, code)
		}
		if want := "HMJ Agent " + config.VersionString(); !strings.Contains(stdout.String(), want) {
			t.Fatalf("expected %q in stdout for %s, got %q", want, flag, stdout.String())
		}
	}

	// Both spellings of the help flag exit 0.
	for _, flag := range []string{"--help", "-h"} {
		var stdout, stderr bytes.Buffer
		code := run([]string{flag}, strings.NewReader(""), &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected exit code 0 for %s, got %d", flag, code)
		}
	}

	// One spelling per flag: the old aliases and any other argument are refused.
	for _, arg := range []string{"help", "version", "health", "shortcuts", "/shortcuts", "--shortcuts", "--accessibility", "--bogus"} {
		var stdout, stderr bytes.Buffer
		code := run([]string{arg}, strings.NewReader(""), &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), fmt.Sprintf("unknown argument %q", arg)) {
			t.Fatalf("%s: exit %d, stderr %q; want 2 and an unknown argument error", arg, code, stderr.String())
		}
		if stdout.Len() != 0 {
			t.Fatalf("%s printed to stdout: %q", arg, stdout.String())
		}
	}

	// The display flags take effect even when the run then stops because there is no config.
	theme.SetAccessibility(false)
	theme.SetEnabled(true)

	var stdout, stderr bytes.Buffer
	// HOME is an empty directory, so the run finds no config and exits 1.
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	code := run([]string{"--accessible", "--no-color"}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1 when config missing, got %d", code)
	}
	if !theme.Accessibility() {
		t.Fatal("expected accessibility to be set to true")
	}
	if theme.Enabled() {
		t.Fatal("expected theme to be disabled with --no-color")
	}
}

func TestRunConfigValidation(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	configDir := filepath.Join(tmpHome, ".hmj")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatal(err)
	}

	// A config with a syntax error stops the run.
	badConfig := filepath.Join(configDir, "config.json")
	if err := os.WriteFile(badConfig, []byte("{invalid-json"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(nil, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1 on bad json, got %d", code)
	}

	// A config without providers stops the run and says so.
	if err := os.WriteFile(badConfig, []byte(`{"providers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	code = run(nil, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1 on 0 providers, got %d", code)
	}
	if !strings.Contains(stderr.String(), "no providers configured") {
		t.Fatalf("expected 'no providers configured' in stderr, got %q", stderr.String())
	}

	// A provider without models leaves no default model, which stops the run.
	noModelConfig := `{
		"providers": {
			"prov1": {
				"apiKey": "k",
				"models": []
			}
		}
	}`
	if err := os.WriteFile(badConfig, []byte(noModelConfig), 0600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	code = run(nil, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit code 1 when no models available, got %d", code)
	}

	// A valid config and input that ends at once make a clean exit.
	validConfig := `{
		"accessibility": true,
		"providers": {
			"prov1": {
				"baseUrl": "https://api.test.com/v1",
				"apiKey": "k",
				"models": [
					{ "id": "m1", "name": "Model 1" }
				]
			}
		}
	}`
	if err := os.WriteFile(badConfig, []byte(validConfig), 0600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	stdout.Reset()
	code = run(nil, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0 on clean EOF, got %d (stderr: %s)", code, stderr.String())
	}
}

func TestRunInteractiveShortcuts(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
		fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
	}))
	defer server.Close()

	configDir := filepath.Join(tmpHome, ".hmj")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatal(err)
	}
	validConfig := fmt.Sprintf(`{
		"providers": {
			"prov1": {
				"baseUrl": "%s",
				"apiKey": "k",
				"models": [
					{ "id": "m1", "name": "Model 1" }
				]
			}
		}
	}`, server.URL)
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(validConfig), 0600); err != nil {
		t.Fatal(err)
	}

	// Each run below reads one command or prompt and must exit 0.
	inputs := "/shortcuts\n"
	var stdout, stderr bytes.Buffer
	code := run(nil, strings.NewReader(inputs), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0 on shortcut inputs, got %d", code)
	}

	inputs = "/new\n"
	code = run(nil, strings.NewReader(inputs), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0 on /new, got %d", code)
	}

	inputs = "hello\n"
	code = run(nil, strings.NewReader(inputs), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0 on hello, got %d", code)
	}

	// /history runs after a prompt has been sent, so the conversation has messages to list.
	inputs = "/history\n"
	code = run(nil, strings.NewReader(inputs), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0 on /history, got %d", code)
	}

	inputs = "/resume\n\n"
	code = run(nil, strings.NewReader(inputs), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0 on /resume, got %d", code)
	}

	inputs = "/models\n\n"
	code = run(nil, strings.NewReader(inputs), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0 on /models, got %d", code)
	}

	inputs = "/health\n"
	code = run(nil, strings.NewReader(inputs), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit code 0 on /health, got %d", code)
	}

	// The control keys are Ctrl+N (new), Ctrl+Y (history), Ctrl+O (models) and Ctrl+R (resume).
	for _, act := range []string{"\x0e\n", "\x19\n\n", "\x0f\n\n", "\x12\n\n"} {
		code = run(nil, strings.NewReader(act), &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected exit code 0 on action %q, got %d", act, code)
		}
	}
}

func TestRunHealthFlag(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"delta\":\"1\"}\n\n")
	}))
	defer server.Close()

	configDir := filepath.Join(tmpHome, ".hmj")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`{
		"providers": {
			"prov1": {
				"baseUrl": "%s",
				"apiKey": "k",
				"models": [
					{ "id": "m1", "name": "Model 1" }
				]
			}
		}
	}`, server.URL)
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}

	for _, flag := range []string{"--health"} {
		var stdout, stderr bytes.Buffer
		code := run([]string{flag}, strings.NewReader(""), &stdout, &stderr)
		if code != 0 {
			t.Fatalf("expected exit code 0 for flag %s, got %d (stderr: %s)", flag, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "Health Check") {
			t.Fatalf("expected health check output for %s, got: %s", flag, stdout.String())
		}
	}
}

// A flag overrides the config, and a reload can switch a mode off again when neither the flag nor
// the config asks for it.
func TestDisplayModePrecedence(t *testing.T) {
	defer theme.SetAccessibility(false)
	defer theme.SetHighContrast(false)
	t.Setenv("HIGH_CONTRAST", "")
	t.Setenv("ACCESSIBILITY", "")

	tests := []struct {
		name       string
		forced     forcedFlags
		cfg        config.Config
		wantAccess bool
		wantHC     bool
	}{
		{"defaults off", forcedFlags{}, config.Config{}, false, false},
		{"config turns both on", forcedFlags{}, config.Config{Accessibility: true, HighContrast: true}, true, true},
		{"flags win over config off", forcedFlags{accessible: true, highContrast: true}, config.Config{}, true, true},
		{"config high contrast only", forcedFlags{}, config.Config{HighContrast: true}, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			applyDisplayConfig(tt.forced, tt.cfg)
			if theme.Accessibility() != tt.wantAccess || theme.HighContrast() != tt.wantHC {
				t.Errorf("accessibility=%v highContrast=%v, want %v and %v",
					theme.Accessibility(), theme.HighContrast(), tt.wantAccess, tt.wantHC)
			}
		})
	}

	// A reload without the config keys switches the modes back off, unless a flag sets them.
	applyDisplayConfig(forcedFlags{}, config.Config{})
	if theme.Accessibility() || theme.HighContrast() {
		t.Error("reload without flags or config should turn both modes off")
	}
	applyDisplayConfig(forcedFlags{highContrast: true}, config.Config{})
	if !theme.HighContrast() {
		t.Error("--high-contrast flag must survive a reload that drops the config key")
	}
}

// The light-background mode follows the same rules as the other display modes: the config
// turns it on, a reload without the key turns it off, and the flag keeps it on across reloads.
func TestLightBackgroundFlagAndConfig(t *testing.T) {
	defer theme.SetLightBackground(false)
	t.Setenv("LIGHT_BACKGROUND", "")

	applyDisplayConfig(forcedFlags{}, config.Config{LightBackground: true})
	if !theme.LightBackground() {
		t.Error(`"lightBackground": true in the config did not turn the mode on`)
	}
	applyDisplayConfig(forcedFlags{}, config.Config{})
	if theme.LightBackground() {
		t.Error("a reload without the config key left the mode on")
	}

	var stderr bytes.Buffer
	forced, code, exit := applyFlags([]string{"--light-background"}, io.Discard, &stderr)
	if exit || code != 0 {
		t.Fatalf("applyFlags exit=%v code=%d, want to continue", exit, code)
	}
	if !forced.lightBackground || !theme.LightBackground() {
		t.Errorf("--light-background not applied: forced=%+v LightBackground=%v", forced, theme.LightBackground())
	}
	applyDisplayConfig(forced, config.Config{})
	if !theme.LightBackground() {
		t.Error("--light-background must survive a reload that drops the config key")
	}
}

// TestFlagsAreReadBeforeAnyActs checks that a flag counts wherever it stands, and that an unknown
// argument runs nothing, also after a flag that would.
func TestFlagsAreReadBeforeAnyActs(t *testing.T) {
	defer theme.SetAccessibility(false)
	var stdout, stderr bytes.Buffer
	if _, code, exit := applyFlags([]string{"--version", "--bogus"}, &stdout, &stderr); !exit || code != 2 {
		t.Errorf("exit=%v code=%d, want the unknown argument refused with 2", exit, code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), `"--bogus"`) {
		t.Errorf("stdout %q, stderr %q; want only the refusal", stdout.String(), stderr.String())
	}

	forced, code, exit := applyFlags([]string{"--help", "--accessible"}, &stdout, &stderr)
	if !exit || code != 0 || !forced.accessible || !theme.Accessibility() {
		t.Errorf("exit=%v code=%d forced=%+v, want help in accessibility mode", exit, code, forced)
	}
	if out := stdout.String(); !strings.Contains(out, "HMJ Agent") || !strings.Contains(out, "/resume") {
		t.Errorf("--help did not write the shortcuts to stdout: %q", out)
	}
}

// TestHealthRespectsStrictAndDisplayConfig checks that --health --strict refuses an insecure
// config before anything is sent, and that the report uses the config's display modes.
func TestHealthRespectsStrictAndDisplayConfig(t *testing.T) {
	defer theme.SetAccessibility(false)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {}\n\n")
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := fmt.Sprintf(`{"accessibility":true,"providers":{"p":{"baseUrl":%q,"api":"responses","apiKey":"literal-key","models":[{"id":"m"}]}}}`, server.URL)
	if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil { // readable by others: a security warning
		t.Fatal(err)
	}
	t.Setenv("HMJ_CONFIG", path)

	var stdout, stderr bytes.Buffer
	if _, code, _ := applyFlags([]string{"--health", "--strict"}, &stdout, &stderr); code != 1 || requests != 0 {
		t.Errorf("code %d after %d requests, want 1 and none", code, requests)
	}
	if !strings.Contains(stderr.String(), "rejected by --strict") {
		t.Errorf("stderr = %q, want the refusal", stderr.String())
	}

	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := runHealth(forcedFlags{}, &stdout, &stderr); code != 0 {
		t.Errorf("code = %d, stderr %q", code, stderr.String())
	}
	if !theme.Accessibility() || strings.Contains(stdout.String(), "│") {
		t.Errorf("the report ignores the config's accessibility mode:\n%s", stdout.String())
	}
}

func TestHighContrastFlag(t *testing.T) {
	defer theme.SetHighContrast(false)
	t.Setenv("HIGH_CONTRAST", "")

	var stderr bytes.Buffer
	forced, code, exit := applyFlags([]string{"--high-contrast"}, io.Discard, &stderr)
	if exit || code != 0 {
		t.Fatalf("applyFlags exit=%v code=%d, want to continue", exit, code)
	}
	if !forced.highContrast || !theme.HighContrast() {
		t.Errorf("--high-contrast not applied: forced=%+v HighContrast=%v", forced, theme.HighContrast())
	}
}

// A missing config that cannot be created (read-only directory) fails, and in accessibility
// mode prints the remediation hint on its own line.
func TestRunMissingConfigHintInAccessibleMode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	defer theme.SetAccessibility(false)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	t.Setenv("HMJ_CONFIG", filepath.Join(dir, "config.json"))

	var stdout, stderr bytes.Buffer
	code := run([]string{"--accessible"}, strings.NewReader(""), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "\n[HINT] create ~/.hmj/config.json (see config.example.json) or set HMJ_CONFIG\n") {
		t.Errorf("expected hint line in stderr, got %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "creating a starter config failed") {
		t.Errorf("expected the failed starter-config creation in stderr, got %q", stderr.String())
	}
}

func TestSignalExitCode(t *testing.T) {
	tests := []struct {
		sig  os.Signal
		want int
	}{
		{syscall.SIGHUP, 129},
		{syscall.SIGQUIT, 131},
		{syscall.SIGINT, 130},
		{syscall.SIGTERM, 143},
	}
	for _, tc := range tests {
		if got := signalExitCode(tc.sig); got != tc.want {
			t.Errorf("signalExitCode(%v) = %d, want %d", tc.sig, got, tc.want)
		}
	}
}

const reloadTestConfig = `{"providers":{"%s":{"baseUrl":"http://127.0.0.1:1","apiKey":"k","models":[{"id":"%s"}]}}%s}`

// newReloadApp writes a config with provider "alpha" and returns an app that loaded it.
func newReloadApp(t *testing.T, forced forcedFlags) *app {
	t.Helper()
	t.Setenv("HIGH_CONTRAST", "")
	t.Setenv("ACCESSIBILITY", "")
	t.Cleanup(func() { theme.SetAccessibility(false); theme.SetHighContrast(false) })
	path := filepath.Join(t.TempDir(), "config.json")
	writeReloadConfig(t, path, "alpha", "m1", "")
	t.Setenv("HMJ_CONFIG", path)
	a, err := loadApp(forced)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func writeReloadConfig(t *testing.T, path, provider, model, extra string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(fmt.Sprintf(reloadTestConfig, provider, model, extra)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// captureStderr returns what fn writes to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	return captureFile(t, &os.Stderr, fn)
}

// captureStdout returns what fn writes to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	return captureFile(t, &os.Stdout, fn)
}

// captureFile returns what fn writes to *stream, which is os.Stdout or os.Stderr.
func captureFile(t *testing.T, stream **os.File, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "captured")
	if err != nil {
		t.Fatal(err)
	}
	old := *stream
	*stream = f
	defer func() { *stream = old; f.Close() }()
	fn()
	b, _ := os.ReadFile(f.Name())
	return string(b)
}

func bumpMTime(t *testing.T, path string) {
	t.Helper()
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

func TestReloadConfigUnchangedFileIsSkipped(t *testing.T) {
	a := newReloadApp(t, forcedFlags{})
	// Same size and modification time but different content: only the stamp is consulted.
	stat, _ := os.Stat(a.configPath)
	if !a.cfgModTime.Equal(stat.ModTime()) || a.cfgSize != stat.Size() {
		t.Fatalf("loading the app did not record the config file: %v/%d vs %v/%d", a.cfgModTime, a.cfgSize, stat.ModTime(), stat.Size())
	}
	writeReloadConfig(t, a.configPath, "omega", "m1", "")
	if err := os.Chtimes(a.configPath, stat.ModTime(), stat.ModTime()); err != nil {
		t.Fatal(err)
	}
	a.reloadConfig()
	if _, ok := a.cfg.Providers["alpha"]; !ok || len(a.cfg.Providers) != 1 {
		t.Errorf("config was re-read although mtime and size match: %v", a.cfg.Providers)
	}
}

func TestReloadConfigSwapsConfigClientAndModel(t *testing.T) {
	a := newReloadApp(t, forcedFlags{})
	if a.modelRef != (config.ModelRef{Provider: "alpha", Model: "m1"}) {
		t.Fatalf("initial model = %v", a.modelRef)
	}
	writeReloadConfig(t, a.configPath, "beta", "m2", "")
	bumpMTime(t, a.configPath)

	if out := captureStderr(t, a.reloadConfig); out != "" {
		t.Errorf("successful reload printed %q", out)
	}
	if _, ok := a.cfg.Providers["beta"]; !ok {
		t.Fatalf("cfg not swapped: %v", a.cfg.Providers)
	}
	if _, ok := a.client.Config.Providers["beta"]; !ok {
		t.Error("client config not swapped")
	}
	if a.modelRef != (config.ModelRef{Provider: "beta", Model: "m2"}) {
		t.Errorf("default model = %v, want beta/m2", a.modelRef)
	}
	stat, _ := os.Stat(a.configPath)
	if !a.cfgModTime.Equal(stat.ModTime()) || a.cfgSize != stat.Size() {
		t.Errorf("stamp not refreshed after reload: %v/%d vs %v/%d", a.cfgModTime, a.cfgSize, stat.ModTime(), stat.Size())
	}
}

func TestReloadConfigInvalidKeepsOldAndWarns(t *testing.T) {
	a := newReloadApp(t, forcedFlags{})
	for name, content := range map[string]string{
		"malformed json": `{"providers": `,
		"no providers":   `{"providers":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(a.configPath, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			bumpMTime(t, a.configPath)
			out := captureStderr(t, a.reloadConfig)
			if !strings.Contains(out, "[warning: config reload failed:]") {
				t.Errorf("stderr = %q, want reload warning", out)
			}
			if _, ok := a.cfg.Providers["alpha"]; !ok {
				t.Error("old config was lost")
			}
			if _, ok := a.client.Config.Providers["alpha"]; !ok {
				t.Error("client config was replaced by an invalid one")
			}
			if a.modelRef.Provider != "alpha" {
				t.Errorf("model changed to %v", a.modelRef)
			}
		})
	}
}

func TestReloadConfigDeletedFileIsSilent(t *testing.T) {
	a := newReloadApp(t, forcedFlags{})
	if err := os.Remove(a.configPath); err != nil {
		t.Fatal(err)
	}
	if out := captureStderr(t, a.reloadConfig); out != "" {
		t.Errorf("deleted config printed %q, want silence", out)
	}
	if _, ok := a.cfg.Providers["alpha"]; !ok {
		t.Error("config dropped after the file was deleted")
	}
}

func TestReloadConfigDisplayModes(t *testing.T) {
	t.Run("config turns modes on and off", func(t *testing.T) {
		a := newReloadApp(t, forcedFlags{})
		writeReloadConfig(t, a.configPath, "alpha", "m1", `,"accessibility":true,"highContrast":true`)
		bumpMTime(t, a.configPath)
		a.reloadConfig()
		if !theme.Accessibility() || !theme.HighContrast() {
			t.Fatalf("modes after reload: accessibility=%v highContrast=%v, want both on", theme.Accessibility(), theme.HighContrast())
		}
		writeReloadConfig(t, a.configPath, "alpha", "m1", "")
		later := time.Now().Add(2 * time.Hour)
		os.Chtimes(a.configPath, later, later)
		a.reloadConfig()
		if theme.Accessibility() || theme.HighContrast() {
			t.Error("modes should switch off when the config drops them")
		}
	})
	t.Run("command-line flags win", func(t *testing.T) {
		a := newReloadApp(t, forcedFlags{accessible: true, highContrast: true})
		writeReloadConfig(t, a.configPath, "alpha", "m1", `,"accessibility":false,"highContrast":false`)
		bumpMTime(t, a.configPath)
		a.reloadConfig()
		if !theme.Accessibility() || !theme.HighContrast() {
			t.Errorf("flags lost on reload: accessibility=%v highContrast=%v", theme.Accessibility(), theme.HighContrast())
		}
	})
}

// TestRunHealthMissingConfigCreatesStarter checks that a first run without a config writes the
// starter config (mode 0600) and tells the user to fill it in, instead of only failing.
func TestRunHealthMissingConfigCreatesStarter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HMJ_CONFIG", "")
	var stdout, stderr bytes.Buffer
	if code := runHealth(forcedFlags{}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	path := filepath.Join(home, ".hmj", "config.json")
	if !strings.Contains(stderr.String(), "created a starter config at "+path) || !strings.Contains(stderr.String(), "API key") {
		t.Errorf("stderr = %q, want the starter-config notice", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("starter config not written: %v", err)
	}
	if !bytes.Equal(data, starterConfig) {
		t.Errorf("starter config content differs from config.example.json")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("starter config mode = %v, want 0600", fi.Mode().Perm())
	}

	// The second run loads the starter config instead of recreating it.
	stderr.Reset()
	if _, err := loadConfig(path); err != nil {
		t.Errorf("starter config does not load: %v", err)
	}
}

// TestRunHealthFailsWhenAModelFails checks that --health exits 1 when one of two models fails,
// after printing the whole report, so a script can tell a working setup from a broken one.
func TestRunHealthFailsWhenAModelFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if strings.Contains(string(body), `"broken"`) {
			http.Error(w, `{"error":{"message":"out of credits"}}`, http.StatusPaymentRequired)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"delta\":\"1\"}\n\n")
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := fmt.Sprintf(`{"providers":{"prov1":{"baseUrl":%q,"api":"responses","apiKey":"k","models":[{"id":"works"},{"id":"broken"}]}}}`, server.URL)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HMJ_CONFIG", path)

	var stdout, stderr bytes.Buffer
	if code := runHealth(forcedFlags{}, &stdout, &stderr); code != 1 {
		t.Errorf("exit code = %d, want 1 when a model fails", code)
	}
	if !strings.Contains(stdout.String(), "1/2 models healthy") || !strings.Contains(stdout.String(), "out of credits") {
		t.Errorf("stdout = %q, want the report with both models", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty: the report already names the failure", stderr.String())
	}
}

func TestRunHealthHealthyProvider(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"delta\":\"1\"}\n\n")
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := fmt.Sprintf(`{"providers":{"prov1":{"baseUrl":%q,"apiKey":"k","models":[{"id":"m1","name":"Model 1"}]}}}`, server.URL)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HMJ_CONFIG", path)

	var stdout, stderr bytes.Buffer
	if code := runHealth(forcedFlags{}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Health Check") || !strings.Contains(stdout.String(), "m1") {
		t.Errorf("stdout = %q, want a health table naming the model", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

// TestPromptHistoryHoldsOnlyTypedPrompts checks what the up arrow recalls from a conversation:
// the prompts the user typed, without the job notices hmj put before one, and none of the
// user messages hmj wrote for the model.
func TestPromptHistoryHoldsOnlyTypedPrompts(t *testing.T) {
	saved := terminal.GetPromptHistory()
	t.Cleanup(func() { terminal.SetPromptHistory(saved) })
	notice := "[background job 5 finished: exit 0 after 45s: make test]\nok\n[its output is in /s/jobs/job5.log]"
	conv := &session.Conversation{Messages: []chat.Message{
		{Role: "system", Content: "s"},
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "an answer"},
		{Role: "user", Content: notice},
		{Role: "user", Content: notice + "\n\nsecond"},
		{Role: "user", Content: session.ContinueAfterCompaction},
	}}
	syncPromptHistory(conv)
	if got := terminal.GetPromptHistory(); !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("prompt history = %q, want the two typed prompts", got)
	}
	syncPromptHistory(nil)
	if got := terminal.GetPromptHistory(); len(got) != 0 {
		t.Errorf("prompt history without a conversation = %q", got)
	}
}

// A save that keeps failing (e.g. on a read-only filesystem) is reported once and not on every
// turn. Recovery is announced, and the failed save leaves no temporary file behind.
func TestSaveSessionReportsPersistentFailureOnce(t *testing.T) {
	a := newReloadApp(t, forcedFlags{})
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	// A non-empty directory where the state file should be makes the final rename fail.
	if err := os.MkdirAll(filepath.Join(state, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	captureStderr(t, func() { a.sm = session.LoadSessionManager(dir, a.modelRef) })

	out := captureStderr(t, func() {
		a.saveSession()
		a.saveSession()
		a.saveSession()
	})
	if n := strings.Count(out, "[session save failed:]"); n != 1 {
		t.Fatalf("failure reported %d times, want 1:\n%s", n, out)
	}
	if temps, _ := filepath.Glob(filepath.Join(dir, ".state.json.tmp*")); len(temps) > 0 {
		t.Errorf("temp files left behind after a failed save: %v", temps)
	}

	if err := os.RemoveAll(state); err != nil {
		t.Fatal(err)
	}
	out = captureStderr(t, a.saveSession)
	if !strings.Contains(out, "[session saved again]") {
		t.Errorf("recovery not announced: %q", out)
	}
	if data, err := os.ReadFile(state); err != nil || len(data) == 0 {
		t.Errorf("session not written after recovery: %v", err)
	}
	if out := captureStderr(t, a.saveSession); out != "" {
		t.Errorf("a normal save printed %q", out)
	}
}

// A world-readable config with a literal key, or a key sent over plain HTTP to another host, is
// warned about at startup and rejected with --strict, also on reload.
func TestConfigSecurityWarningsAndStrict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("HMJ_CONFIG", path)
	write := func(baseURL string, mode os.FileMode) {
		t.Helper()
		cfg := `{"providers":{"remote":{"baseUrl":"` + baseURL + `","apiKey":"literal-key-123","models":[{"id":"m"}]}}}`
		if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}

	write("http://models.example.com/v1", 0o644)
	_, err := loadApp(forcedFlags{strict: true})
	if !errors.Is(err, errInsecureConfig) || !strings.Contains(err.Error(), "chmod 600") || !strings.Contains(err.Error(), "unencrypted") {
		t.Fatalf("--strict: err = %v, want both warnings as an error", err)
	}

	var a *app
	out := captureStderr(t, func() { a, err = loadApp(forcedFlags{}) })
	if err != nil || !strings.Contains(out, "chmod 600") || !strings.Contains(out, "unencrypted") {
		t.Fatalf("without --strict: err = %v, stderr = %q, want both warnings", err, out)
	}
	a.cancel()

	write("https://models.example.com/v1", 0o600)
	out = captureStderr(t, func() { a, err = loadApp(forcedFlags{strict: true}) })
	if err != nil || out != "" {
		t.Fatalf("secure config: err = %v, stderr = %q", err, out)
	}
	defer a.cancel()

	write("http://other.example.com/v1", 0o600)
	bumpMTime(t, path)
	out = captureStderr(t, a.reloadConfig)
	if !strings.Contains(out, "config reload ignored") || a.cfg.Providers["remote"].BaseURL != "https://models.example.com/v1" {
		t.Errorf("--strict reload of an insecure config: stderr = %q, baseUrl = %s", out, a.cfg.Providers["remote"].BaseURL)
	}
}

// The audit log and backups are kept next to the config. HMJ_AUDIT_LOG=off turns the log off.
func TestOpenAuditTrail(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HMJ_CONFIG", filepath.Join(dir, "config.json"))
	t.Cleanup(func() { tools.SetBackupDir("") })

	t.Setenv("HMJ_AUDIT_LOG", "off")
	openAuditTrail(io.Discard)()
	if _, err := os.Stat(filepath.Join(dir, "audit.log")); err == nil {
		t.Error("audit log created although HMJ_AUDIT_LOG=off")
	}

	t.Setenv("HMJ_AUDIT_LOG", "")
	closeAudit := openAuditTrail(io.Discard)
	defer closeAudit()
	if data, err := os.ReadFile(filepath.Join(dir, "audit.log")); err != nil || !strings.Contains(string(data), `"event":"start"`) {
		t.Errorf("audit log not started: %v, %q", err, data)
	}
}

// Errors name what failed, so they make sense without the preceding output.
func TestErrorsCarryContext(t *testing.T) {
	theme.SetAccessibility(true)
	t.Cleanup(func() { theme.SetAccessibility(false) })
	out := captureStderr(t, func() { reportError("/resume", errors.New("menu unavailable: not a terminal")) })
	if !strings.Contains(out, "[ERROR] /resume failed: menu unavailable: not a terminal") {
		t.Errorf("stderr = %q", out)
	}
	// A provider's error body is in the message; its escape sequences are dropped.
	out = captureStderr(t, func() { reportError("request", errors.New("HTTP 402: \x1b]52;c;eA==\x07no credits\x1b[2J")) })
	if strings.Contains(out, "\x1b]") || strings.Contains(out, "\x1b[2J") || !strings.Contains(out, "HTTP 402: no credits") {
		t.Errorf("stderr = %q", out)
	}

	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("HMJ_CONFIG", path)
	for name, content := range map[string]string{
		"malformed": `{"providers":`,
		"invalid":   `{"providers":{"p":{"models":[{"id":"m"}]}}}`,
		"no models": `{"providers":{"p":{"baseUrl":"https://x","models":[]}}}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadApp(forcedFlags{}); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s config: err = %v, want it to name %s", name, err, path)
		}
	}
}

// TestWaitForTurnRefusesWhileTurnRuns checks that shutdown does not take the busy slot, and so does
// not save the session, while a turn still occupies it past the grace period.
func TestWaitForTurnRefusesWhileTurnRuns(t *testing.T) {
	a := &app{busy: make(chan struct{}, 1)}
	a.busy <- struct{}{} // a running turn occupies the slot

	if a.waitForTurn(10 * time.Millisecond) {
		t.Fatal("waitForTurn must report false while the turn holds the slot")
	}

	<-a.busy // the turn finishes
	if !a.waitForTurn(10 * time.Millisecond) {
		t.Fatal("waitForTurn must acquire the free slot")
	}
}

// secondSignalHelperEnv makes the test binary act as the process TestSecondSignalExitsAtOnce
// signals, since the exit it checks ends the process.
const secondSignalHelperEnv = "HMJ_SECOND_SIGNAL_HELPER"

// TestSecondSignalExitsAtOnce checks that a second signal during shutdown ends the process at
// once with its own status, rather than after shutdownGrace spent waiting for a turn that does
// not stop.
func TestSecondSignalExitsAtOnce(t *testing.T) {
	if os.Getenv(secondSignalHelperEnv) == "1" {
		ctx, cancel := context.WithCancel(context.Background())
		a := &app{ctx: ctx, cancel: cancel, busy: make(chan struct{}, 1)}
		a.busy <- struct{}{} // a turn that never stops occupies the slot
		a.installSignalHandler()
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			os.Exit(3)
		}
		<-ctx.Done() // shutdown has begun and is waiting for the turn
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			os.Exit(3)
		}
		time.Sleep(2 * shutdownGrace)
		os.Exit(4) // neither signal ended the process
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSecondSignalExitsAtOnce$")
	cmd.Env = append(os.Environ(), secondSignalHelperEnv+"=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	exitErr, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		t.Fatalf("helper did not exit with a status: %v\nstderr: %s", err, stderr.String())
	}
	if got, want := exitErr.ExitCode(), signalExitCode(syscall.SIGINT); got != want {
		t.Fatalf("exit status = %d, want %d (the second signal's)\nstderr: %s", got, want, stderr.String())
	}
	if elapsed >= shutdownGrace {
		t.Errorf("exit took %s, want well under the %s shutdown grace", elapsed, shutdownGrace)
	}
	if strings.Contains(stderr.String(), "did not stop in time") {
		t.Errorf("shutdown ran to its grace timeout before the second signal ended it:\n%s", stderr.String())
	}
}

// signalDuringExitHelperEnv makes the test binary act as the process
// TestSignalDuringExitWaitsForIt signals, since the exit it checks ends the process.
const signalDuringExitHelperEnv = "HMJ_SIGNAL_DURING_EXIT_HELPER"

// TestSignalDuringExitWaitsForIt checks that a signal arriving while hmj quits waits for that
// exit instead of saving the session again: the quit's own exit ended the process during the
// second save, which left the conversation's temporary file behind.
func TestSignalDuringExitWaitsForIt(t *testing.T) {
	if os.Getenv(signalDuringExitHelperEnv) == "1" {
		ctx, cancel := context.WithCancel(context.Background())
		dir, err := os.MkdirTemp("", "hmj-exit-")
		if err != nil {
			os.Exit(3)
		}
		a := &app{ctx: ctx, cancel: cancel, busy: make(chan struct{}, 1), sm: session.LoadSessionManager(dir, config.ModelRef{Provider: "p", Model: "m"})}
		a.installSignalHandler()
		a.exiting.Lock() // the normal exit has begun its final save
		if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
			os.Exit(3)
		}
		<-ctx.Done() // shutdown has begun
		time.Sleep(300 * time.Millisecond)
		os.RemoveAll(dir)
		os.Exit(0) // the normal exit finishes; shutdown never took over
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalDuringExitWaitsForIt$")
	cmd.Env = append(os.Environ(), signalDuringExitHelperEnv+"=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("the signal's shutdown ended the process during the normal exit: %v\nstderr: %s", err, stderr.String())
	}
}

// TestTurnUsesAConfiguredModelAfterAReload checks that a prompt sent after the config lost the
// model shown with it goes to the new default model, for a removed provider and a removed model,
// and that a config left without models is not used.
func TestTurnUsesAConfiguredModelAfterAReload(t *testing.T) {
	var mu sync.Mutex
	var models []string // the model of each request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
		}
		mu.Lock()
		models = append(models, body.Model)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	configOf := func(provider, models string) string {
		return fmt.Sprintf(`{"providers":{%q:{"baseUrl":%q,"apiKey":"k","api":"completions","models":[%s]}}}`, provider, srv.URL, models)
	}
	for _, tc := range []struct {
		name, config string
		want         config.ModelRef
		notice       bool
	}{
		{"provider removed", configOf("beta", `{"id":"m2"}`), config.ModelRef{Provider: "beta", Model: "m2"}, true},
		{"model removed", configOf("alpha", `{"id":"m3"}`), config.ModelRef{Provider: "alpha", Model: "m3"}, true},
		{"no models left", configOf("alpha", ``), config.ModelRef{Provider: "alpha", Model: "m1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newReloadApp(t, forcedFlags{})
			defer a.cancel()
			write := func(content string) {
				t.Helper()
				if err := os.WriteFile(a.configPath, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				bumpMTime(t, a.configPath)
			}
			write(configOf("alpha", `{"id":"m1"}`))
			captureStderr(t, a.reloadConfig)
			a.sm = session.LoadSessionManager("", a.modelRef)
			conv := a.sm.Active()

			mu.Lock()
			models = nil
			mu.Unlock()
			write(tc.config + "\n") // another size, as the modification time may be the same
			var out string
			captureStderr(t, func() { out = captureStdout(t, func() { a.runTurn(conv, "hi") }) })
			if conv.Model != tc.want || a.sm.DefaultModel != tc.want {
				t.Errorf("model = %+v, default = %+v; want %+v", conv.Model, a.sm.DefaultModel, tc.want)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(models) == 0 || models[0] != tc.want.Model {
				t.Errorf("requests went to %q, want %s", models, tc.want.Model)
			}
			if strings.Contains(out, "no longer in the config") != tc.notice {
				t.Errorf("output %q; want a notice of the change: %v", out, tc.notice)
			}
		})
	}
}
