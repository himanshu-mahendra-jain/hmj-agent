package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// writeConfigFile writes content to a temp config file with the given mode and returns its path.
func writeConfigFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestSetProviderAPIAtTheSameTime checks that protocols saved for several providers at once, as a
// health check does, are all in the file afterwards.
func TestSetProviderAPIAtTheSameTime(t *testing.T) {
	const n = 20
	var providers []string
	for i := range n {
		providers = append(providers, fmt.Sprintf(`"p%d":{"baseUrl":"https://p%d.example/v1","models":[{"id":"m"}]}`, i, i))
	}
	path := writeConfigFile(t, `{"providers":{`+strings.Join(providers, ",")+`}}`, 0o600)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if err := SetProviderAPI(path, fmt.Sprintf("p%d", i), APICompletions); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range cfg.Providers {
		if p.API != APICompletions {
			t.Errorf("the protocol of %s was lost", name)
		}
	}
}

// TestSetProviderAPILeavesANullAPI checks that "api": null counts as set, as any other value does,
// so the member is not written a second time.
func TestSetProviderAPILeavesANullAPI(t *testing.T) {
	path := writeConfigFile(t, `{"providers":{"p":{"baseUrl":"https://p.example/v1","api":null,"models":[{"id":"m"}]}}}`, 0o600)
	if err := SetProviderAPI(path, "p", APICompletions); !errors.Is(err, ErrProviderAPISet) {
		t.Errorf("err = %v, want ErrProviderAPISet", err)
	}
}

func TestSetProviderAPI(t *testing.T) {
	t.Run("inserts on its own line with the object's indentation", func(t *testing.T) {
		in := "{\n  \"providers\": {\n    \"a\": {\n      \"baseUrl\": \"https://a.example/v1\",\n      \"apiKey\": \"k\",\n      \"models\": [{ \"id\": \"m\" }]\n    },\n    \"b\": {\n      \"baseUrl\": \"https://b.example/v1\",\n      \"models\": [{ \"id\": \"m\" }]\n    }\n  }\n}\n"
		path := writeConfigFile(t, in, 0o600)
		if err := SetProviderAPI(path, "b", "anthropic"); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(path)
		want := "{\n  \"providers\": {\n    \"a\": {\n      \"baseUrl\": \"https://a.example/v1\",\n      \"apiKey\": \"k\",\n      \"models\": [{ \"id\": \"m\" }]\n    },\n    \"b\": {\n      \"api\": \"anthropic\",\n      \"baseUrl\": \"https://b.example/v1\",\n      \"models\": [{ \"id\": \"m\" }]\n    }\n  }\n}\n"
		if string(got) != want {
			t.Errorf("file after SetProviderAPI:\n%s\nwant:\n%s", got, want)
		}
		cfg, err := LoadConfig(path)
		if err != nil || cfg.Providers["b"].API != "anthropic" || cfg.Providers["a"].API != "" {
			t.Errorf("reloaded config = %+v, %v", cfg.Providers, err)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("mode = %o, want 600", fi.Mode().Perm())
		}
	})

	t.Run("one-line object and tabs", func(t *testing.T) {
		in := "{\n\t\"providers\": {\n\t\t\"p\": { \"baseUrl\": \"https://p.example/v1\", \"models\": [{ \"id\": \"m\" }] }\n\t}\n}\n"
		path := writeConfigFile(t, in, 0o644)
		if err := SetProviderAPI(path, "p", "completions"); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(path)
		want := "{\n\t\"providers\": {\n\t\t\"p\": { \"api\": \"completions\", \"baseUrl\": \"https://p.example/v1\", \"models\": [{ \"id\": \"m\" }] }\n\t}\n}\n"
		if string(got) != want {
			t.Errorf("file after SetProviderAPI:\n%s\nwant:\n%s", got, want)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
			t.Errorf("mode = %o, want the original 644", fi.Mode().Perm())
		}
	})

	t.Run("a linked config stays a link and its target is rewritten", func(t *testing.T) {
		in := "{\n  \"providers\": {\n    \"p\": {\n      \"baseUrl\": \"https://p.example/v1\",\n      \"models\": [{ \"id\": \"m\" }]\n    }\n  }\n}\n"
		target := writeConfigFile(t, in, 0o640)
		link := filepath.Join(t.TempDir(), "config.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if err := SetProviderAPI(link, "p", "anthropic"); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("the config path is no longer a symbolic link: %v, %v", fi, err)
		}
		cfg, err := LoadConfig(target)
		if err != nil || cfg.Providers["p"].API != "anthropic" {
			t.Errorf("config read from the link's target = %+v, %v; want api anthropic", cfg.Providers, err)
		}
		if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o640 {
			t.Errorf("target mode = %o, want the original 640", fi.Mode().Perm())
		}
		if left, _ := filepath.Glob(filepath.Join(filepath.Dir(link), "config.json.*")); len(left) != 0 {
			t.Errorf("temporary files left beside the link: %v", left)
		}
	})

	t.Run("provider names needing pointer escapes", func(t *testing.T) {
		in := "{\n  \"providers\": {\n    \"my/proxy~1\": {\n      \"baseUrl\": \"https://p.example/v1\",\n      \"models\": [{ \"id\": \"m\" }]\n    }\n  }\n}\n"
		path := writeConfigFile(t, in, 0o600)
		if err := SetProviderAPI(path, "my/proxy~1", "responses"); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path)
		if err != nil || cfg.Providers["my/proxy~1"].API != "responses" {
			t.Errorf("reloaded config = %+v, %v", cfg.Providers, err)
		}
	})

	t.Run("unknown provider leaves the file alone", func(t *testing.T) {
		in := "{\n  \"providers\": {\n    \"p\": {\n      \"baseUrl\": \"https://p.example/v1\",\n      \"models\": [{ \"id\": \"m\" }]\n    }\n  }\n}\n"
		path := writeConfigFile(t, in, 0o600)
		if err := SetProviderAPI(path, "other", "responses"); err == nil {
			t.Fatal("want an error for an unknown provider")
		}
		if got, _ := os.ReadFile(path); string(got) != in {
			t.Error("file changed")
		}
	})

	t.Run("provider that already sets api is not touched", func(t *testing.T) {
		in := "{\n  \"providers\": {\n    \"p\": {\n      \"baseUrl\": \"https://p.example/v1\",\n      \"api\": \"\",\n      \"models\": [{ \"id\": \"m\" }]\n    }\n  }\n}\n"
		path := writeConfigFile(t, in, 0o600)
		if err := SetProviderAPI(path, "p", "responses"); !errors.Is(err, ErrProviderAPISet) {
			t.Fatalf("err = %v, want ErrProviderAPISet", err)
		}
		if got, _ := os.ReadFile(path); string(got) != in {
			t.Error("file changed")
		}
	})

	t.Run("an unknown protocol is refused", func(t *testing.T) {
		in := "{\n  \"providers\": {\n    \"p\": {\n      \"baseUrl\": \"https://p.example/v1\",\n      \"models\": [{ \"id\": \"m\" }]\n    }\n  }\n}\n"
		path := writeConfigFile(t, in, 0o600)
		if err := SetProviderAPI(path, "p", "telepathy"); err == nil {
			t.Fatal("want the rewritten config to fail validation")
		}
		if got, _ := os.ReadFile(path); string(got) != in {
			t.Error("file changed")
		}
	})

	t.Run("missing file", func(t *testing.T) {
		if err := SetProviderAPI(filepath.Join(t.TempDir(), "none.json"), "p", "responses"); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("err = %v, want not-exist", err)
		}
	})
}
