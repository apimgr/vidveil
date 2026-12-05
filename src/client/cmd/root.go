// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - Root Command
package cmd

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/client/api"
	"github.com/apimgr/vidveil/src/client/gui"
	paths "github.com/apimgr/vidveil/src/client/paths"
	commonbanner "github.com/apimgr/vidveil/src/common/banner"
	"github.com/apimgr/vidveil/src/common/display"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/apimgr/vidveil/src/config"
	serverlogging "github.com/apimgr/vidveil/src/server/service/logging"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

// Build info (set by main.go)
var (
	ProjectName          = "vidveil"
	Version              = "dev"
	CommitID             = "unknown"
	BuildDate            = "unknown"
	OfficialSite         = ""
	BinaryName           = "vidveil-cli"
	versionFlagRequested bool
)

// CLIServerConfig holds the persisted server configuration.
// It reads both the spec-aligned primary key and the legacy address key,
// but writes only the spec-aligned form.
type CLIServerConfig struct {
	Address    string
	APIVersion string
	Token      string
	Timeout    int
	Retry      int
	RetryDelay int
}

// CLIAuthConfig holds persisted authentication settings.
type CLIAuthConfig struct {
	Token     string `yaml:"token"`
	TokenFile string `yaml:"token_file"`
}

// CLIOutputConfig holds persisted output preferences.
type CLIOutputConfig struct {
	Format  string `yaml:"format"`
	Color   string `yaml:"color"`
	Emoji   string `yaml:"emoji"`
	Pager   string `yaml:"pager"`
	Quiet   bool   `yaml:"quiet"`
	Verbose bool   `yaml:"verbose"`
}

// CLILoggingConfig holds persisted logging preferences.
type CLILoggingConfig struct {
	Level  string `yaml:"level"`
	File   string `yaml:"file"`
	Rotate string `yaml:"rotate"`
	Keep   string `yaml:"keep"`
}

// CLICacheConfig holds persisted cache preferences.
type CLICacheConfig struct {
	Enabled bool   `yaml:"enabled"`
	TTL     string `yaml:"ttl"`
	MaxSize string `yaml:"max_size"`
}

// CLITUIConfig holds persisted TUI preferences.
type CLITUIConfig struct {
	Enabled bool   `yaml:"enabled"`
	Theme   string `yaml:"theme"`
	Mouse   bool   `yaml:"mouse"`
	Unicode bool   `yaml:"unicode"`
}

// parseCLITimeoutSeconds parses a cli.yml timeout value into whole seconds.
func parseCLITimeoutSeconds(timeoutValue interface{}) (int, error) {
	switch parsedTimeoutValue := timeoutValue.(type) {
	case nil:
		return 0, nil
	case int:
		if parsedTimeoutValue <= 0 {
			return 0, nil
		}
		return parsedTimeoutValue, nil
	case int64:
		if parsedTimeoutValue <= 0 {
			return 0, nil
		}
		return int(parsedTimeoutValue), nil
	case float64:
		if parsedTimeoutValue <= 0 {
			return 0, nil
		}
		return int(parsedTimeoutValue), nil
	case string:
		trimmedTimeoutValue := strings.TrimSpace(parsedTimeoutValue)
		if trimmedTimeoutValue == "" {
			return 0, nil
		}

		timeoutDuration, err := time.ParseDuration(trimmedTimeoutValue)
		if err == nil {
			if timeoutDuration <= 0 {
				return 0, nil
			}
			return int(timeoutDuration / time.Second), nil
		}

		var timeoutSeconds int
		if _, scanErr := fmt.Sscanf(trimmedTimeoutValue, "%d", &timeoutSeconds); scanErr == nil && timeoutSeconds > 0 {
			return timeoutSeconds, nil
		}

		return 0, fmt.Errorf("invalid timeout value %q", parsedTimeoutValue)
	default:
		return 0, fmt.Errorf("unsupported timeout type %T", timeoutValue)
	}
}

// formatCLITimeoutDuration converts whole seconds to the spec-aligned cli.yml duration form.
func formatCLITimeoutDuration(timeoutSeconds int) string {
	if timeoutSeconds <= 0 {
		return ""
	}

	return fmt.Sprintf("%ds", timeoutSeconds)
}

func (cliServerConfig *CLIServerConfig) UnmarshalYAML(node *yaml.Node) error {
	var rawServerConfig struct {
		Primary    string      `yaml:"primary"`
		Address    string      `yaml:"address"`
		APIVersion string      `yaml:"api_version"`
		Token      string      `yaml:"token"`
		Timeout    interface{} `yaml:"timeout"`
		Retry      int         `yaml:"retry"`
		RetryDelay interface{} `yaml:"retry_delay"`
	}

	if err := node.Decode(&rawServerConfig); err != nil {
		return err
	}

	cliServerConfig.Address = rawServerConfig.Primary
	if cliServerConfig.Address == "" {
		cliServerConfig.Address = rawServerConfig.Address
	}
	cliServerConfig.APIVersion = rawServerConfig.APIVersion
	cliServerConfig.Token = rawServerConfig.Token
	timeoutSeconds, err := parseCLITimeoutSeconds(rawServerConfig.Timeout)
	if err != nil {
		return err
	}
	cliServerConfig.Timeout = timeoutSeconds
	cliServerConfig.Retry = rawServerConfig.Retry
	retryDelaySeconds, err := parseCLITimeoutSeconds(rawServerConfig.RetryDelay)
	if err != nil {
		return err
	}
	cliServerConfig.RetryDelay = retryDelaySeconds

	return nil
}

func (cliServerConfig CLIServerConfig) MarshalYAML() (interface{}, error) {
	return struct {
		Primary    string `yaml:"primary,omitempty"`
		APIVersion string `yaml:"api_version,omitempty"`
		Token      string `yaml:"token,omitempty"`
		Timeout    string `yaml:"timeout,omitempty"`
		Retry      int    `yaml:"retry,omitempty"`
		RetryDelay string `yaml:"retry_delay,omitempty"`
	}{
		Primary:    cliServerConfig.Address,
		APIVersion: cliServerConfig.APIVersion,
		Token:      cliServerConfig.Token,
		Timeout:    formatCLITimeoutDuration(cliServerConfig.Timeout),
		Retry:      cliServerConfig.Retry,
		RetryDelay: formatCLITimeoutDuration(cliServerConfig.RetryDelay),
	}, nil
}

// CLIConfig holds CLI configuration
// Per AI.md PART 1: Type names MUST be specific - "Config" is ambiguous
type CLIConfig struct {
	Lang    string           `yaml:"lang"`
	Server  CLIServerConfig  `yaml:"server"`
	Display CLIDisplayConfig `yaml:"display"`
	Auth    CLIAuthConfig    `yaml:"auth"`
	Token   string           `yaml:"token,omitempty"`
	Update  CLIUpdateConfig  `yaml:"update"`
	Output  CLIOutputConfig  `yaml:"output"`
	Logging CLILoggingConfig `yaml:"logging"`
	Cache   CLICacheConfig   `yaml:"cache"`
	TUI     CLITUIConfig     `yaml:"tui"`
	Debug   bool             `yaml:"debug"`
}

// CLIUpdateConfig controls per-invocation update discovery and channel.
type CLIUpdateConfig struct {
	Auto          bool   `yaml:"auto"`
	CheckInterval string `yaml:"check_interval"`
}

type CLIDisplayConfig struct {
	Mode string `yaml:"mode"`
}

// Global flags per AI.md PART 32
// Short flags only for -h (help) and -v (version)
// Per AI.md PART 1: Variable names MUST reveal intent
var (
	cliConfigFilePath string
	serverAddressFlag string
	cliLanguageFlag   string
	apiTokenFlag      string
	tokenFilePath     string
	outputFormatFlag  string
	// Per AI.md PART 8: --color flag (auto, yes, no)
	colorFlag             string
	requestTimeoutSeconds int
	debugModeEnabled      bool
	debugFlagProvided     bool
	updateConsentProvided bool
)

