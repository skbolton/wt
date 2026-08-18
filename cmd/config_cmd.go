package cmd

import (
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

var (
	configInitForce  bool
	configFlagLocal  bool
	configFlagGlobal bool
	configFlagSystem bool
)

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Manage wt configuration",
	RunE: func(cmd *cobra.Command, args []string) error {
		return printCommandHelp(cmd)
	},
}

var configInitCmd = &cobra.Command{
	Use:   "init",
	Short: "Create a default configuration file",
	RunE: func(cmd *cobra.Command, args []string) error {
		path := resolveConfigPath(configFlag)
		if err := writeDefaultConfig(path, configInitForce); err != nil {
			return err
		}
		if isJSONOutput() {
			return emitJSONSuccess(cmd, map[string]string{"path": path, "status": "created"})
		}
		fmt.Printf("Created config file: %s\n", path)
		return nil
	},
}

var configShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Show effective configuration with sources",
	RunE: func(cmd *cobra.Command, args []string) error {
		pattern := configShowPatternValue()

		configStatus := "not found"
		if configFileFound {
			configStatus = "found"
		}

		if isJSONOutput() {
			data := map[string]any{
				"config_file": map[string]string{
					"path":   configFilePath,
					"status": configStatus,
				},
				"effective": map[string]any{
					"root":      map[string]string{"value": worktreeRoot, "source": configSources.Root},
					"strategy":  map[string]string{"value": worktreeStrategy, "source": configSources.Strategy},
					"pattern":   map[string]string{"value": pattern, "source": configSources.Pattern},
					"separator": map[string]string{"value": worktreeSeparator, "source": configSources.Separator},
				},
			}
			if configRepoFound {
				data["repo_config"] = map[string]string{
					"path":   configRepoPath,
					"status": "found",
				}
			}
			return emitJSONSuccess(cmd, data)
		}

		fmt.Printf("Config file: %s (%s)\n", configFilePath, configStatus)
		if configRepoFound {
			fmt.Printf("Repo config: %s (found)\n", configRepoPath)
		}
		fmt.Println()
		fmt.Printf("Effective configuration:\n")
		fmt.Printf("  %-10s = %-40s (%s)\n", "root", worktreeRoot, configSources.Root)
		fmt.Printf("  %-10s = %-40s (%s)\n", "strategy", worktreeStrategy, configSources.Strategy)
		fmt.Printf("  %-10s = %-40s (%s)\n", "pattern", pattern, configSources.Pattern)
		fmt.Printf("  %-10s = %-40s (%s)\n", "separator", fmt.Sprintf("%q", worktreeSeparator), configSources.Separator)
		return nil
	},
}

func configShowPatternValue() string {
	pattern, err := resolveWorktreePattern()
	if err == nil {
		return pattern
	}

	return "(none)"
}

var configPathCmd = &cobra.Command{
	Use:   "path",
	Short: "Print the config file path",
	RunE: func(cmd *cobra.Command, args []string) error {
		if isJSONOutput() {
			return emitJSONSuccess(cmd, map[string]string{"path": resolveConfigPath(configFlag)})
		}
		fmt.Println(resolveConfigPath(configFlag))
		return nil
	},
}

// resolveConfigScopeFlags returns the git config scope flags for the scope
// selected with --local, --global, or --system. When multiple scopes are
// selected it errors; when none is selected it falls back to local unless
// defaultToLocal is false (read commands resolve across all scopes instead).
func resolveConfigScopeFlags(defaultToLocal bool) ([]string, error) {
	selected := 0
	for _, set := range []bool{configFlagLocal, configFlagGlobal, configFlagSystem} {
		if set {
			selected++
		}
	}
	if selected > 1 {
		return nil, errors.New("only one of --local, --global, --system may be selected")
	}
	switch {
	case configFlagGlobal:
		return []string{"--global"}, nil
	case configFlagSystem:
		return []string{"--system"}, nil
	case configFlagLocal:
		return []string{"--local"}, nil
	case defaultToLocal:
		return []string{"--local"}, nil
	default:
		return nil, nil
	}
}

// configScopeLabel names the scope selected with --local/--global/--system
// (default: local).
func configScopeLabel() string {
	switch {
	case configFlagGlobal:
		return "global"
	case configFlagSystem:
		return "system"
	default:
		return "local"
	}
}

// validateGitConfigKey rejects keys wt does not read, so a mistyped key fails
// fast instead of silently storing a setting wt ignores.
func validateGitConfigKey(key string) error {
	for _, known := range gitConfigKeys {
		if strings.EqualFold(known, key) {
			return nil
		}
	}
	return fmt.Errorf("unknown wt config key %q; valid keys: %s", key, strings.Join(gitConfigKeys, ", "))
}

// displayGitConfigKey returns the documented form of a git config key, which
// git reports lowercased.
func displayGitConfigKey(key string) string {
	for _, known := range gitConfigKeys {
		if strings.EqualFold(known, key) {
			return known
		}
	}
	return key
}

// configWriteError wraps a failed git config write with git's own message,
// which exec.ExitError captures from stderr (e.g. "fatal: --local can only be
// used inside a git repository").
func configWriteError(op, key string, err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
		return fmt.Errorf("failed to %s %s: %s", op, key, strings.TrimSpace(string(exitErr.Stderr)))
	}
	return fmt.Errorf("failed to %s %s: %w", op, key, err)
}

