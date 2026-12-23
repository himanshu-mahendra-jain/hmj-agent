package config

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// These errors report a failed model lookup. Callers check them with errors.Is.
var (
	ErrUnknownProvider    = errors.New("unknown provider")
	ErrModelNotConfigured = errors.New("model not configured")
	ErrNoModels           = errors.New("no models configured")
)

// devVersion is reported by every build that is not an exact release: built between tags,
// with uncommitted changes, or without build info (go run, go test).
const devVersion = "dev"

// VersionString returns the version reported by --version with the VCS revision recorded in the
// build info, if any, e.g. "1.0.3 (1eea0d8)" or "dev (1eea0d8, dirty)". The version comes from the
// git tag go build stamps into the binary; the source contains no version number.
func VersionString() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return devVersion
	}
	return formatVersion(releaseVersion(info.Main.Version), info.Settings)
}

// releaseVersion turns the main module version from the build info into the reported version.
// Only an exact release tag counts: "v1.0.3" becomes "1.0.3", while "(devel)", a pseudo-version
// such as "v1.0.4-0.20261013154203-2fb9d1ac2b71" and a "+dirty" build all become devVersion.
// go build only stamps valid semantic versions, so no further parsing is needed. It stamps a
// v2 or later tag only because the module path ends in /v2, as Go requires of major versions.
func releaseVersion(v string) string {
	if after, ok := strings.CutPrefix(v, "v"); ok && !strings.ContainsAny(after, "-+") {
		return after
	}
	return devVersion
}

// formatVersion appends the short VCS revision and a dirty marker from the build settings to base.
func formatVersion(base string, settings []debug.BuildSetting) string {
	var revision string
	var dirty bool
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if revision == "" {
		return base
	}
	meta := revision[:min(len(revision), 7)]
	if dirty {
		meta += ", dirty"
	}
	return base + " (" + meta + ")"
}

// Config is the parsed configuration file: whether the accessibility, high-contrast and
// light-background display modes are on, and the providers keyed by name.
type Config struct {
	Accessibility   bool                `json:"accessibility,omitempty"`
	HighContrast    bool                `json:"highContrast,omitempty"`
	LightBackground bool                `json:"lightBackground,omitempty"`
	Providers       map[string]Provider `json:"providers"`
}

// Provider is an API endpoint with its base URL, API key, wire protocol and the models it serves.
type Provider struct {
	BaseURL string  `json:"baseUrl"`
	APIKey  string  `json:"apiKey"`
	API     string  `json:"api,omitempty"`
	Models  []Model `json:"models"`
}

// These are the wire protocols that Provider.API may name.
const (
	APIResponses   = "responses"   // OpenAI Responses API (POST /responses)
	APICompletions = "completions" // OpenAI Chat Completions (POST /chat/completions), spoken by most local servers
	APIAnthropic   = "anthropic"   // Anthropic Messages API (POST /v1/messages)
	APIGemini      = "gemini"      // Google Gemini Interactions API (POST /v1beta/interactions)
)

// geminiHost is the hostname of Google's native Gemini API. Its OpenAI-compatible endpoint is on
// the same host under an /openai path segment, and the Interactions API is on the same host at
// /v1beta/interactions.
const geminiHost = "generativelanguage.googleapis.com"

// These are the sources that Provider.WireAPISource reports. The chat package adds "probed" for a
// protocol found by probing the endpoint.
const (
	SourceExplicit = "explicit" // the provider's "api" field
	SourceURL      = "url"      // a rule on the base URL
	SourceDefault  = "default"  // nothing matched; only this source may be probed
)

// WireAPI resolves the effective wire protocol for the provider. See WireAPISource.
func (p Provider) WireAPI() string {
	api, _ := p.WireAPISource()
	return api
}