// Global config and client
// Per AI.md PART 1: Variable names MUST be specific
var (
	cliConfig                      *CLIConfig
	apiClient                      *api.APIClient
	cliConfigHasSavedServerAddress bool
	configuredServerAddressOnDisk  string
	cliServerAddressResolved       bool
	configuredTokenOnDisk          string
	cliFlagParseError              error
	cliLogOutputFile               io.WriteCloser
	ownerTokenNoticeMu             sync.Mutex
	ownerTokenNoticeShown          bool
)

// ExecuteCLI runs the CLI application
// Per AI.md PART 32: Auto-detect TUI mode when interactive terminal + no command
func ExecuteCLI() error {
	args := os.Args[1:]

	// Parse global flags first
	args = ParseCLIGlobalFlags(args)
	if cliFlagParseError != nil {
		return cliFlagParseError
	}

	// Per AI.md PART 32: After parsing flags, ensure the standard client directories exist.
	if err := paths.EnsureClientDirs(); err != nil {
		return fmt.Errorf("creating client directories: %w", err)
	}

	// Load config
	if err := LoadCLIConfigFromFile(); err != nil {
		return err
	}
	if err := initializeCLILogging(); err != nil {
		return err
	}
	logCLIUpdateCompletionIfRestarted()
	startupDisplayEnv := display.DetectDisplayEnv()
	if versionFlagRequested {
		PrintCLIVersionInfo()
		return nil
	}
	if !cliSkipsServerResolution(args) {
		interactive := len(args) == 0 && (startupDisplayEnv.IsTerminal || startupDisplayEnv.HasDisplay)
		if err := resolveCLIServerAddress(args, interactive); err != nil {
			return err
		}
	}

	// Initialize API client
	initAPIClient()
	if err := persistCLIFlagTokenIfConfirmed(); err != nil {
		return err
	}
	if err := checkCLIUpdateBeforeRequests(startupDisplayEnv.IsTerminal); err != nil {
		return err
	}
	startCLIBackgroundDiscovery()

	// Per AI.md PART 32: Automatic Mode Detection using display.DetectDisplayEnv()
	// - Local display + not SSH/Mosh = GUI mode (native GTK/Cocoa/Win32 when available)
	// - Interactive terminal + no command = TUI mode
	// - Interactive terminal + only config flags = TUI mode
	// - Interactive terminal + command provided = CLI mode
	// - Piped/redirected output = Plain output (no TUI)
	if len(args) == 0 {
		// Use display.DetectDisplayEnv() from src/common/display for mode detection
		displayEnv := startupDisplayEnv
		if os.Getenv("TERM") == "dumb" {
			displayEnv.Mode = display.DisplayModeCLI
		} else {
			switch cliConfig.Display.Mode {
			case "gui":
				if !displayEnv.HasDisplay || !gui.IsGUIAvailable() {
					return NewExitError(ExitGeneral, fmt.Errorf("gui_unavailable: GUI mode is configured but no supported display is available"))
				}
				displayEnv.Mode = display.DisplayModeGUI
			case "tui":
				if !displayEnv.IsTerminal || !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
					return NewExitError(ExitGeneral, fmt.Errorf("TUI mode is configured but no interactive terminal is available"))
				}
				displayEnv.Mode = display.DisplayModeTUI
			case "", "auto":
			default:
				return NewExitError(ExitConfig, fmt.Errorf("invalid display.mode %q; use auto, gui, or tui", cliConfig.Display.Mode))
			}
		}

		// Priority 1: GUI mode — local display, not a remote session
		if displayEnv.IsAutoDetectDisplayModeGUI() && gui.IsGUIAvailable() {
			guiCfg := &gui.GUIConfig{
				BinaryName: BinaryName,
				Version:    Version,
				Language:   resolveCLILanguage(),
				FirstRun:   !IsServerConfigured(),
				SaveLogin:  saveCLILogin,
				SaveServer: saveCLIServerConfiguration,
				SaveSetup: func(serverURL, token string, save, setAsDefault bool) error {
					return SaveSetupWizardConfig(serverURL, token, save, setAsDefault)
				},
				SaveOwnerToken: persistCLIOwnerToken,
				CheckUpdate: func() (string, error) {
					info, err := CheckCLIUpdate()
					if err != nil {
						return "", err
					}
					if info == nil || !info.UpdateAvailable {
						return i18n.Translate(resolveCLILanguage(), "cli.update.current"), nil
					}
					return i18n.TranslateFormat(resolveCLILanguage(), "cli.update.available", "version", info.LatestVersion), nil
				},
				ApplyUpdate: func() error { return RunCLIUpdateCommand([]string{"yes"}) },
			}
			if cliAutostartSupported() {
				guiCfg.AutostartEnabled = cliAutostartEnabled
				guiCfg.SetAutostart = setCLIAutostartEnabled
			}
			if cliConfig != nil {
				guiCfg.ServerURL = cliConfig.Server.Address
				guiCfg.Token = cliConfig.Server.Token
				guiCfg.APIVersion = cliConfig.Server.APIVersion
				guiCfg.Timeout = cliConfig.Server.Timeout
			}
			commonbanner.Print(cliStartupBanner())
			return gui.Launch(guiCfg)
		}

		if !IsServerConfigured() && displayEnv.Mode != display.DisplayModeGUI && (displayEnv.Mode == display.DisplayModeCLI || displayEnv.Cols < 40 || !term.IsTerminal(int(os.Stdin.Fd()))) {
			if err := RunInlineSetupWizard(); err != nil {
				return err
			}
			if err := initializeCLILogging(); err != nil {
				return err
			}
			initAPIClient()
			printCLIHelpMessage()
			return nil
		}

		// Priority 2: TUI mode — interactive terminal
		if displayEnv.Mode == display.DisplayModeTUI && displayEnv.IsTerminal && IsCLITUIEnabled() {
			// Per AI.md PART 32: CLI First-Run Flow
			// Run setup wizard if no server configured
			if !IsServerConfigured() {
				if err := runSetupWizard(); err != nil {
					return err
				}
				if err := initializeCLILogging(); err != nil {
					return err
				}
				initAPIClient()
				if err := checkCLIUpdateBeforeRequests(displayEnv.IsTerminal); err != nil {
					return err
				}
				startCLIBackgroundDiscovery()
			}
			commonbanner.Print(cliStartupBanner())
			return runInteractiveTUI()
		}
		if displayEnv.Mode == display.DisplayModeHeadless {
			return fmt.Errorf("%s", i18n.Translate(resolveCLILanguage(), "cli.headless.no_interactive"))
		}
		// Non-interactive CLI mode: show help.
		printCLIHelpMessage()
		return nil
	}
	if args[0] == "--" {
		return RunSearchCommand(args[1:])
	}

	// Route to command
	// Per AI.md PART 32: No tui command (auto-launches), no config command (edit cli.yml directly)
	switch args[0] {
	case "search":
		// Check server connection before search commands
		if healthy, err := CheckServerConnection(); !healthy && cliConfig.Server.Address != "" {
			printConnectionWarning(err)
		}
		return RunSearchCommand(args[1:])
	case "engines":
		// Check server connection before engines command
		if healthy, err := CheckServerConnection(); !healthy && cliConfig.Server.Address != "" {
			printConnectionWarning(err)
		}
		return RunEnginesCommand(args[1:])
	case "bangs":
		// Check server connection before bangs command
		if healthy, err := CheckServerConnection(); !healthy && cliConfig.Server.Address != "" {
			printConnectionWarning(err)
		}
		return RunBangsCommand(args[1:])
	case "login":
		return RunLoginCommand(args[1:])
	case "probe":
		// Probe command tests connection itself
		return RunProbeCommand(args[1:])
	case "health":
		return RunHealthCommand(args[1:])
	case "favorites":
		return RunFavoritesCommand(args[1:])
	case "api":
		return RunAPICommand(args[1:])
	default:
		// Treat first arg as search query
		// Check server connection before search
		if healthy, err := CheckServerConnection(); !healthy && cliConfig.Server.Address != "" {
			printConnectionWarning(err)
		}
		return RunSearchCommand(args)
	}
}