var configSetCmd = &cobra.Command{
	Use:   "set <key> <value>",
	Short: "Set a wt configuration value in git config",
	Long: `Set a single value for a wt.* key using git config, so personal
worktree settings do not require a config file.

  wt config set wt.worktrees.strategy sibling-repo            # this repo (.git/config)
  wt config set wt.worktrees.strategy sibling-repo --global   # every repo (~/.gitconfig)
  wt config set wt.worktrees.pattern "{.worktreeRoot}/custom/{.branch}" --global

Executable hooks are multi-valued and deliberately not set with this command;
use "wt config add" for those.
`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		key, value := args[0], args[1]
		if err := validateGitConfigKey(key); err != nil {
			return err
		}
		scope, err := resolveConfigScopeFlags(true)
		if err != nil {
			return err
		}
		if _, err := gitConfigFn(append(scope, "--replace-all", key, value)...); err != nil {
			return configWriteError("set", key, err)
		}
		loadWorktreeConfig()
		if isJSONOutput() {
			return emitJSONSuccess(cmd, map[string]any{"key": key, "value": value, "scope": configScopeLabel(), "status": "set"})
		}
		fmt.Printf("Set %s = %s (%s)\n", key, value, configScopeLabel())
		return nil
	},
}

var configAddCmd = &cobra.Command{
	Use:   "add <key> <value>",
	Short: "Append a value to a wt configuration key in git config",
	Long: `Append a value for a wt.* key, keeping existing values. Used for
multi-valued settings such as hooks:

  wt config add wt.hook.postCreate "cd $WT_PATH && npm install"
  wt config add wt.hook.postCreate "cd $WT_PATH && npm run build" --global

Each value runs in order. Use "wt config set" for single-valued settings
such as wt.worktrees.strategy.
`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		key, value := args[0], args[1]
		if err := validateGitConfigKey(key); err != nil {
			return err
		}
		scope, err := resolveConfigScopeFlags(true)
		if err != nil {
			return err
		}
		if _, err := gitConfigFn(append(scope, "--add", key, value)...); err != nil {
			return configWriteError("add", key, err)
		}
		loadWorktreeConfig()
		if isJSONOutput() {
			return emitJSONSuccess(cmd, map[string]any{"key": key, "value": value, "scope": configScopeLabel(), "status": "added"})
		}
		fmt.Printf("Added %s = %s (%s)\n", key, value, configScopeLabel())
		return nil
	},
}

var configGetCmd = &cobra.Command{
	Use:   "get <key>",
	Short: "Print a wt configuration value from git config",
	Long: `Print the value stored for a wt.* key in git config.

Without a scope flag the value is resolved across all scopes, like
"git config --get". With --local, --global, or --system only that scope
is read. Only git config is consulted; run "wt config show" for the
effective value, which also considers config files and environment
variables.
`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		key := args[0]
		if err := validateGitConfigKey(key); err != nil {
			return err
		}
		scope, err := resolveConfigScopeFlags(false)
		if err != nil {
			return err
		}
		out, err := gitConfigFn(append(scope, "--get", key)...)
		if err != nil {
			return fmt.Errorf("%s is not set in git config", key)
		}
		out = strings.TrimSpace(out)
		if isJSONOutput() {
			return emitJSONSuccess(cmd, map[string]any{"key": key, "value": out, "scope": configScopeResolvedLabel()})
		}
		fmt.Println(out)
		return nil
	},
}

// configScopeResolvedLabel names the scope a read command produced its value
// from: the selected scope, or "effective" when git resolved across scopes.
func configScopeResolvedLabel() string {
	if configFlagLocal || configFlagGlobal || configFlagSystem {
		return configScopeLabel()
	}
	return "effective"
}

var configUnsetCmd = &cobra.Command{
	Use:   "unset <key>",
	Short: "Remove a wt configuration key from git config",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		key := args[0]
		if err := validateGitConfigKey(key); err != nil {
			return err
		}
		scope, err := resolveConfigScopeFlags(true)
		if err != nil {
			return err
		}
		if _, err := gitConfigFn(append(scope, "--unset-all", key)...); err != nil {
			return configWriteError("unset", key, err)
		}
		loadWorktreeConfig()
		if isJSONOutput() {
			return emitJSONSuccess(cmd, map[string]any{"key": key, "scope": configScopeLabel(), "status": "unset"})
		}
		fmt.Printf("Unset %s (%s)\n", key, configScopeLabel())
		return nil
	},
}

type gitConfigEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Scope string `json:"scope"`
}

var configListCmd = &cobra.Command{
	Use:   "list",
	Short: "List wt configuration stored in git config",
	Long: `List every wt.* key stored in git config across the local, global,
and system scopes, like "git config --list" filtered to wt.*. Run
"wt config show" for the effective configuration wt actually uses.
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		var entries []gitConfigEntry
		for _, scope := range []string{"local", "global", "system"} {
			cfg := readGitConfigScope("--" + scope)
			keys := make([]string, 0, len(cfg))
			for key := range cfg {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				for _, value := range cfg[key] {
					entries = append(entries, gitConfigEntry{Key: displayGitConfigKey(key), Value: value, Scope: scope})
				}
			}
		}
		if isJSONOutput() {
			return emitJSONSuccess(cmd, map[string]any{"entries": entries})
		}
		if len(entries) == 0 {
			fmt.Println("No wt.* keys found in git config")
			return nil
		}
		for _, entry := range entries {
			fmt.Printf("%s = %s (%s)\n", entry.Key, entry.Value, entry.Scope)
		}
		return nil
	},
}