// WireAPISource resolves the wire protocol and reports where it came from. An explicit "api" field
// takes precedence, with source "explicit"; its case is ignored, and LoadConfig has checked its
// value. When the field is empty the base URL decides, with source "url". A Google Generative
// Language URL selects Gemini, or Chat Completions when it targets the /openai compatibility path,
// which supports only chat completions. A /chat/completions or /completions suffix names the
// endpoint, so it selects Chat Completions whatever comes before it, such as the /anthropic of a
// proxy's route. "anthropic" anywhere else in the URL, or a /messages suffix, selects Anthropic.
// Anything else defaults to the OpenAI Responses API with source "default", the only case where
// the endpoint may be probed.
func (p Provider) WireAPISource() (api, source string) {
	if api := strings.ToLower(strings.TrimSpace(p.API)); api != "" {
		return api, SourceExplicit
	}
	trimmed := strings.ToLower(strings.TrimRight(p.BaseURL, "/"))
	switch {
	case strings.Contains(trimmed, geminiHost):
		if strings.Contains(trimmed, "/openai") {
			return APICompletions, SourceURL
		}
		return APIGemini, SourceURL
	case strings.HasSuffix(trimmed, "/chat/completions") || strings.HasSuffix(trimmed, "/completions"):
		return APICompletions, SourceURL
	case strings.Contains(trimmed, "anthropic") || strings.HasSuffix(trimmed, "/messages"):
		return APIAnthropic, SourceURL
	}
	return APIResponses, SourceDefault
}

// Model is a model offered by a provider. ID is the name sent to the API and Name is an optional
// display label.
type Model struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// MaxOutputTokens caps the tokens the model may generate per response. Unset, Anthropic uses
	// its default of 64000 and the other protocols send no limit.
	MaxOutputTokens int `json:"maxOutputTokens,omitzero"`
	// Effort sets how much reasoning the model spends: none, minimal, low, medium, high, xhigh or
	// max, OpenAI's levels; other providers get the nearest level they take. Unset means the
	// provider default.
	Effort string `json:"effort,omitempty"`
	// Thinking controls reasoning. "" or "adaptive" (the default) requests reasoning from the
	// provider and keeps it in the transcript; "off" sends no reasoning parameters, for models or
	// compatible endpoints that reject them.
	Thinking string `json:"thinking,omitempty"`
	// ThinkingDisplay "titles" asks Anthropic for short titles of what the model is working on in
	// place of summaries of its reasoning. Unset means summaries. Titles are a beta feature that a
	// compatible endpoint may reject. Other protocols ignore the option.
	ThinkingDisplay string `json:"thinkingDisplay,omitempty"`
	// Speed "fast" asks Anthropic for fast mode: faster output at premium pricing, on the models
	// that offer it. Unset means standard speed. Other protocols ignore it.
	Speed string `json:"speed,omitempty"`
}

// ThinkingEnabled reports whether reasoning parameters should be sent for the model. It is true
// unless the model sets thinking to "off".
func (m Model) ThinkingEnabled() bool {
	return m.Thinking != "off"
}

// DisplayName returns Name when it is set and ID otherwise.
func (m Model) DisplayName() string {
	if m.Name != "" {
		return m.Name
	}
	return m.ID
}

// ModelRef identifies a model by its provider name and model ID.
type ModelRef struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// DefaultSessionDir returns the session directory, which contains the conversations of the project.
// HMJ_SESSIONS names it when set. Otherwise it is ~/.hmj/projects/<project-slug>, where the slug is
// derived from the project root, so every run in a project uses the same directory.
func DefaultSessionDir() string {
	if path := os.Getenv("HMJ_SESSIONS"); path != "" {
		return path
	}

	var root string
	if wd, err := os.Getwd(); err == nil {
		root = findProjectRoot(wd, func(path string) bool {
			_, err := os.Stat(path)
			return err == nil
		})
	}
	if realRoot, err := filepath.EvalSymlinks(root); err == nil && realRoot != "" {
		root = realRoot
	}

	hash := sha256.Sum256([]byte(root))
	slug := fmt.Sprintf("%s-%x", sanitizeProjectSlug(filepath.Base(root)), hash[:6])

	configPath := DefaultConfigPath()
	dir := filepath.Dir(configPath)
	return filepath.Join(dir, "projects", slug)
}