// resolveCLILogFilePath returns the configured CLI log file path or the default paths.
func resolveCLILogFilePath() string {
	if cliConfig != nil {
		configuredLogFilePath := strings.TrimSpace(cliConfig.Logging.File)
		if configuredLogFilePath != "" {
			return configuredLogFilePath
		}
	}

	return paths.LogFile()
}

// initializeCLILogging creates and opens the CLI log file, then binds the standard logger to it.
func initializeCLILogging() error {
	logFilePath := resolveCLILogFilePath()
	if logFilePath == "" {
		return fmt.Errorf("CLI log file path is required")
	}

	defaultLogFilePath := paths.LogFile()
	if cliConfig != nil && strings.TrimSpace(cliConfig.Logging.File) != "" {
		if !filepath.IsAbs(logFilePath) {
			log.Printf("configured CLI log path must be absolute; using %s", defaultLogFilePath)
			logFilePath = defaultLogFilePath
		} else if _, err := os.Stat(filepath.Dir(logFilePath)); err != nil {
			log.Printf("configured CLI log directory is unavailable; using %s", defaultLogFilePath)
			logFilePath = defaultLogFilePath
		}
	}

	rotatingLogFile, err := openCLIRotatingLogFile(logFilePath)
	if err != nil && logFilePath != defaultLogFilePath {
		log.Printf("configured CLI log file is unavailable; using %s", defaultLogFilePath)
		logFilePath = defaultLogFilePath
		rotatingLogFile, err = openCLIRotatingLogFile(logFilePath)
	}
	if err != nil {
		return fmt.Errorf("opening CLI log file: %w", err)
	}

	closeCLILogging()
	cliLogOutputFile = rotatingLogFile
	log.SetOutput(rotatingLogFile)
	log.SetFlags(log.LstdFlags)

	return nil
}

func openCLIRotatingLogFile(logFilePath string) (*serverlogging.RotatingFile, error) {
	rotation := "weekly,50MB"
	retention := "none"
	if cliConfig != nil {
		if configuredRotation := strings.TrimSpace(cliConfig.Logging.Rotate); configuredRotation != "" {
			rotation = configuredRotation
		}
		if configuredRetention := strings.TrimSpace(cliConfig.Logging.Keep); configuredRetention != "" {
			retention = configuredRetention
		}
	}
	rotationConfig := cliRotationConfig(rotation, retention)
	return serverlogging.NewRotatingFile(logFilePath, rotationConfig)
}

func cliRotationConfig(rotation, retention string) serverlogging.RotationConfig {
	rotationConfig := serverlogging.RotationConfig{MaxSize: "50MB", Interval: "weekly", FileMode: 0600}
	for _, part := range strings.Split(rotation, ",") {
		part = strings.TrimSpace(part)
		upperPart := strings.ToUpper(part)
		switch {
		case strings.HasSuffix(upperPart, "KB"), strings.HasSuffix(upperPart, "MB"), strings.HasSuffix(upperPart, "GB"), strings.HasSuffix(upperPart, "B"):
			rotationConfig.MaxSize = part
		case strings.EqualFold(part, "hourly"), strings.EqualFold(part, "daily"), strings.EqualFold(part, "weekly"), strings.EqualFold(part, "monthly"):
			rotationConfig.Interval = strings.ToLower(part)
		}
	}
	retention = strings.ToLower(strings.TrimSpace(retention))
	if retention == "forever" {
		rotationConfig.KeepForever = true
	} else if keepCount, err := strconv.Atoi(retention); err == nil && keepCount > 0 {
		rotationConfig.Keep = keepCount
	} else if len(retention) > 1 && retention[len(retention)-1] == 'd' {
		if keepDays, err := strconv.Atoi(retention[:len(retention)-1]); err == nil && keepDays > 0 {
			rotationConfig.KeepFor = time.Duration(keepDays) * 24 * time.Hour
		}
	}
	return rotationConfig
}

// closeCLILogging closes the current CLI log file when one is open.
func closeCLILogging() {
	if cliLogOutputFile != nil {
		_ = cliLogOutputFile.Close()
		cliLogOutputFile = nil
	}
}

// ParseCLIGlobalFlags parses global CLI flags
// Per AI.md PART 32: Short flags only for -h (help) and -v (version)
// Per AI.md PART 32: NO --tui/--cli/--gui flags - UI mode is auto-detected
// Note: -h/--help and -v/--version only trigger exit if they appear BEFORE any command
func ParseCLIGlobalFlags(args []string) []string {
	updateConsentProvided = false
	versionFlagRequested = false
	cliFlagParseError = nil
	var remaining []string
	commandSeen := false
	i := 0
	for i < len(args) {
		flagName, _, _ := parseCLILongFlagArgument(args[i])

		switch flagName {
		case "--shell":
			shellCommandArgs := make([]string, 0, len(args)-i)
			_, inlineFlagValue, hasInlineFlagValue := parseCLILongFlagArgument(args[i])
			if hasInlineFlagValue {
				shellCommandArgs = append(shellCommandArgs, inlineFlagValue)
			}
			if i+1 < len(args) {
				shellCommandArgs = append(shellCommandArgs, args[i+1:]...)
			}
			if err := RunShellCommand(shellCommandArgs); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(ExitCodeForError(err))
			}
			os.Exit(0)
		case "--server":
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				serverAddressFlag = flagValue
				i = nextIndex + 1
			} else {
				cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--server requires a URL"))
				i++
			}
		case "--token":
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				apiTokenFlag = flagValue
				i = nextIndex + 1
			} else {
				cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--token requires a value"))
				i++
			}
		case "--token-file":
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				tokenFilePath = flagValue
				i = nextIndex + 1
			} else {
				cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--token-file requires a path"))
				i++
			}
		case "--output":
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				if flagValue != "json" && flagValue != "yaml" && flagValue != "csv" && flagValue != "table" && flagValue != "plain" {
					cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("unsupported output format %q", flagValue))
				} else {
					outputFormatFlag = flagValue
				}
				i = nextIndex + 1
			} else {
				cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--output requires a format"))
				i++
			}
		case "--config":
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				cliConfigFilePath = paths.ResolveConfigFilePath(flagValue)
				i = nextIndex + 1
			} else {
				cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--config requires a name or path"))
				i++
			}
		case "--color":
			// Per AI.md PART 8: --color {auto|yes|no}
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				if flagValue != "auto" && flagValue != "yes" && flagValue != "no" {
					cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--color must be auto, yes, or no"))
				} else {
					colorFlag = flagValue
				}
				i = nextIndex + 1
			} else {
				cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--color requires auto, yes, or no"))
				i++
			}
		case "--lang":
			// Per AI.md PART 8: --lang {code} — set UI/output language
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				cliLanguageFlag = flagValue
				i = nextIndex + 1
			} else {
				cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--lang requires a language code"))
				i++
			}
		case "--timeout":
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				timeout, err := strconv.Atoi(flagValue)
				if err != nil || timeout <= 0 {
					cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--timeout requires a positive number of seconds"))
				} else {
					requestTimeoutSeconds = timeout
				}
				i = nextIndex + 1
			} else {
				cliFlagParseError = NewExitError(ExitUsage, fmt.Errorf("--timeout requires a positive number of seconds"))
				i++
			}
		case "--debug":
			debugModeEnabled = true
			debugFlagProvided = true
			i++
		case "--update":
			// Per AI.md PART 32: --update [check|yes|branch <name>|--help]
			updateArgs := make([]string, 0, 2)
			j := i + 1
			_, inlineUpdateValue, hasInlineUpdateValue := parseCLILongFlagArgument(args[i])
			if hasInlineUpdateValue {
				updateArgs = append(updateArgs, inlineUpdateValue)
			} else if j < len(args) && !strings.HasPrefix(args[j], "-") {
				updateArgs = append(updateArgs, args[j])
				j++
			}
			if len(updateArgs) == 1 && updateArgs[0] == "branch" && j < len(args) && !strings.HasPrefix(args[j], "-") {
				updateArgs = append(updateArgs, args[j])
				j++
			}
			if j < len(args) && (args[j] == "--help" || args[j] == "-h") {
				updateArgs = append(updateArgs, args[j])
			}
			if len(updateArgs) == 1 && updateArgs[0] == "yes" && (commandSeen || hasCLICommandAfter(args, j)) {
				updateConsentProvided = true
				i = j
				continue
			}
			if err := RunCLIUpdateCommand(updateArgs); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(ExitCodeForError(err))
			}
			os.Exit(0)
		case "-h", "--help":
			if !commandSeen {
				printCLIHelpMessage()
				os.Exit(0)
			}
			remaining = append(remaining, args[i])
			i++
		case "-v", "--version":
			if !commandSeen {
				versionFlagRequested = true
				return remaining
			}
			remaining = append(remaining, args[i])
			i++
		case "--":
			remaining = append(remaining, args[i:]...)
			return remaining
		default:
			remaining = append(remaining, args[i])
			// First non-flag argument is a command
			if !commandSeen && !strings.HasPrefix(args[i], "-") {
				commandSeen = true
			}
			i++
		}
	}
	return remaining
}

