package cmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// clearWorktreeEnv resets the env vars and globals that loadWorktreeConfig
// reads, so tests start from defaults plus whatever stubs they install.
func clearWorktreeEnv() {
	os.Unsetenv("WORKTREE_ROOT")
	os.Unsetenv("WORKTREE_STRATEGY")
	os.Unsetenv("WORKTREE_PATTERN")
	os.Unsetenv("WORKTREE_SEPARATOR")
	os.Setenv("WT_CONFIG", "/nonexistent/config.toml")
	configFlag = ""
}

// stubGitConfig makes loadWorktreeConfig read wt.* keys from the given scoped
// maps instead of the host's real git config.
func stubGitConfig(scoped map[string]string) {
	gitConfigFn = func(args ...string) (string, error) {
		scope := args[0]
		if out, ok := scoped[scope]; ok {
			return out, nil
		}
		return "", errors.New("no wt.* keys in scope")
	}
}

func TestParseGitConfigEntries(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want map[string][]string
	}{
		{
			name: "scalar and multi-valued entries",
			raw:  "wt.worktrees.strategy\nsibling-repo\x00wt.hook.postcreate\necho one\x00wt.hook.postcreate\necho two\x00",
			want: map[string][]string{
				"wt.worktrees.strategy": {"sibling-repo"},
				"wt.hook.postcreate":    {"echo one", "echo two"},
			},
		},
		{
			name: "empty value is kept",
			raw:  "wt.worktrees.separator\n\x00",
			want: map[string][]string{
				"wt.worktrees.separator": {""},
			},
		},
		{
			name: "empty input",
			raw:  "",
			want: map[string][]string{},
		},
		{
			name: "record without newline is skipped",
			raw:  "wt.worktrees.root\x00wt.worktrees.strategy\nsibling-repo\x00",
			want: map[string][]string{
				"wt.worktrees.strategy": {"sibling-repo"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseGitConfigEntries(tt.raw)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseGitConfigEntries() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReadGitConfigScope(t *testing.T) {
	orig := gitConfigFn
	t.Cleanup(func() { gitConfigFn = orig })

	t.Run("passes scope and regexp to git", func(t *testing.T) {
		gitConfigFn = func(args ...string) (string, error) {
			want := []string{"--global", "-z", "--get-regexp", `^wt\.`}
			if !reflect.DeepEqual(args, want) {
				t.Errorf("gitConfigFn args = %v, want %v", args, want)
			}
			return "wt.worktrees.strategy\nsibling-repo\x00", nil
		}
		got := readGitConfigScope("--global")
		if vals := got["wt.worktrees.strategy"]; len(vals) != 1 || vals[0] != "sibling-repo" {
			t.Errorf("readGitConfigScope() = %v, want strategy sibling-repo", got)
		}
	})

	t.Run("returns nil when git errors (no entries)", func(t *testing.T) {
		gitConfigFn = func(args ...string) (string, error) {
			return "", errors.New("exit status 1")
		}
		if got := readGitConfigScope("--system"); got != nil {
			t.Errorf("readGitConfigScope() = %v, want nil", got)
		}
	})

	t.Run("returns nil on empty output", func(t *testing.T) {
		gitConfigFn = func(args ...string) (string, error) {
			return "", nil
		}
		if got := readGitConfigScope("--local"); got != nil {
			t.Errorf("readGitConfigScope() = %v, want nil", got)
		}
	})
}

func TestLoadWorktreeConfigGitConfig(t *testing.T) {
	origRoot := worktreeRoot
	origStrategy := worktreeStrategy
	origPattern := worktreePattern
	origSeparator := worktreeSeparator
	origSources := configSources
	origHooks := worktreeHooks
	origGitConfigFn := gitConfigFn
	origGitRepoRootFn := gitRepoRootFn

	t.Cleanup(func() {
		worktreeRoot = origRoot
		worktreeStrategy = origStrategy
		worktreePattern = origPattern
		worktreeSeparator = origSeparator
		configSources = origSources
		worktreeHooks = origHooks
		gitConfigFn = origGitConfigFn
		gitRepoRootFn = origGitRepoRootFn
	})

	t.Run("global git config beats config file", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "config.toml")
		if err := os.WriteFile(cfgPath, []byte(`strategy = "parent-worktrees"
`), 0o644); err != nil {
			t.Fatal(err)
		}
		clearWorktreeEnv()
		os.Setenv("WT_CONFIG", cfgPath)
		gitRepoRootFn = func() (string, error) { return tmpDir, nil }
		stubGitConfig(map[string]string{
			"--global": "wt.worktrees.strategy\nsibling-repo\x00",
		})

		loadWorktreeConfig()

		if worktreeStrategy != "sibling-repo" {
			t.Errorf("worktreeStrategy = %q, want sibling-repo (git config global beats config file)", worktreeStrategy)
		}
		wantSource := "git config (global): wt.worktrees.strategy"
		if configSources.Strategy != wantSource {
			t.Errorf("configSources.Strategy = %q, want %q", configSources.Strategy, wantSource)
		}
	})

	t.Run("local git config beats repo and global config", func(t *testing.T) {
		repoDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(repoDir, ".wt.toml"), []byte(`strategy = "parent-branches"
`), 0o644); err != nil {
			t.Fatal(err)
		}
		clearWorktreeEnv()
		gitRepoRootFn = func() (string, error) { return repoDir, nil }
		stubGitConfig(map[string]string{
			"--global": "wt.worktrees.strategy\nsibling-repo\x00",
			"--local":  "wt.worktrees.strategy\ninside-dotdir\x00",
		})

		loadWorktreeConfig()

		if worktreeStrategy != "inside-dotdir" {
			t.Errorf("worktreeStrategy = %q, want inside-dotdir (local beats repo config)", worktreeStrategy)
		}
		wantSource := "git config (local): wt.worktrees.strategy"
		if configSources.Strategy != wantSource {
			t.Errorf("configSources.Strategy = %q, want %q", configSources.Strategy, wantSource)
		}
	})

	t.Run("root loads from local git config unlike repo file", func(t *testing.T) {
		repoDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(repoDir, ".wt.toml"), []byte(`root = "/team/shared/root"
`), 0o644); err != nil {
			t.Fatal(err)
		}
		clearWorktreeEnv()
		gitRepoRootFn = func() (string, error) { return repoDir, nil }
		stubGitConfig(map[string]string{
			"--local": "wt.worktrees.root\n~/personal-worktrees\x00",
		})

		loadWorktreeConfig()

		home, _ := os.UserHomeDir()
		wantRoot := filepath.Join(home, "personal-worktrees")
		if worktreeRoot != wantRoot {
			t.Errorf("worktreeRoot = %q, want %q", worktreeRoot, wantRoot)
		}
		wantSource := "git config (local): wt.worktrees.root"
		if configSources.Root != wantSource {
			t.Errorf("configSources.Root = %q, want %q", configSources.Root, wantSource)
		}
	})

	t.Run("env vars beat local git config", func(t *testing.T) {
		clearWorktreeEnv()
		gitRepoRootFn = func() (string, error) { return t.TempDir(), nil }
		stubGitConfig(map[string]string{
			"--local": "wt.worktrees.strategy\ninside-dotdir\x00",
		})
		os.Setenv("WORKTREE_STRATEGY", "parent-branches")

		loadWorktreeConfig()

		if worktreeStrategy != "parent-branches" {
			t.Errorf("worktreeStrategy = %q, want parent-branches (env beats git config)", worktreeStrategy)
		}
		if configSources.Strategy != "env: WORKTREE_STRATEGY" {
			t.Errorf("configSources.Strategy = %q, want 'env: WORKTREE_STRATEGY'", configSources.Strategy)
		}
	})

	t.Run("hooks merge across scopes with local replacing lower scopes", func(t *testing.T) {
		repoDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(repoDir, ".wt.toml"), []byte(`[hooks]
post_create = ["make build"]
`), 0o644); err != nil {
			t.Fatal(err)
		}
		clearWorktreeEnv()
		gitRepoRootFn = func() (string, error) { return repoDir, nil }
		stubGitConfig(map[string]string{
			"--global": "wt.hook.postcreate\nnpm install\x00wt.hook.precreate\necho global pre\x00",
			"--local":  "wt.hook.postcreate\npnpm install\x00wt.hook.postcreate\npnpm build\x00",
		})

		loadWorktreeConfig()

		if len(worktreeHooks.PostCreate) != 2 || worktreeHooks.PostCreate[0] != "pnpm install" || worktreeHooks.PostCreate[1] != "pnpm build" {
			t.Errorf("worktreeHooks.PostCreate = %v, want [pnpm install pnpm build] (local beats repo file and global)", worktreeHooks.PostCreate)
		}
		if len(worktreeHooks.PreCreate) != 1 || worktreeHooks.PreCreate[0] != "echo global pre" {
			t.Errorf("worktreeHooks.PreCreate = %v, want [echo global pre] (kept from global)", worktreeHooks.PreCreate)
		}
	})

	t.Run("separator can be set to empty via git config", func(t *testing.T) {
		clearWorktreeEnv()
		gitRepoRootFn = func() (string, error) { return t.TempDir(), nil }
		stubGitConfig(map[string]string{
			"--local": "wt.worktrees.separator\n\x00",
		})

		loadWorktreeConfig()

		if worktreeSeparator != "" {
			t.Errorf("worktreeSeparator = %q, want empty", worktreeSeparator)
		}
	})
}