// findProjectRoot returns the nearest directory, from the working directory wd upwards, that has a
// .git entry: a directory in an ordinary clone, a file in a worktree or submodule. Without one it
// returns wd. exists reports whether there is a file or directory at a path.
func findProjectRoot(wd string, exists func(path string) bool) string {
	dir := wd
	for {
		if exists(filepath.Join(dir, ".git")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return wd
}

func sanitizeProjectSlug(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	s := strings.Trim(b.String(), "_-")
	if s == "" {
		return "project"
	}
	return s
}

// DefaultConfigPath returns the config file location: the HMJ_CONFIG path when set, otherwise
// ~/.hmj/config.json.
func DefaultConfigPath() string {
	if path := os.Getenv("HMJ_CONFIG"); path != "" {
		return path
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "config.json"
	}

	primary := filepath.Join(home, ".hmj", "config.json")
	return primary
}

// ErrEmptyConfig reports a config file that exists but is empty.
var ErrEmptyConfig = errors.New("config file is empty")

// LoadConfig reads and validates the config file at path. A key hmj does not know, such as a
// misspelt or removed setting, is an error rather than ignored.
func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Config{}, fmt.Errorf("config file not found: %w", err)
		}
		return Config{}, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return Config{}, fmt.Errorf("%s: %w", path, ErrEmptyConfig)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := cfg.validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// validEfforts are the reasoning effort levels a model may set.
var validEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// validThinking are the values a model's thinking option may take.
var validThinking = []string{"", "adaptive", "off"}

// validThinkingDisplays are the values a model's thinkingDisplay option may take.
var validThinkingDisplays = []string{"", "titles"}

// validSpeeds are the values a model's speed option may take.
var validSpeeds = []string{"", "fast"}

// validate checks that every provider has an HTTP base URL and a known wire protocol, and that
// every model has an ID of its own within the provider and valid options.
func (c Config) validate() error {
	for _, name := range slices.Sorted(maps.Keys(c.Providers)) {
		p := c.Providers[name]
		if p.BaseURL == "" {
			return errors.New("provider " + name + " has no baseUrl")
		}
		if u, err := url.Parse(p.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("provider %s has an invalid baseUrl %q (it must be an http:// or https:// address)", name, p.BaseURL)
		}
		if api := strings.ToLower(strings.TrimSpace(p.API)); api != "" {
			switch api {
			case APIResponses, APICompletions, APIAnthropic, APIGemini:
			default:
				return fmt.Errorf("provider %s has unknown api %q (valid options: %s, %s, %s, %s)", name, p.API, APIResponses, APICompletions, APIAnthropic, APIGemini)
			}
		}
		seen := make(map[string]bool, len(p.Models))
		for _, m := range p.Models {
			if m.ID == "" {
				return fmt.Errorf("provider %s has a model without an id", name)
			}
			// A model is chosen by its ID, so a second entry with the same one could never be used.
			if seen[m.ID] {
				return fmt.Errorf("provider %s lists model %s twice", name, m.ID)
			}
			seen[m.ID] = true
			if m.Effort != "" && !slices.Contains(validEfforts, m.Effort) {
				return fmt.Errorf("provider %s model %s has unknown effort %q (valid options: %s)", name, m.ID, m.Effort, strings.Join(validEfforts, ", "))
			}
			if !slices.Contains(validThinking, m.Thinking) {
				return fmt.Errorf("provider %s model %s has unknown thinking %q (valid options: adaptive, off)", name, m.ID, m.Thinking)
			}
			if !slices.Contains(validThinkingDisplays, m.ThinkingDisplay) {
				return fmt.Errorf("provider %s model %s has unknown thinkingDisplay %q (valid options: titles)", name, m.ID, m.ThinkingDisplay)
			}
			if !slices.Contains(validSpeeds, m.Speed) {
				return fmt.Errorf("provider %s model %s has unknown speed %q (valid options: fast)", name, m.ID, m.Speed)
			}
			if m.MaxOutputTokens < 0 {
				return fmt.Errorf("provider %s model %s has negative maxOutputTokens %d", name, m.ID, m.MaxOutputTokens)
			}
		}
	}
	return nil
}

// CreateStarterConfig writes template to path for a first run, creating the directory with
// mode 0700 and the file with mode 0600. It fills a missing or empty file only: a file with
// content is left untouched and reported as fs.ErrExist.
func CreateStarterConfig(path string, template []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if fi, err := f.Stat(); err != nil || fi.Size() > 0 {
		return errors.Join(cmp.Or(err, fs.ErrExist), f.Close())
	}
	// An empty file that existed before the call keeps its old mode, so the mode is set here: the
	// user's API key goes into this file.
	if err := f.Chmod(0o600); err != nil {
		return errors.Join(err, f.Close())
	}
	if _, err := f.Write(template); err != nil {
		return errors.Join(err, f.Close())
	}
	return f.Close()
}

// UnsetKeyVars describes each provider whose apiKey names an environment variable ("$NAME")
// that is unset or empty, so requests to it would go out without a key.
func UnsetKeyVars(cfg Config) []string {
	var notes []string
	for _, name := range slices.Sorted(maps.Keys(cfg.Providers)) {
		envVar, ok := strings.CutPrefix(string(cfg.Providers[name].APIKey), "$")
		if ok && os.Getenv(envVar) == "" {
			notes = append(notes, fmt.Sprintf("provider %s: apiKey refers to $%s, which is not set", name, envVar))
		}
	}
	return notes
}

// ReloadConfig reloads configuration from path. If loading fails or results in no providers or no
// models, the current configuration is retained and an error is returned.
func ReloadConfig(path string, current Config) (Config, error) {
	newCfg, err := LoadConfig(path)
	if err != nil {
		return current, err
	}
	if len(newCfg.Providers) == 0 {
		return current, errors.New("no providers configured in " + path)
	}
	if len(newCfg.AllModels()) == 0 {
		return current, errors.New("no models configured in " + path)
	}
	return newCfg, nil
}

// Resolve returns the provider that ref names, or an error if the provider or model is not
// configured.
func (c Config) Resolve(ref ModelRef) (Provider, error) {
	p, _, err := c.ResolveModel(ref)
	return p, err
}

// ResolveModel returns the provider and model that ref names, or an error if either is not
// configured.
func (c Config) ResolveModel(ref ModelRef) (Provider, Model, error) {
	p, ok := c.Providers[ref.Provider]
	if !ok {
		return Provider{}, Model{}, fmt.Errorf("%w: %s", ErrUnknownProvider, ref.Provider)
	}

	for _, model := range p.Models {
		if model.ID == ref.Model {
			return p, model, nil
		}
	}

	return Provider{}, Model{}, fmt.Errorf("%w: %s/%s", ErrModelNotConfigured, ref.Provider, ref.Model)
}

// DefaultModel returns the first model in AllModels order, or an error when no models are
// configured.
func (c Config) DefaultModel() (ModelRef, error) {
	all := c.AllModels()
	if len(all) > 0 {
		return all[0], nil
	}
	return ModelRef{}, ErrNoModels
}

// AllModels lists every configured model, with providers in sorted name order.
func (c Config) AllModels() []ModelRef {
	providers := slices.Sorted(maps.Keys(c.Providers))

	var list []ModelRef
	for _, pName := range providers {
		p := c.Providers[pName]
		for _, m := range p.Models {
			list = append(list, ModelRef{Provider: pName, Model: m.ID})
		}
	}
	return list
}

// FindModel resolves a user query to one model. The query may be a 1-based index into AllModels, a
// provider/model pair, a model ID or a display name. Matching is case-insensitive, and an ambiguous
// query is an error.
func (c Config) FindModel(query string) (ModelRef, error) {
	query = strings.TrimSpace(query)
	all := c.AllModels()
	if len(all) == 0 {
		return ModelRef{}, ErrNoModels
	}

	if ref, ok := findModelByIndex(all, query); ok {
		return ref, nil
	}
	if ref, ok := findModelByProviderModel(all, query); ok {
		return ref, nil
	}
	if ref, ok, err := uniqueModelMatch(matchModelsByID(all, query), query, "ambiguous model"); ok || err != nil {
		return ref, err
	}
	if ref, ok, err := uniqueModelMatch(c.matchModelsByDisplayName(all, query), query, "ambiguous model name"); ok || err != nil {
		return ref, err
	}
	if ref, ok, err := uniqueModelMatch(c.matchModelsBySubstring(all, query), query, "ambiguous query"); ok || err != nil {
		return ref, err
	}

	return ModelRef{}, fmt.Errorf("no model matching %q found", query)
}

// findModelByIndex returns the model at the 1-based index named by query, if query is one.
// The whole query must be the number: "2fast/gpt" names a model, not index 2.
func findModelByIndex(all []ModelRef, query string) (ModelRef, bool) {
	if idx, err := strconv.Atoi(query); err == nil && idx >= 1 && idx <= len(all) {
		return all[idx-1], true
	}
	return ModelRef{}, false
}

// findModelByProviderModel returns the model whose "provider/model" equals query, ignoring case.
func findModelByProviderModel(all []ModelRef, query string) (ModelRef, bool) {
	for _, ref := range all {
		if strings.EqualFold(ref.Provider+"/"+ref.Model, query) {
			return ref, true
		}
	}
	return ModelRef{}, false
}

// matchModelsByID returns the models whose model ID equals query, ignoring case.
func matchModelsByID(all []ModelRef, query string) []ModelRef {
	var matches []ModelRef
	for _, ref := range all {
		if strings.EqualFold(ref.Model, query) {
			matches = append(matches, ref)
		}
	}
	return matches
}

// matchModelsByDisplayName returns the models whose configured display name equals query,
// ignoring case.
func (c Config) matchModelsByDisplayName(all []ModelRef, query string) []ModelRef {
	var matches []ModelRef
	for _, ref := range all {
		if _, m, err := c.ResolveModel(ref); err == nil && m.Name != "" {
			if strings.EqualFold(m.Name, query) {
				matches = append(matches, ref)
			}
		}
	}
	return matches
}

// matchModelsBySubstring returns the models whose "provider/model" or display name contains
// query, ignoring case.
func (c Config) matchModelsBySubstring(all []ModelRef, query string) []ModelRef {
	var matches []ModelRef
	queryLower := strings.ToLower(query)
	for _, ref := range all {
		fullName := strings.ToLower(ref.Provider + "/" + ref.Model)
		var nameLower string
		if _, m, err := c.ResolveModel(ref); err == nil && m.Name != "" {
			nameLower = strings.ToLower(m.Name)
		}
		if strings.Contains(fullName, queryLower) || (nameLower != "" && strings.Contains(nameLower, queryLower)) {
			matches = append(matches, ref)
		}
	}
	return matches
}

// uniqueModelMatch returns the sole match. It reports ok=false with no error when nothing
// matched, and an error naming every candidate, prefixed by kind, when several did.
func uniqueModelMatch(matches []ModelRef, query, kind string) (ModelRef, bool, error) {
	switch {
	case len(matches) == 1:
		return matches[0], true, nil
	case len(matches) > 1:
		return ModelRef{}, false, fmt.Errorf("%s %q matched: %s", kind, query, modelRefList(matches))
	}
	return ModelRef{}, false, nil
}

// modelRefList renders models as a comma-separated "provider/model" list.
func modelRefList(matches []ModelRef) string {
	var list []string
	for _, m := range matches {
		list = append(list, m.Provider+"/"+m.Model)
	}
	return strings.Join(list, ", ")
}

// ResolveAPIKey expands a value of the form $NAME to that environment variable. Any other value is
// returned unchanged. The name is looked up directly, never passed to a shell, so a value such
// as "$(cmd)" names a (missing) variable rather than running cmd.
func ResolveAPIKey(value string) string {
	if after, ok := strings.CutPrefix(value, "$"); ok {
		return os.Getenv(after)
	}
	return value
}

// SecurityWarnings lists the ways the config at path could expose an API key: the file is readable
// by other users while it contains a literal key (not a $VAR reference), or a provider sends a key
// over plain HTTP to a host other than this machine.
func SecurityWarnings(path string, cfg Config) []string {
	var warnings []string
	names := slices.Sorted(maps.Keys(cfg.Providers))
	literal := slices.ContainsFunc(names, func(name string) bool {
		key := cfg.Providers[name].APIKey
		return key != "" && !strings.HasPrefix(string(key), "$")
	})
	if fi, err := os.Stat(path); err == nil && literal && fi.Mode().Perm()&0o077 != 0 {
		warnings = append(warnings, fmt.Sprintf("%s contains an API key and is readable by other users (mode %04o); run: chmod 600 %s",
			path, fi.Mode().Perm(), path))
	}
	for _, name := range names {
		p := cfg.Providers[name]
		u, err := url.Parse(p.BaseURL)
		if err != nil || !strings.EqualFold(u.Scheme, "http") || ResolveAPIKey(p.APIKey) == "" || isLoopbackHost(u.Hostname()) {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("provider %s sends its API key unencrypted to %s; use an https:// baseUrl", name, u.Host))
	}
	return warnings
}

// isLoopbackHost reports whether host names this machine.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// ErrProviderAPISet reports that the provider already has an "api" field.
var ErrProviderAPISet = errors.New("provider already sets \"api\"")

// setProviderAPIMu makes SetProviderAPI's read, change and write of the file one step. A health
// check probes several providers at the same time, and without it one result would overwrite
// another.
var setProviderAPIMu sync.Mutex

// SetProviderAPI writes "api": api into the named provider's object in the config file at
// path, so a protocol found by probing is not probed again. Everything else in the file is
// kept byte for byte: the user's key order, spacing and indentation. The provider must exist
// and must not already set "api". The rewritten file must load as a valid config before it
// replaces the original, which keeps its permissions.
func SetProviderAPI(path, provider, api string) error {
	setProviderAPIMu.Lock()
	defer setProviderAPIMu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	offset, err := providerObjectStart(data, provider)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	// Insert the member right after the opening brace, on its own line when the object's
	// members are on their own lines, with their indentation.
	rest := data[offset:]
	indent, ownLine := memberIndent(rest)
	trailing := ","
	if next := bytes.TrimLeft(rest, " \t\r\n"); len(next) > 0 && next[0] == '}' {
		trailing = "" // the object was empty
	}
	var out bytes.Buffer
	out.Write(data[:offset])
	if ownLine {
		fmt.Fprintf(&out, "\n%s%q: %q%s", indent, "api", api, trailing)
	} else {
		fmt.Fprintf(&out, " %q: %q%s", "api", api, trailing)
	}
	out.Write(rest)

	var cfg Config
	// An existing "api" member was refused above, so the inserted one is not a duplicate and a
	// failure here comes from the file's own content.
	if err := json.Unmarshal(out.Bytes(), &cfg); err != nil {
		return fmt.Errorf("%s: rewritten config does not parse: %w", path, err)
	}
	if err := cfg.validate(); err != nil {
		return fmt.Errorf("%s: rewritten config is invalid: %w", path, err)
	}
	return writeFilePreservingMode(path, out.Bytes())
}

// providerObjectStart returns the byte offset just past the opening brace of the provider's
// object in data, and ErrProviderAPISet when that object already has an "api" member.
func providerObjectStart(data []byte, provider string) (int, error) {
	escaped := strings.NewReplacer("~", "~0", "/", "~1").Replace(provider)
	objectPtr := jsontext.Pointer("/providers/" + escaped)
	apiPtr := objectPtr + "/api"
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	offset := -1
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return 0, err
		}
		switch {
		case tok.Kind() == '{' && dec.StackPointer() == objectPtr:
			offset = int(dec.InputOffset())
		case tok.Kind() == '"' && dec.StackPointer() == apiPtr:
			return 0, ErrProviderAPISet
		}
	}
	if offset < 0 {
		return 0, fmt.Errorf("provider %q not found", provider)
	}
	return offset, nil
}

// memberIndent looks at what follows an object's opening brace: when the first member starts
// on a new line it returns that line's indentation and true, otherwise "" and false.
func memberIndent(rest []byte) (string, bool) {
	i := 0
	for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
		i++
	}
	if i >= len(rest) || (rest[i] != '\n' && rest[i] != '\r') {
		return "", false
	}
	for i < len(rest) && (rest[i] == '\n' || rest[i] == '\r') {
		i++
	}
	start := i
	for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
		i++
	}
	return string(rest[start:i]), true
}

// writeFilePreservingMode replaces the file at path atomically, keeping its permissions
// (0600 for a file that does not exist). When path is a symbolic link, the file it points to is
// the one replaced: a config kept in a dotfiles directory is linked into place, and a rename
// over the link would leave that directory with the old content and the link gone.
func writeFilePreservingMode(path string, data []byte) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // This does nothing once the rename has moved the file.
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(err, tmp.Close())
	}
	// Without the sync, a power cut just after the rename could leave the config empty.
	if err := tmp.Sync(); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