// hasCLICommandAfter reports whether a command follows a global update-consent flag.
func hasCLICommandAfter(args []string, start int) bool {
	for index := start; index < len(args); {
		argument := args[index]
		if !strings.HasPrefix(argument, "-") {
			return true
		}
		flagName, _, inlineValue := parseCLILongFlagArgument(argument)
		if !inlineValue && cliFlagTakesValue(flagName) && index+1 < len(args) {
			index += 2
			continue
		}
		index++
	}
	return false
}

func cliFlagTakesValue(flagName string) bool {
	switch flagName {
	case "--server", "--token", "--token-file", "--output", "--config", "--color", "--lang", "--timeout":
		return true
	default:
		return false
	}
}

// LoadCLIConfigFromFile loads CLI configuration from file
// Per AI.md PART 1: Function names MUST reveal intent - "loadConfig" is ambiguous
func LoadCLIConfigFromFile() error {
	// Initialize config
	cliConfig = &CLIConfig{}
	cliConfigHasSavedServerAddress = false

	// Default config
	cliConfig.Lang = "auto"
	cliConfig.Display.Mode = "auto"
	cliConfig.Server.APIVersion = "v1"
	cliConfig.Server.Timeout = 30
	cliConfig.Server.Retry = 3
	cliConfig.Server.RetryDelay = 1
	cliConfig.Output.Format = "table"
	cliConfig.Output.Color = "auto"
	cliConfig.Output.Emoji = "auto"
	cliConfig.Output.Pager = "auto"
	cliConfig.Logging.Level = "warn"
	cliConfig.Logging.Rotate = "weekly,50MB"
	cliConfig.Logging.Keep = "none"
	cliConfig.Cache.Enabled = true
	cliConfig.Cache.TTL = "5m"
	cliConfig.Cache.MaxSize = "100MB"
	cliConfig.TUI.Enabled = true
	cliConfig.TUI.Theme = "dark"
	cliConfig.TUI.Mouse = true
	cliConfig.TUI.Unicode = true
	cliConfig.Debug = false
	cliConfig.Update.CheckInterval = "per_invocation"

	// Determine config path per AI.md PART 32
	// Uses paths module for OS-specific resolution
	cliConfigFilePath = getCLIConfigFilePath()

	// Read config file if exists
	data, err := os.ReadFile(cliConfigFilePath)
	if err == nil {
		if err := config.UnmarshalConfigYAML(data, cliConfig); err != nil {
			return NewExitError(ExitConfig, fmt.Errorf("invalid CLI configuration %s: %w", cliConfigFilePath, err))
		}
	} else if os.IsNotExist(err) {
		if !isCLIConfigPathWritable(cliConfigFilePath) {
			return NewExitError(ExitConfig, fmt.Errorf("selected CLI configuration does not exist and cannot be created outside %s", paths.ConfigDir()))
		}
		if err := writeCLIConfigFile(*cliConfig, cliConfigFilePath); err != nil {
			return err
		}
	} else {
		return NewExitError(ExitIO, fmt.Errorf("reading config file %s: %w", cliConfigFilePath, err))
	}
	if err := EnsureCLIConfigFilePermissions(cliConfigFilePath); err != nil {
		return NewExitError(ExitConfig, err)
	}
	if cliConfig.Display.Mode != "" && cliConfig.Display.Mode != "auto" && cliConfig.Display.Mode != "gui" && cliConfig.Display.Mode != "tui" {
		return NewExitError(ExitConfig, fmt.Errorf("invalid display.mode %q; use auto, gui, or tui", cliConfig.Display.Mode))
	}

	configAuthToken := strings.TrimSpace(cliConfig.Auth.Token)
	legacyTopLevelToken := strings.TrimSpace(cliConfig.Token)
	legacyServerToken := strings.TrimSpace(cliConfig.Server.Token)
	configuredTokenOnDisk = configAuthToken
	if configuredTokenOnDisk == "" {
		configuredTokenOnDisk = legacyTopLevelToken
	}
	if configuredTokenOnDisk == "" {
		configuredTokenOnDisk = legacyServerToken
	}
	cliConfig.Server.Token = ""
	if cliConfig.Auth.TokenFile != "" {
		if tokenFromFile, err := readCLIAuthTokenFile(cliConfig.Auth.TokenFile); err == nil {
			cliConfig.Server.Token = tokenFromFile
		}
	}
	if cliConfig.Server.Token == "" {
		switch {
		case configAuthToken != "":
			cliConfig.Server.Token = configAuthToken
		case legacyTopLevelToken != "":
			cliConfig.Server.Token = legacyTopLevelToken
		case legacyServerToken != "":
			cliConfig.Server.Token = legacyServerToken
		}
	}
	cliConfigHasSavedServerAddress = cliConfig.Server.Address != ""
	configuredServerAddressOnDisk = strings.TrimSpace(cliConfig.Server.Address)
	cliServerAddressResolved = false
	debugModeEnabled = cliConfig.Debug

	// Per AI.md PART 32: Token priority
	// 1. --token flag (highest)
	// 2. --token-file flag
	// 3. VIDVEIL_TOKEN env var, then TOKEN fallback
	// 4. config file (already loaded above)
	// 5. token file at default path (lowest)

	// Default token file location
	if cliConfig.Server.Token == "" {
		defaultTokenFilePath := paths.TokenFile()
		if err := EnsureCLIDefaultTokenFilePermissions(defaultTokenFilePath); err != nil {
			return err
		}
		if tokenFromFile, err := readCLIAuthTokenFile(defaultTokenFilePath); err == nil {
			cliConfig.Server.Token = tokenFromFile
		}
	}

	if err := applyCLIEnvironmentOverrides(); err != nil {
		return err
	}

	// Token file flag overrides environment variables and config file values.
	if tokenFilePath != "" {
		if tokenFromFile, err := readCLIAuthTokenFile(tokenFilePath); err == nil {
			cliConfig.Server.Token = tokenFromFile
		}
	}

	// Command-line flags override everything (highest priority)
	if serverAddressFlag != "" {
		if err := validateCLIServerURL(serverAddressFlag); err != nil {
			return NewExitError(ExitUsage, fmt.Errorf("invalid --server URL: %w", err))
		}
		cliConfig.Server.Address = serverAddressFlag
	}
	if apiTokenFlag != "" {
		cliConfig.Server.Token = apiTokenFlag
	}
	if outputFormatFlag != "" {
		cliConfig.Output.Format = outputFormatFlag
	}
	if requestTimeoutSeconds > 0 {
		cliConfig.Server.Timeout = requestTimeoutSeconds
	}
	// Per AI.md PART 8: --color flag overrides config
	if colorFlag != "" {
		cliConfig.Output.Color = colorFlag
	}
	if debugFlagProvided {
		debugModeEnabled = true
	}

	// Per AI.md PART 8: Initialize color mode
	// A non-empty NO_COLOR takes precedence over the CLI flag and configuration.
	terminal.SetColorMode(terminal.ParseColorFlag(cliConfig.Output.Color))
	emojiValue := strings.ToLower(strings.TrimSpace(cliConfig.Output.Emoji))
	if emojiValue != "auto" && emojiValue != "yes" && emojiValue != "no" {
		return NewExitError(ExitConfig, fmt.Errorf("output.emoji must be auto, yes, or no"))
	}
	terminal.SetEmojiMode(terminal.ParseColorFlag(emojiValue))
	if colorFlag != "" {
		terminal.SetColorFlag(terminal.ParseColorFlag(colorFlag))
	}

	return nil
}