func TestSetHookValues(t *testing.T) {
	orig := worktreeHooks
	t.Cleanup(func() { worktreeHooks = orig })

	t.Run("sets values for a known hook", func(t *testing.T) {
		worktreeHooks = Hooks{}
		setHookValues("post_create", []string{"echo a", "echo b"})
		if len(worktreeHooks.PostCreate) != 2 || worktreeHooks.PostCreate[0] != "echo a" {
			t.Errorf("PostCreate = %v, want [echo a echo b]", worktreeHooks.PostCreate)
		}
	})

	t.Run("ignores empty lists to preserve lower-precedence hooks", func(t *testing.T) {
		worktreeHooks = Hooks{PostCreate: []string{"keep me"}}
		setHookValues("post_create", nil)
		setHookValues("post_create", []string{})
		if got := worktreeHooks.PostCreate; len(got) != 1 || got[0] != "keep me" {
			t.Errorf("PostCreate = %v, want [keep me]", got)
		}
	})

	t.Run("unknown hook name is a no-op", func(t *testing.T) {
		worktreeHooks = Hooks{}
		setHookValues("post_frobnicate", []string{"echo x"})
		if worktreeHooks.PostCreate != nil && worktreeHooks.PostRemove != nil {
			t.Errorf("expected no-op for unknown hook, got %v", worktreeHooks)
		}
	})
}