// EnsureCLIConfigFilePermissions checks that cli.yml is not group/world-readable.
// Per AI.md PART 32: if the file is world/group-readable (mode & 0o077 != 0), write a
// warning to stderr and return an error — never silently chmod it, as a compromised
// file must be noticed, not silently "fixed". The user must run chmod 0600 manually.
func EnsureCLIConfigFilePermissions(configFilePath string) error {
	info, err := os.Stat(configFilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stating CLI config file: %w", err)
	}
	if !isCLIConfigPathWritable(configFilePath) {
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("selected CLI config file %s is writable by group or others", configFilePath)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o044 != 0 && configFileContainsCredential(configFilePath) {
			log.Printf("warning: selected CLI config file %s contains credentials readable by group or others", configFilePath)
		}
		return nil
	}
	if info.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(os.Stderr, "WARNING: config file %s has insecure permissions (%s). "+
			"Run: chmod 0600 %s\n", configFilePath, info.Mode().Perm(), configFilePath)
		return fmt.Errorf("config file %s has insecure permissions; run: chmod 0600 %s",
			configFilePath, configFilePath)
	}
	if err := paths.EnsurePathOwnership(configFilePath); err != nil {
		return fmt.Errorf("verifying CLI config file ownership: %w", err)
	}

	return nil
}

// EnsureCLIDefaultTokenFilePermissions checks that the token file is not group/world-readable.
// Per AI.md PART 32: if the file is world/group-readable (mode & 0o077 != 0), write a
// warning to stderr and return an error — never silently chmod it.
func EnsureCLIDefaultTokenFilePermissions(tokenFilePath string) error {
	info, err := os.Stat(tokenFilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stating CLI token file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(os.Stderr, "WARNING: token file %s has insecure permissions (%s). "+
			"Run: chmod 0600 %s\n", tokenFilePath, info.Mode().Perm(), tokenFilePath)
		return fmt.Errorf("token file %s has insecure permissions; run: chmod 0600 %s",
			tokenFilePath, tokenFilePath)
	}
	if err := paths.EnsurePathOwnership(tokenFilePath); err != nil {
		return fmt.Errorf("verifying CLI token file ownership: %w", err)
	}

	return nil
}

// writeCLIDefaultTokenFile writes the default CLI token file with user-only access.
func writeCLIDefaultTokenFile(tokenValue string) error {
	return writeCLIAuthTokenFile(paths.TokenFile(), tokenValue)
}

func writeCLIAuthTokenFile(tokenFilePath, tokenValue string) error {
	return api.PersistTokenFile(tokenFilePath, tokenValue)
}

func persistCLIOwnerToken(token string) error {
	configFilePath := getCLIConfigFilePath()
	if !isCLIConfigPathWritable(configFilePath) {
		return fmt.Errorf("selected CLI configuration is read-only: %s", configFilePath)
	}
	var fileCLIConfig CLIConfig
	if data, err := os.ReadFile(configFilePath); err == nil {
		if err := config.UnmarshalConfigYAML(data, &fileCLIConfig); err != nil {
			return fmt.Errorf("reading CLI configuration for owner token: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading CLI configuration for owner token: %w", err)
	}
	if strings.TrimSpace(fileCLIConfig.Auth.Token) != "" {
		return nil
	}
	fileCLIConfig.Auth.Token = token
	if err := writeCLIConfigFile(fileCLIConfig, configFilePath); err != nil {
		return fmt.Errorf("saving owner token to CLI configuration: %w", err)
	}
	if cliConfig != nil {
		cliConfig.Auth.Token = token
		cliConfig.Server.Token = token
	}
	ownerTokenNoticeMu.Lock()
	if !ownerTokenNoticeShown {
		_, _ = fmt.Fprintf(os.Stderr, "Saved your owner token to %s\n", configFilePath)
		ownerTokenNoticeShown = true
	}
	ownerTokenNoticeMu.Unlock()
	return nil
}

// readCLIAuthTokenFile reads a token file and trims surrounding whitespace.
func readCLIAuthTokenFile(tokenFilePath string) (string, error) {
	tokenData, err := os.ReadFile(tokenFilePath)
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(tokenData)), nil
}

// getCLIConfigFilePath returns the resolved CLI config file paths.
func getCLIConfigFilePath() string {
	if cliConfigFilePath == "" {
		cliConfigFilePath = paths.ResolveConfigFilePath("")
	}

	return cliConfigFilePath
}

// getCLIAuthTokenFromEnv returns the documented CLI token environment variable.
func getCLIAuthTokenFromEnv() string {
	if envToken := os.Getenv("VIDVEIL_TOKEN"); envToken != "" {
		return envToken
	}
	return os.Getenv("TOKEN")
}

// getCLIServerAddressFromEnv returns the documented primary server environment variable.
func getCLIServerAddressFromEnv() string {
	return os.Getenv("VIDVEIL_SERVER_PRIMARY")
}

// getCLIOutputFormatFromEnv returns the documented output format environment variable.
func getCLIOutputFormatFromEnv() string {
	return os.Getenv("VIDVEIL_OUTPUT_FORMAT")
}

// getCLIOutputColorFromEnv returns the documented output color environment variable.
func getCLIOutputColorFromEnv() string {
	return os.Getenv("VIDVEIL_OUTPUT_COLOR")
}

// getCLITimeoutSecondsFromEnv returns the documented timeout environment variable.
func getCLITimeoutSecondsFromEnv() (int, error) {
	timeoutEnvValue := os.Getenv("VIDVEIL_SERVER_TIMEOUT")
	if timeoutEnvValue == "" {
		return 0, nil
	}

	var timeoutSeconds int
	if _, err := fmt.Sscanf(timeoutEnvValue, "%d", &timeoutSeconds); err != nil || timeoutSeconds <= 0 {
		return 0, NewExitError(ExitConfig, fmt.Errorf("invalid timeout value %q", timeoutEnvValue))
	}

	return timeoutSeconds, nil
}

// applyCLIEnvironmentOverrides applies env vars after config load but before flags.
func applyCLIEnvironmentOverrides() error {
	if envServerAddress := getCLIServerAddressFromEnv(); envServerAddress != "" {
		if err := validateCLIServerURL(envServerAddress); err != nil {
			return NewExitError(ExitConfig, fmt.Errorf("invalid server environment variable: %w", err))
		}
		cliConfig.Server.Address = envServerAddress
	}

	if envToken := getCLIAuthTokenFromEnv(); envToken != "" {
		cliConfig.Server.Token = envToken
	}

	if envOutputFormat := getCLIOutputFormatFromEnv(); envOutputFormat != "" {
		cliConfig.Output.Format = envOutputFormat
	}

	if envOutputColor := getCLIOutputColorFromEnv(); envOutputColor != "" {
		cliConfig.Output.Color = envOutputColor
	}
	if envOutputEmoji := strings.TrimSpace(os.Getenv("VIDVEIL_OUTPUT_EMOJI")); envOutputEmoji != "" {
		cliConfig.Output.Emoji = envOutputEmoji
	}

	timeoutSeconds, err := getCLITimeoutSecondsFromEnv()
	if err != nil {
		return err
	}
	if timeoutSeconds > 0 {
		cliConfig.Server.Timeout = timeoutSeconds
	}

	if debugEnvValue := os.Getenv("VIDVEIL_DEBUG"); debugEnvValue != "" {
		debugModeEnabled = config.IsTruthy(debugEnvValue)
	}

	return nil
}

// validateCLIServerURL verifies that a server URL is absolute and uses http or https.
func validateCLIServerURL(serverURL string) error {
	if serverURL == "" {
		return NewExitError(ExitConfig, fmt.Errorf("server URL is required"))
	}

	parsedServerURL, err := url.ParseRequestURI(serverURL)
	if err != nil {
		return fmt.Errorf("parse server URL: %w", err)
	}
	if parsedServerURL.Scheme != "http" && parsedServerURL.Scheme != "https" {
		return fmt.Errorf("URL must start with http:// or https://")
	}
	if parsedServerURL.Host == "" || parsedServerURL.User != nil {
		return fmt.Errorf("server URL must include a host and cannot include credentials")
	}

	return nil
}

type cliServerCandidate struct {
	source   string
	address  string
	explicit bool
	saveFlag bool
}

func cliSkipsServerResolution(args []string) bool {
	if versionFlagRequested {
		return true
	}
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return len(args) > 0 && (args[0] == "help" || args[0] == "--shell")
}

func resolveCLIServerAddress(args []string, interactive bool) error {
	if cliConfig == nil {
		return NewExitError(ExitConfig, fmt.Errorf("CLI configuration is unavailable"))
	}
	candidates := make([]cliServerCandidate, 0, 5)
	if serverAddressFlag != "" {
		candidates = append(candidates, cliServerCandidate{source: "--server", address: serverAddressFlag, explicit: true, saveFlag: true})
	}
	if address := strings.TrimSpace(os.Getenv("VIDVEIL_SERVER_PRIMARY")); address != "" {
		candidates = append(candidates, cliServerCandidate{source: "VIDVEIL_SERVER_PRIMARY", address: address, explicit: true})
	} else if address, set, err := domainEnvironmentServerAddress(); err != nil {
		return NewExitError(ExitConfig, err)
	} else if set {
		candidates = append(candidates, cliServerCandidate{source: "DOMAIN", address: address, explicit: true})
	}
	if configuredServerAddressOnDisk != "" {
		candidates = append(candidates, cliServerCandidate{source: "server.primary", address: configuredServerAddressOnDisk})
	}
	if address := officialSiteServerDefault(); address != "" {
		candidates = append(candidates, cliServerCandidate{source: "OfficialSite", address: address})
	}

	tried := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		tried = append(tried, candidate.address)
		if err := verifyCLIServerAddress(candidate.address); err != nil {
			if candidate.explicit {
				return NewExitError(ExitConfig, fmt.Errorf("%s server %q failed project discovery: %w", candidate.source, candidate.address, err))
			}
			continue
		}
		cliConfig.Server.Address = candidate.address
		cliServerAddressResolved = true
		if candidate.saveFlag {
			if err := saveCLIPrimaryIfUnset(candidate.address); err != nil {
				return err
			}
		}
		return nil
	}
	cliConfig.Server.Address = ""
	cliServerAddressResolved = true
	if interactive && len(args) == 0 {
		return nil
	}
	triedMessage := ""
	if len(tried) > 0 {
		triedMessage = "; checked " + strings.Join(tried, ", ")
	}
	return NewExitError(ExitConfig, fmt.Errorf("no VidVeil server passed /api/autodiscover; set --server, VIDVEIL_SERVER_PRIMARY, DOMAIN, or cli.yml server.primary%s", triedMessage))
}

func domainEnvironmentServerAddress() (string, bool, error) {
	domain := strings.TrimSpace(os.Getenv("DOMAIN"))
	if domain == "" {
		return "", false, nil
	}
	if strings.Contains(domain, "://") {
		if err := validateCLIServerURL(domain); err != nil {
			return "", false, fmt.Errorf("invalid DOMAIN URL: %w", err)
		}
		return domain, true, nil
	}
	if strings.ContainsAny(domain, "/?#@") {
		return "", false, fmt.Errorf("DOMAIN must be a host or a full HTTP(S) URL")
	}
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port != "" {
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 1 || portNumber > 65535 {
			return "", false, fmt.Errorf("PORT must be a valid TCP port")
		}
	}
	host := domain
	if ip := net.ParseIP(domain); ip != nil {
		if port != "" {
			host = net.JoinHostPort(domain, port)
		} else if strings.Contains(domain, ":") {
			host = "[" + domain + "]"
		}
	} else {
		parsedHost, err := url.Parse("//" + domain)
		if err != nil || parsedHost.Hostname() == "" || parsedHost.User != nil || parsedHost.Path != "" {
			return "", false, fmt.Errorf("DOMAIN must be a valid host")
		}
		if port != "" && parsedHost.Port() == "" {
			host = net.JoinHostPort(parsedHost.Hostname(), port)
		}
	}
	scheme := "https"
	if port == "80" {
		scheme = "http"
	}
	address := scheme + "://" + host
	if err := validateCLIServerURL(address); err != nil {
		return "", false, fmt.Errorf("invalid DOMAIN server: %w", err)
	}
	return address, true, nil
}

func verifyCLIServerAddress(serverAddress string) error {
	if err := validateCLIServerURL(serverAddress); err != nil {
		return err
	}
	timeout := 30
	apiVersion := "v1"
	if cliConfig != nil {
		if cliConfig.Server.Timeout > 0 {
			timeout = cliConfig.Server.Timeout
		}
		if cliConfig.Server.APIVersion != "" {
			apiVersion = cliConfig.Server.APIVersion
		}
	}
	serverClient := api.NewAPIClient(serverAddress, "", timeout, apiVersion)
	discovery, err := serverClient.Autodiscover()
	if err != nil {
		return err
	}
	if discovery == nil || !discovery.Ok || !strings.EqualFold(discovery.Name, ProjectName) {
		return fmt.Errorf("discovery response is not for %s", ProjectName)
	}
	return nil
}