func TestValidateGitConfigKey(t *testing.T) {
	valid := []string{
		"wt.worktrees.root",
		"wt.worktrees.strategy",
		"wt.worktrees.pattern",
		"wt.worktrees.separator",
		"wt.hook.preCreate",
		"wt.hook.postCreate",
		"wt.hook.preCheckout",
		"wt.hook.postCheckout",
		"wt.hook.preRemove",
		"wt.hook.postRemove",
		"wt.hook.prePR",
		"wt.hook.postPR",
		"wt.hook.preMR",
		"wt.hook.postMR",
		"WT.HOOK.POSTCREATE", // git treats keys as case-insensitive
	}
	for _, key := range valid {
		if err := validateGitConfigKey(key); err != nil {
			t.Errorf("validateGitConfigKey(%q) returned error: %v", key, err)
		}
	}

	invalid := []string{"wt.worktrees.foo", "wt.hook.postFrobnicate", "gtr.worktrees.dir", ""}
	for _, key := range invalid {
		if err := validateGitConfigKey(key); err == nil {
			t.Errorf("validateGitConfigKey(%q) expected error, got nil", key)
		}
	}
}

func TestDisplayGitConfigKey(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"wt.hook.postcreate", "wt.hook.postCreate"},
		{"WT.WORKTREES.ROOT", "wt.worktrees.root"},
		{"wt.unknown.key", "wt.unknown.key"},
	}
	for _, tt := range tests {
		if got := displayGitConfigKey(tt.in); got != tt.want {
			t.Errorf("displayGitConfigKey(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// runCommandWithOutput executes a cobra command's RunE with stdout captured.
func runCommandWithOutput(t *testing.T, runE func() error) (string, error) {
	t.Helper()
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = origStdout }()

	runErr := runE()

	if err := w.Close(); err != nil {
		t.Fatalf("failed to close write pipe: %v", err)
	}
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatalf("failed to read command output: %v", err)
	}
	return buf.String(), runErr
}

func TestConfigSetCmd(t *testing.T) {
	orig := gitConfigFn
	origLocal, origGlobal, origSystem := configFlagLocal, configFlagGlobal, configFlagSystem
	origOutput := outputFormat
	origHooks := worktreeHooks
	t.Cleanup(func() {
		gitConfigFn = orig
		configFlagLocal, configFlagGlobal, configFlagSystem = origLocal, origGlobal, origSystem
		outputFormat = origOutput
		worktreeHooks = origHooks
	})
	clearWorktreeEnv()

	t.Run("sets value with replace-all in local scope by default", func(t *testing.T) {
		configFlagLocal, configFlagGlobal, configFlagSystem = false, false, false
		var calls [][]string
		gitConfigFn = func(args ...string) (string, error) {
			calls = append(calls, append([]string(nil), args...))
			if len(calls) > 1 {
				return "", errors.New("no wt.* keys") // reload after set finds nothing
			}
			return "", nil
		}

		out, err := runCommandWithOutput(t, func() error {
			return configSetCmd.RunE(configSetCmd, []string{"wt.worktrees.strategy", "sibling-repo"})
		})
		if err != nil {
			t.Fatalf("config set error = %v", err)
		}
		wantArgs := []string{"--local", "--replace-all", "wt.worktrees.strategy", "sibling-repo"}
		if len(calls) == 0 || !reflect.DeepEqual(calls[0], wantArgs) {
			t.Errorf("first git config call = %v, want %v", calls, wantArgs)
		}
		if !strings.Contains(out, "Set wt.worktrees.strategy = sibling-repo (local)") {
			t.Errorf("output = %q, want set confirmation", out)
		}
	})

	t.Run("honors --global scope", func(t *testing.T) {
		configFlagLocal, configFlagGlobal, configFlagSystem = false, true, false
		var calls [][]string
		gitConfigFn = func(args ...string) (string, error) {
			calls = append(calls, append([]string(nil), args...))
			if len(calls) > 1 {
				return "", errors.New("no wt.* keys")
			}
			return "", nil
		}

		out, err := runCommandWithOutput(t, func() error {
			return configSetCmd.RunE(configSetCmd, []string{"wt.worktrees.root", "~/dev/worktrees"})
		})
		if err != nil {
			t.Fatalf("config set error = %v", err)
		}
		wantArgs := []string{"--global", "--replace-all", "wt.worktrees.root", "~/dev/worktrees"}
		if len(calls) == 0 || !reflect.DeepEqual(calls[0], wantArgs) {
			t.Errorf("first git config call = %v, want %v", calls, wantArgs)
		}
		if !strings.Contains(out, "(global)") {
			t.Errorf("output = %q, want global scope label", out)
		}
	})

	t.Run("rejects unknown keys", func(t *testing.T) {
		gitConfigFn = func(args ...string) (string, error) {
			t.Error("git config should not run for an invalid key")
			return "", nil
		}
		err := configSetCmd.RunE(configSetCmd, []string{"wt.wrong.key", "x"})
		if err == nil || !strings.Contains(err.Error(), "unknown wt config key") {
			t.Errorf("config set error = %v, want unknown key error", err)
		}
	})
}

func TestConfigAddCmd(t *testing.T) {
	orig := gitConfigFn
	origLocal, origGlobal, origSystem := configFlagLocal, configFlagGlobal, configFlagSystem
	t.Cleanup(func() {
		gitConfigFn = orig
		configFlagLocal, configFlagGlobal, configFlagSystem = origLocal, origGlobal, origSystem
	})
	clearWorktreeEnv()
	configFlagLocal, configFlagGlobal, configFlagSystem = false, false, false

	var calls [][]string
	gitConfigFn = func(args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(calls) > 1 {
			return "", errors.New("no wt.* keys")
		}
		return "", nil
	}

	out, err := runCommandWithOutput(t, func() error {
		return configAddCmd.RunE(configAddCmd, []string{"wt.hook.postCreate", "cd $WT_PATH && npm install"})
	})
	if err != nil {
		t.Fatalf("config add error = %v", err)
	}
	wantArgs := []string{"--local", "--add", "wt.hook.postCreate", "cd $WT_PATH && npm install"}
	if len(calls) == 0 || !reflect.DeepEqual(calls[0], wantArgs) {
		t.Errorf("first git config call = %v, want %v", calls, wantArgs)
	}
	if !strings.Contains(out, "Added wt.hook.postCreate") {
		t.Errorf("output = %q, want add confirmation", out)
	}
}

func TestConfigGetCmd(t *testing.T) {
	orig := gitConfigFn
	origLocal, origGlobal, origSystem := configFlagLocal, configFlagGlobal, configFlagSystem
	t.Cleanup(func() {
		gitConfigFn = orig
		configFlagLocal, configFlagGlobal, configFlagSystem = origLocal, origGlobal, origSystem
	})
	clearWorktreeEnv()

	t.Run("prints value with effective scope by default", func(t *testing.T) {
		configFlagLocal, configFlagGlobal, configFlagSystem = false, false, false
		gitConfigFn = func(args ...string) (string, error) {
			if !reflect.DeepEqual(args, []string{"--get", "wt.worktrees.strategy"}) {
				t.Errorf("args = %v, want [--get wt.worktrees.strategy]", args)
			}
			return "sibling-repo\n", nil
		}

		out, err := runCommandWithOutput(t, func() error {
			return configGetCmd.RunE(configGetCmd, []string{"wt.worktrees.strategy"})
		})
		if err != nil {
			t.Fatalf("config get error = %v", err)
		}
		if strings.TrimSpace(out) != "sibling-repo" {
			t.Errorf("output = %q, want sibling-repo", out)
		}
	})

	t.Run("restricts to selected scope", func(t *testing.T) {
		configFlagLocal, configFlagGlobal, configFlagSystem = false, true, false
		gitConfigFn = func(args ...string) (string, error) {
			want := []string{"--global", "--get", "wt.worktrees.strategy"}
			if !reflect.DeepEqual(args, want) {
				t.Errorf("args = %v, want %v", args, want)
			}
			return "sibling-repo\n", nil
		}
		if _, err := runCommandWithOutput(t, func() error {
			return configGetCmd.RunE(configGetCmd, []string{"wt.worktrees.strategy"})
		}); err != nil {
			t.Fatalf("config get error = %v", err)
		}
	})

	t.Run("errors when key is not set", func(t *testing.T) {
		configFlagLocal, configFlagGlobal, configFlagSystem = false, false, false
		gitConfigFn = func(args ...string) (string, error) {
			return "", errors.New("exit status 1")
		}
		err := configGetCmd.RunE(configGetCmd, []string{"wt.worktrees.pattern"})
		if err == nil || !strings.Contains(err.Error(), "is not set") {
			t.Errorf("config get error = %v, want 'is not set'", err)
		}
	})
}

func TestConfigUnsetCmd(t *testing.T) {
	orig := gitConfigFn
	origLocal, origGlobal, origSystem := configFlagLocal, configFlagGlobal, configFlagSystem
	t.Cleanup(func() {
		gitConfigFn = orig
		configFlagLocal, configFlagGlobal, configFlagSystem = origLocal, origGlobal, origSystem
	})
	clearWorktreeEnv()
	configFlagLocal, configFlagGlobal, configFlagSystem = false, false, false

	var calls [][]string
	gitConfigFn = func(args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(calls) > 1 {
			return "", errors.New("no wt.* keys")
		}
		return "", nil
	}

	out, err := runCommandWithOutput(t, func() error {
		return configUnsetCmd.RunE(configUnsetCmd, []string{"wt.worktrees.strategy"})
	})
	if err != nil {
		t.Fatalf("config unset error = %v", err)
	}
	wantArgs := []string{"--local", "--unset-all", "wt.worktrees.strategy"}
	if len(calls) == 0 || !reflect.DeepEqual(calls[0], wantArgs) {
		t.Errorf("first git config call = %v, want %v", calls, wantArgs)
	}
	if !strings.Contains(out, "Unset wt.worktrees.strategy") {
		t.Errorf("output = %q, want unset confirmation", out)
	}
}

func TestConfigListCmd(t *testing.T) {
	orig := gitConfigFn
	origLocal, origGlobal, origSystem := configFlagLocal, configFlagGlobal, configFlagSystem
	origOutput := outputFormat
	t.Cleanup(func() {
		gitConfigFn = orig
		configFlagLocal, configFlagGlobal, configFlagSystem = origLocal, origGlobal, origSystem
		outputFormat = origOutput
	})

	t.Run("lists entries across scopes in order", func(t *testing.T) {
		gitConfigFn = func(args ...string) (string, error) {
			switch args[0] {
			case "--local":
				return "wt.worktrees.strategy\nsibling-repo\x00", nil
			case "--global":
				return "wt.hook.postcreate\necho one\x00wt.hook.postcreate\necho two\x00", nil
			default:
				return "", errors.New("no entries")
			}
		}

		out, err := runCommandWithOutput(t, func() error {
			return configListCmd.RunE(configListCmd, nil)
		})
		if err != nil {
			t.Fatalf("config list error = %v", err)
		}
		want := `wt.worktrees.strategy = sibling-repo (local)
wt.hook.postCreate = echo one (global)
wt.hook.postCreate = echo two (global)
`
		if out != want {
			t.Errorf("output = %q, want %q", out, want)
		}
	})

	t.Run("reports when nothing is stored", func(t *testing.T) {
		gitConfigFn = func(args ...string) (string, error) {
			return "", errors.New("no entries")
		}
		out, err := runCommandWithOutput(t, func() error {
			return configListCmd.RunE(configListCmd, nil)
		})
		if err != nil {
			t.Fatalf("config list error = %v", err)
		}
		if !strings.Contains(out, "No wt.* keys found") {
			t.Errorf("output = %q, want empty message", out)
		}
	})

	t.Run("json output includes entries", func(t *testing.T) {
		outputFormat = formatJSON
		gitConfigFn = func(args ...string) (string, error) {
			switch args[0] {
			case "--global":
				return "wt.worktrees.root\n~/wt\x00", nil
			default:
				return "", errors.New("no entries")
			}
		}
		out, err := runCommandWithOutput(t, func() error {
			return configListCmd.RunE(configListCmd, nil)
		})
		if err != nil {
			t.Fatalf("config list error = %v", err)
		}
		if !strings.Contains(out, `"ok":true`) || !strings.Contains(out, "wt.worktrees.root") || !strings.Contains(out, "~/wt") {
			t.Errorf("json output = %q, want ok envelope with entry", out)
		}
	})
}

func TestResolveConfigScopeFlags(t *testing.T) {
	origLocal, origGlobal, origSystem := configFlagLocal, configFlagGlobal, configFlagSystem
	t.Cleanup(func() {
		configFlagLocal, configFlagGlobal, configFlagSystem = origLocal, origGlobal, origSystem
	})

	t.Run("defaults to local for writes", func(t *testing.T) {
		configFlagLocal, configFlagGlobal, configFlagSystem = false, false, false
		got, err := resolveConfigScopeFlags(true)
		if err != nil {
			t.Fatalf("resolveConfigScopeFlags() error = %v", err)
		}
		if !reflect.DeepEqual(got, []string{"--local"}) {
			t.Errorf("resolveConfigScopeFlags() = %v, want [--local]", got)
		}
	})

	t.Run("returns no scope for reads when none selected", func(t *testing.T) {
		configFlagLocal, configFlagGlobal, configFlagSystem = false, false, false
		got, err := resolveConfigScopeFlags(false)
		if err != nil {
			t.Fatalf("resolveConfigScopeFlags() error = %v", err)
		}
		if got != nil {
			t.Errorf("resolveConfigScopeFlags() = %v, want nil", got)
		}
	})

	t.Run("rejects multiple scopes", func(t *testing.T) {
		configFlagLocal, configFlagGlobal, configFlagSystem = true, true, false
		if _, err := resolveConfigScopeFlags(true); err == nil {
			t.Error("resolveConfigScopeFlags() expected error for multiple scopes")
		}
	})
}

func TestConfigShowReflectsGitConfig(t *testing.T) {
	origRoot := worktreeRoot
	origStrategy := worktreeStrategy
	origPattern := worktreePattern
	origSeparator := worktreeSeparator
	origSources := configSources
	origFilePath := configFilePath
	origFileFound := configFileFound
	origGitConfigFn := gitConfigFn
	origGitRepoRootFn := gitRepoRootFn
	origOutput := outputFormat
	t.Cleanup(func() {
		worktreeRoot = origRoot
		worktreeStrategy = origStrategy
		worktreePattern = origPattern
		worktreeSeparator = origSeparator
		configSources = origSources
		configFilePath = origFilePath
		configFileFound = origFileFound
		gitConfigFn = origGitConfigFn
		gitRepoRootFn = origGitRepoRootFn
		outputFormat = origOutput
	})

	clearWorktreeEnv()
	gitRepoRootFn = func() (string, error) { return t.TempDir(), nil }
	stubGitConfig(map[string]string{
		"--global": "wt.worktrees.strategy\nsibling-repo\x00",
	})
	loadWorktreeConfig()

	out, err := runCommandWithOutput(t, func() error {
		return configShowCmd.RunE(configShowCmd, nil)
	})
	if err != nil {
		t.Fatalf("config show error = %v", err)
	}
	if !strings.Contains(out, "sibling-repo") {
		t.Errorf("config show output = %q, want effective strategy from git config", out)
	}
	if !strings.Contains(out, "git config (global): wt.worktrees.strategy") {
		t.Errorf("config show output = %q, want source label 'git config (global): wt.worktrees.strategy'", out)
	}
}