func saveCLIPrimaryIfUnset(serverAddress string) error {
	if !isCLIConfigPathWritable(cliConfigFilePath) {
		return nil
	}
	current := strings.TrimSpace(configuredServerAddressOnDisk)
	if current != "" && verifyCLIServerAddress(current) == nil {
		return nil
	}
	var fileCLIConfig CLIConfig
	if data, err := os.ReadFile(cliConfigFilePath); err == nil {
		if err := config.UnmarshalConfigYAML(data, &fileCLIConfig); err != nil {
			return fmt.Errorf("reading CLI configuration before saving server address: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading CLI configuration before saving server address: %w", err)
	}
	fileCLIConfig.Server.Address = serverAddress
	if err := writeCLIConfigFile(fileCLIConfig, cliConfigFilePath); err != nil {
		return err
	}
	configuredServerAddressOnDisk = serverAddress
	cliConfigHasSavedServerAddress = true
	return nil
}

// writeCLIConfigFile writes the CLI config file to disk using the spec-aligned yaml shape.
func writeCLIConfigFile(fileCLIConfig CLIConfig, configFilePath string) error {
	if !isCLIConfigPathWritable(configFilePath) {
		return fmt.Errorf("selected CLI configuration is read-only: %s", configFilePath)
	}
	configDirPath := filepath.Dir(configFilePath)
	if err := os.MkdirAll(configDirPath, 0700); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}
	if err := os.Chmod(configDirPath, 0700); err != nil {
		return fmt.Errorf("setting config directory permissions: %w", err)
	}
	if err := paths.EnsurePathOwnership(configDirPath); err != nil {
		return fmt.Errorf("verifying config directory ownership: %w", err)
	}

	if fileCLIConfig.Server.APIVersion == "" {
		fileCLIConfig.Server.APIVersion = "v1"
	}
	if fileCLIConfig.Server.Retry == 0 {
		fileCLIConfig.Server.Retry = 3
	}
	if fileCLIConfig.Server.RetryDelay == 0 {
		fileCLIConfig.Server.RetryDelay = 1
	}
	if fileCLIConfig.Output.Pager == "" {
		fileCLIConfig.Output.Pager = "auto"
	}
	if fileCLIConfig.Logging.Level == "" {
		fileCLIConfig.Logging.Level = "warn"
	}
	if fileCLIConfig.Logging.Rotate == "" {
		fileCLIConfig.Logging.Rotate = "weekly,50MB"
	}
	if fileCLIConfig.Logging.Keep == "" {
		fileCLIConfig.Logging.Keep = "none"
	}
	if fileCLIConfig.Cache.TTL == "" {
		fileCLIConfig.Cache.TTL = "5m"
	}
	if fileCLIConfig.Cache.MaxSize == "" {
		fileCLIConfig.Cache.MaxSize = "100MB"
	}
	if fileCLIConfig.Update.CheckInterval == "" {
		fileCLIConfig.Update.CheckInterval = "per_invocation"
	}
	if fileCLIConfig.Auth.Token == "" {
		if fileCLIConfig.Token != "" {
			fileCLIConfig.Auth.Token = fileCLIConfig.Token
		} else if fileCLIConfig.Server.Token != "" {
			fileCLIConfig.Auth.Token = fileCLIConfig.Server.Token
		}
	}
	fileCLIConfig.Server.Token = ""
	fileCLIConfig.Token = ""

	data, err := yaml.Marshal(fileCLIConfig)
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	content := "# VidVeil CLI Configuration\n# Edit this file or use --server/--token flags\n\n" + string(data)
	if err := os.WriteFile(configFilePath, []byte(content), 0600); err != nil {
		return fmt.Errorf("writing config file: %w", err)
	}

	return nil
}

func isCLIConfigPathWritable(configFilePath string) bool {
	configDirectoryAbsolutePath, configDirectoryAbsoluteErr := filepath.Abs(paths.ConfigDir())
	selectedConfigAbsolutePath, selectedConfigAbsoluteErr := filepath.Abs(configFilePath)
	if configDirectoryAbsoluteErr != nil || selectedConfigAbsoluteErr != nil {
		return false
	}
	selectedRelativePath, selectedRelativeErr := filepath.Rel(configDirectoryAbsolutePath, selectedConfigAbsolutePath)
	if selectedRelativeErr != nil || selectedRelativePath == ".." || strings.HasPrefix(selectedRelativePath, ".."+string(os.PathSeparator)) {
		return false
	}
	configDirectoryPath, configDirectoryErr := resolveCLIPathThroughExistingSymlinks(paths.ConfigDir())
	selectedConfigPath, selectedConfigErr := resolveCLIPathThroughExistingSymlinks(configFilePath)
	if configDirectoryErr != nil || selectedConfigErr != nil {
		return false
	}
	relativePath, err := filepath.Rel(configDirectoryPath, selectedConfigPath)
	return err == nil && relativePath != ".." && !strings.HasPrefix(relativePath, ".."+string(os.PathSeparator))
}

func resolveCLIPathThroughExistingSymlinks(path string) (string, error) {
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if fileInfo, statErr := os.Lstat(absolutePath); statErr == nil && fileInfo.Mode()&os.ModeSymlink != 0 {
		return filepath.EvalSymlinks(absolutePath)
	}
	resolvedPath, err := filepath.EvalSymlinks(absolutePath)
	if err == nil {
		return resolvedPath, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	parentPath := filepath.Dir(absolutePath)
	if parentPath == absolutePath {
		return "", err
	}
	resolvedParentPath, parentErr := resolveCLIPathThroughExistingSymlinks(parentPath)
	if parentErr != nil {
		return "", parentErr
	}
	return filepath.Join(resolvedParentPath, filepath.Base(absolutePath)), nil
}

func configFileContainsCredential(configFilePath string) bool {
	data, err := os.ReadFile(configFilePath)
	if err != nil {
		return false
	}
	contents := strings.ToLower(string(data))
	return strings.Contains(contents, "token:") || strings.Contains(contents, "password:")
}

// initAPIClient initializes the API client
// Per AI.md PART 1: Function names MUST reveal intent - "initClient" is ambiguous
func initAPIClient() {
	apiClient = api.NewAPIClient(cliConfig.Server.Address, cliConfig.Server.Token, cliConfig.Server.Timeout, cliConfig.Server.APIVersion)
	apiClient.SetOwnerTokenSaver(persistCLIOwnerToken)
	// Per AI.md PART 32: User-Agent uses hardcoded project name with version
	apiClient.SetUserAgent(Version)
	// Per AI.md PART 8: --lang {code} selects the Accept-Language header sent
	// with every CLI API request. Read from the environment so both the flag
	// and a pre-set env var apply.
	apiClient.SetLanguage(resolveCLILanguage())
}

func resolveCLILanguage() string {
	if language := strings.TrimSpace(cliLanguageFlag); language != "" {
		return language
	}
	if cliConfig != nil && cliConfig.Lang != "" && cliConfig.Lang != "auto" {
		return cliConfig.Lang
	}
	for _, variable := range []string{"LC_ALL", "LANG"} {
		value := strings.TrimSpace(os.Getenv(variable))
		if value == "" {
			continue
		}
		value = strings.SplitN(value, ".", 2)[0]
		value = strings.ReplaceAll(value, "_", "-")
		if i18n.GlobalTranslator().HasLocale(value) {
			return value
		}
		if prefix, _, found := strings.Cut(value, "-"); found {
			if i18n.GlobalTranslator().HasLocale(prefix) {
				return prefix
			}
		}
	}
	return i18n.DefaultLocale
}

// CheckServerConnection checks if the server is reachable
// Per AI.md PART 1: Function names MUST reveal intent
// Returns true if healthy, false otherwise (with optional error)
func CheckServerConnection() (bool, error) {
	if apiClient == nil || cliConfig == nil || cliConfig.Server.Address == "" {
		return false, nil
	}
	healthy, err := apiClient.Health()
	if err != nil || !healthy {
		return healthy, err
	}
	if strings.TrimSpace(cliConfig.Server.Token) != "" {
		if _, err := apiClient.CheckAuth(); err != nil {
			return false, err
		}
	}
	return true, nil
}

func persistCLIFlagTokenIfConfirmed() error {
	if apiTokenFlag == "" || cliConfig == nil || cliConfig.Server.Address == "" || cliConfig.Auth.TokenFile != "" || !isCLIConfigPathWritable(cliConfigFilePath) {
		return nil
	}
	if configuredTokenOnDisk != "" {
		valid, determined := checkCLITokenValidity(cliConfig.Server.Address, configuredTokenOnDisk)
		if !determined || valid {
			return nil
		}
	}
	valid, determined := checkCLITokenValidity(cliConfig.Server.Address, apiTokenFlag)
	if !determined || !valid {
		return nil
	}
	cliConfig.Auth.Token = apiTokenFlag
	return writeCLIConfigFile(*cliConfig, cliConfigFilePath)
}

func checkCLITokenValidity(serverAddress, token string) (valid, determined bool) {
	serverClient := api.NewAPIClient(serverAddress, token, cliConfig.Server.Timeout, cliConfig.Server.APIVersion)
	_, err := serverClient.CheckAuth()
	if err == nil {
		return true, true
	}
	var statusError *api.StatusError
	if errors.As(err, &statusError) && statusError.StatusCode == 401 {
		return false, true
	}
	return false, false
}

// startCLIBackgroundDiscovery refreshes server connection settings from /api/autodiscover.
func startCLIBackgroundDiscovery() {
	if apiClient == nil || cliConfig == nil || cliConfig.Server.Address == "" || !isCLIConfigPathWritable(getCLIConfigFilePath()) {
		return
	}

	discoveryClient := apiClient
	configFilePath := getCLIConfigFilePath()
	fileCLIConfig := *cliConfig
	go func() {
		discoveredConfig, err := discoverCLIServerConfig(discoveryClient, fileCLIConfig)
		if err != nil {
			return
		}
		if err := writeCLIConfigFile(discoveredConfig, configFilePath); err != nil {
			log.Printf("warning: failed to save autodiscovered CLI configuration: %v", err)
		}
	}()
}

// discoverCLIServerConfig merges autodiscover settings into the current CLI config.
func discoverCLIServerConfig(discoveryClient *api.APIClient, fileCLIConfig CLIConfig) (CLIConfig, error) {
	discoveryResponse, err := discoveryClient.Autodiscover()
	if err != nil {
		return fileCLIConfig, err
	}

	if discoveryResponse.Primary != "" {
		if err := validateCLIServerURL(discoveryResponse.Primary); err == nil {
			fileCLIConfig.Server.Address = discoveryResponse.Primary
		}
	}

	if discoveryResponse.APIVersion != "" {
		fileCLIConfig.Server.APIVersion = discoveryResponse.APIVersion
	}
	if discoveryResponse.Timeout > 0 {
		fileCLIConfig.Server.Timeout = discoveryResponse.Timeout
	}
	if discoveryResponse.Retry > 0 {
		fileCLIConfig.Server.Retry = discoveryResponse.Retry
	}
	if discoveryResponse.RetryDelay > 0 {
		fileCLIConfig.Server.RetryDelay = discoveryResponse.RetryDelay
	}

	return fileCLIConfig, nil
}

// printConnectionWarning prints a warning if server is unreachable
// Per AI.md PART 1: Function names MUST reveal intent
// Per AI.md PART 8: Respects NO_COLOR
func printConnectionWarning(err error) {
	fmt.Fprintf(os.Stderr, "%s Cannot reach server at %s\n",
		terminal.WarningIcon(), cliConfig.Server.Address)
	if err != nil && debugModeEnabled {
		fmt.Fprintf(os.Stderr, "  Error: %v\n", err)
	}
}

// printCLIHelpMessage prints CLI help message
// Per AI.md PART 1: Function names MUST reveal intent - "printHelp" is ambiguous
func printCLIHelpMessage() {
	serverHelp := "Server URL"
	if serverDefault := GetCLIHelpServerDefault(); serverDefault != "" {
		serverHelp += " (default: " + serverDefault + ")"
	}
	fmt.Printf(`%s %s - CLI client for VidVeil video search

Usage:
  %s [args] [flags]
  %s                    # TUI mode (no args)

Flags:
  -h, --help                        Show help
  -v, --version                     Show version
      --shell completions [SHELL]   Print shell completions (auto-detect if SHELL omitted)
      --shell init [SHELL]          Print shell init command (auto-detect if SHELL omitted)
      --shell --help                Show shell integration help
      --server URL                  %s
      --token TOKEN                 API token for authentication
      --token-file FILE             Read token from file
      --config FILE                 Config file name or path (default: cli.yml)
      --output FORMAT               Output format: json, yaml, csv, table, plain (default: table)
      --timeout SECONDS             Request timeout in seconds (default: 30)
      --debug                       Debug output
      --color {auto|yes|no}         Color output (default: auto, respects NO_COLOR)
      --lang CODE                   Language for output (default: auto)
      --update [CMD]                Self-update (--update --help for details)

Commands:
  search <query>                    Search for videos
  engines                           List available search engines
  bangs                             List bang shortcuts
  probe                             Test engine availability
  health                            Check server health
  favorites                         List and manage private favorites
  api                               Make a direct request to a server API route
  login                             Save API token for future use

Completions: bash, zsh, fish, powershell, pwsh; init also accepts sh, dash, and ksh

Environment Variables:
  VIDVEIL_SERVER_PRIMARY            Server URL
  DOMAIN, PORT                      Server host and optional port
  VIDVEIL_TOKEN, TOKEN              API token
  VIDVEIL_SERVER_TIMEOUT            Request timeout
  VIDVEIL_OUTPUT_FORMAT             Output format
  VIDVEIL_OUTPUT_COLOR              Output color
  VIDVEIL_OUTPUT_EMOJI              Output emoji
  VIDVEIL_DEBUG                     Debug output

Run without arguments for interactive TUI mode.

Examples:
  %s "search term"                Search for videos
  %s search --limit 20 "test"     Search with limit
  %s engines --enabled            List enabled engines
  %s bangs                        List bang shortcuts
  %s health                       Check server health
  %s favorites list               List private favorites
  %s api request GET /api/v1/stats Request aggregate server statistics
  %s --output json "query"        Output as JSON
  %s login                        Save token interactively
  %s --shell completions bash     Output bash completions

Run '%s <command> --help' for more information about a command.
`, BinaryName, Version, BinaryName, BinaryName, serverHelp, BinaryName, BinaryName, BinaryName, BinaryName, BinaryName, BinaryName, BinaryName, BinaryName, BinaryName, BinaryName, BinaryName)
}

func GetCLIHelpServerDefault() string {
	return officialSiteServerDefault()
}

func cliStartupBanner() commonbanner.Banner {
	name := BinaryName
	if name == "" {
		name = filepath.Base(os.Args[0])
	}
	groups := [][]commonbanner.Line{{
		{Plain: name + " · " + Version, Fancy: "🚀 " + name + " · 📦 " + Version},
	}}
	serverAddress := ""
	if cliConfig != nil {
		serverAddress = strings.TrimSpace(cliConfig.Server.Address)
	}
	if serverAddress != "" {
		groups = append(groups, []commonbanner.Line{{Icon: "📡", Plain: "Server: " + serverAddress}})
	}
	micro := name
	if serverAddress != "" {
		micro += " " + serverAddress
	}
	return commonbanner.Banner{Groups: groups, Micro: micro}
}

func cliStartupBannerLines() []string {
	banner := cliStartupBanner()
	lines := make([]string, 0, len(banner.Groups))
	for _, group := range banner.Groups {
		for _, line := range group {
			if line.Fancy != "" {
				lines = append(lines, line.Fancy)
			} else if line.Icon != "" {
				lines = append(lines, line.Icon+" "+line.Plain)
			} else {
				lines = append(lines, line.Plain)
			}
		}
	}
	return lines
}

func officialSiteServerDefault() string {
	parsed, err := url.Parse(strings.TrimSpace(OfficialSite))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" || parsed.User != nil {
		return ""
	}
	return strings.TrimRight(parsed.String(), "/")
}

// IsCLITUIEnabled reports whether interactive TUI autostart is enabled.
func IsCLITUIEnabled() bool {
	return cliConfig == nil || cliConfig.TUI.Enabled
}

// PrintCLIVersionInfo prints CLI version information
// Per AI.md PART 1: Function names MUST reveal intent - "printVersion" is ambiguous
func PrintCLIVersionInfo() {
	// Per AI.md PART 32: CLI versioning is the same as the main application;
	// PART 13 --version format applies to the CLI as well
	commitID := CommitID
	if len(commitID) > 7 {
		commitID = commitID[:7]
	}
	fmt.Printf("%s %s (%s)\n", BinaryName, Version, commitID)
	fmt.Printf("Built: %s\n", BuildDate)
	fmt.Printf("Go: %s\n", runtime.Version())
	fmt.Printf("OS/Arch: %s/%s\n", runtime.GOOS, runtime.GOARCH)
}
