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
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/client/api"
	"github.com/apimgr/vidveil/src/client/gui"
	paths "github.com/apimgr/vidveil/src/client/paths"
	"github.com/apimgr/vidveil/src/common/display"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/apimgr/vidveil/src/config"
	serverlogging "github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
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

// CLIServerConfig holds the persisted server connection settings.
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
	Quiet   bool   `yaml:"quiet"`
	Verbose bool   `yaml:"verbose"`
}

func (output *CLIOutputConfig) UnmarshalYAML(node *yaml.Node) error {
	var input struct {
		Format  *string `yaml:"format"`
		Quiet   *bool   `yaml:"quiet"`
		Verbose *bool   `yaml:"verbose"`
	}
	if err := node.Decode(&input); err != nil {
		return err
	}
	if input.Format != nil {
		output.Format = *input.Format
	}
	if input.Quiet != nil {
		output.Quiet = *input.Quiet
	}
	if input.Verbose != nil {
		output.Verbose = *input.Verbose
	}
	return nil
}

type CLITerminalConfig struct {
	Color string `yaml:"color"`
	Emoji string `yaml:"emoji,omitempty"`
	Pager string `yaml:"pager"`
}

func (terminal *CLITerminalConfig) UnmarshalYAML(node *yaml.Node) error {
	var input struct {
		Color interface{} `yaml:"color"`
		Emoji interface{} `yaml:"emoji"`
		Pager *string     `yaml:"pager"`
	}
	if err := node.Decode(&input); err != nil {
		return err
	}
	if input.Pager != nil {
		terminal.Pager = *input.Pager
	}
	if input.Color != nil {
		value, err := cliOutputScalar(input.Color, "terminal.color")
		if err != nil {
			return err
		}
		terminal.Color, err = normalizeCLIOutputColor(value)
		if err != nil {
			return err
		}
	}
	if input.Emoji != nil {
		value, err := cliOutputScalar(input.Emoji, "terminal.emoji")
		if err != nil {
			return err
		}
		terminal.Emoji, err = normalizeCLIOutputEmoji(value)
		if err != nil {
			return err
		}
	}
	return nil
}

func cliOutputScalar(value interface{}, key string) (string, error) {
	switch value := value.(type) {
	case string:
		return value, nil
	case bool, int, int64, uint64, float64:
		return fmt.Sprint(value), nil
	default:
		return "", fmt.Errorf("%s", translateCLIMessage("error.output.scalar", "key", key))
	}
}

func normalizeCLIOutputColor(value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, "auto") || value == "" {
		return "auto", nil
	}
	enabled, err := config.ParseBool(value, false)
	if err != nil {
		return value, nil
	}
	if enabled {
		return "on", nil
	}
	return "off", nil
}

func normalizeCLIOutputEmoji(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", nil
	}
	enabled, err := config.ParseBool(value, false)
	if err != nil {
		return "", fmt.Errorf("%s", translateCLIMessage("error.output.emoji"))
	}
	if enabled {
		return "yes", nil
	}
	return "no", nil
}

// CLILogConfig holds persisted logging preferences.
type CLILogConfig struct {
	Level     string `yaml:"level"`
	File      string `yaml:"file"`
	Rotate    string `yaml:"rotate"`
	Retention string `yaml:"retention"`
}

// CLICacheConfig holds persisted cache preferences.
type CLICacheConfig struct {
	ResponseExpiry string `yaml:"response_expiry"`
	MaxSize        string `yaml:"max_size"`
}

func (cache *CLICacheConfig) UnmarshalYAML(node *yaml.Node) error {
	var input struct {
		ResponseExpiry interface{} `yaml:"response_expiry"`
		MaxSize        interface{} `yaml:"max_size"`
	}
	if err := node.Decode(&input); err != nil {
		return err
	}
	if input.ResponseExpiry != nil {
		value, err := cliOutputScalar(input.ResponseExpiry, "cache.response_expiry")
		if err != nil {
			return err
		}
		cache.ResponseExpiry = value
	}
	if input.MaxSize != nil {
		value, err := cliOutputScalar(input.MaxSize, "cache.max_size")
		if err != nil {
			return err
		}
		cache.MaxSize = value
	}
	return nil
}

func cliResponseCacheDuration(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, fmt.Errorf("cache.response_expiry is required")
	}
	if seconds, err := strconv.ParseFloat(value, 64); err == nil {
		if seconds < 0 {
			return 0, fmt.Errorf("cache.response_expiry cannot be negative")
		}
		return time.Duration(seconds * float64(time.Minute)), nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil {
		return 0, err
	}
	if duration < 0 {
		return 0, fmt.Errorf("cache.response_expiry cannot be negative")
	}
	return duration, nil
}

func cliResponseCacheEnabled() bool {
	if cliConfig == nil {
		return false
	}
	duration, err := cliResponseCacheDuration(cliConfig.Cache.ResponseExpiry)
	return err == nil && duration > 0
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

		return 0, fmt.Errorf("%s", translateCLIMessage("error.timeout.invalid", "value", parsedTimeoutValue))
	default:
		return 0, fmt.Errorf("%s", translateCLIMessage("error.timeout.type", "type", fmt.Sprintf("%T", timeoutValue)))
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
		URL        string      `yaml:"url"`
		APIVersion string      `yaml:"api_version"`
		Timeout    interface{} `yaml:"timeout"`
		Retry      int         `yaml:"retry"`
		RetryDelay interface{} `yaml:"retry_delay"`
	}

	if err := node.Decode(&rawServerConfig); err != nil {
		return err
	}

	cliServerConfig.Address = rawServerConfig.URL
	cliServerConfig.APIVersion = rawServerConfig.APIVersion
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
		URL        string `yaml:"url,omitempty"`
		APIVersion string `yaml:"api_version,omitempty"`
		Timeout    string `yaml:"timeout,omitempty"`
		Retry      int    `yaml:"retry,omitempty"`
		RetryDelay string `yaml:"retry_delay,omitempty"`
	}{
		URL:        cliServerConfig.Address,
		APIVersion: cliServerConfig.APIVersion,
		Timeout:    formatCLITimeoutDuration(cliServerConfig.Timeout),
		Retry:      cliServerConfig.Retry,
		RetryDelay: formatCLITimeoutDuration(cliServerConfig.RetryDelay),
	}, nil
}

// CLIConfig holds CLI configuration
// Per AI.md PART 1: Type names MUST be specific - "Config" is ambiguous
type CLIConfig struct {
	App      CLIAppConfig      `yaml:"app"`
	Defaults CLIDefaultsConfig `yaml:"defaults"`
	Server   CLIServerConfig   `yaml:"server"`
	Display  CLIDisplayConfig  `yaml:"display"`
	Auth     CLIAuthConfig     `yaml:"auth"`
	Terminal CLITerminalConfig `yaml:"terminal"`
	Update   CLIUpdateConfig   `yaml:"update"`
	Output   CLIOutputConfig   `yaml:"output"`
	Logging  CLILogConfig      `yaml:"logging"`
	Cache    CLICacheConfig    `yaml:"cache"`
	TUI      CLITUIConfig      `yaml:"tui"`
	Debug    bool              `yaml:"debug"`
}

// CLIAppConfig holds the client's own persistent state record.
type CLIAppConfig struct {
	SpecVersion string `yaml:"spec_version"`
}

// CLIUpdateConfig controls per-invocation update discovery and channel.
type CLIUpdateConfig struct {
	Auto bool `yaml:"auto_install"`
}

// CLIDefaultsConfig holds client defaults that are separate from runtime flags.
type CLIDefaultsConfig struct {
	Lang string `yaml:"lang"`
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
	// Per AI.md PART 8: --color flag (auto, on, off)
	colorFlag              string
	debugModeEnabled       bool
	debugFlagProvided      bool
	updateConsentProvided  bool
	cliEarlyActionComplete bool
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
	startupDisplayEnv, err := prepareCLIInvocation(&args)
	if err != nil {
		return err
	}
	if cliEarlyActionComplete {
		return nil
	}
	if versionFlagRequested {
		PrintCLIVersionInfo()
		return nil
	}
	if len(args) == 0 {
		return runCLIWithoutCommand(startupDisplayEnv)
	}
	return dispatchCLICommand(args)
}

func prepareCLIInvocation(args *[]string) (display.DisplayEnv, error) {
	*args = ParseCLIGlobalFlags(*args)
	if cliFlagParseError != nil {
		return display.DisplayEnv{}, cliFlagParseError
	}
	if versionFlagRequested {
		return display.DisplayEnv{}, nil
	}
	if cliEarlyActionComplete {
		return display.DisplayEnv{}, nil
	}
	if err := prepareClientReset(getCLIConfigFilePath(), clientResetPaths{
		config: paths.ConfigDir(), data: paths.DataDir(), cache: paths.CacheDir(), logs: paths.LogDir(),
	}); err != nil {
		return display.DisplayEnv{}, err
	}
	if err := paths.EnsureClientDirs(); err != nil {
		return display.DisplayEnv{}, fmt.Errorf("%s: %w", translateCLIMessage("error.client.directories"), err)
	}
	if err := LoadCLIConfigFromFile(); err != nil {
		return display.DisplayEnv{}, err
	}
	if err := initializeCLILogging(); err != nil {
		return display.DisplayEnv{}, err
	}
	logCLIUpdateCompletionIfRestarted()
	startupDisplayEnv := display.DetectDisplayEnv()
	if !versionFlagRequested && !cliSkipsServerResolution(*args) {
		interactive := len(*args) == 0 && (startupDisplayEnv.IsTerminal || startupDisplayEnv.HasDisplay)
		if err := resolveCLIServerAddress(*args, interactive); err != nil {
			return display.DisplayEnv{}, err
		}
	}
	if versionFlagRequested {
		return startupDisplayEnv, nil
	}
	initAPIClient()
	if err := persistCLIFlagTokenIfConfirmed(); err != nil {
		return display.DisplayEnv{}, err
	}
	if err := checkCLIUpdateBeforeRequests(cliUpdateCheckIsInteractive(*args, startupDisplayEnv)); err != nil {
		return display.DisplayEnv{}, err
	}
	return startupDisplayEnv, nil
}

func cliUpdateCheckIsInteractive(args []string, displayEnv display.DisplayEnv) bool {
	return len(args) == 0 && displayEnv.IsTerminal
}

func runCLIWithoutCommand(startupDisplayEnv display.DisplayEnv) error {
	displayEnv, err := resolveCLIInteractiveDisplayMode(startupDisplayEnv)
	if err != nil {
		return err
	}
	if displayEnv.IsAutoDetectDisplayModeGUI() && gui.IsGUIAvailable() {
		return launchCLIGUI()
	}
	if shouldRunCLIInlineSetup(displayEnv) {
		return runCLIInlineSetup()
	}
	if shouldRunCLITUI(displayEnv) {
		return runCLITUI(displayEnv)
	}
	if displayEnv.Mode == display.DisplayModeHeadless {
		return fmt.Errorf("%s", i18n.Translate(resolveCLILanguage(), "cli.headless.no_interactive"))
	}
	printCLIHelpMessage()
	return nil
}

func resolveCLIInteractiveDisplayMode(displayEnv display.DisplayEnv) (display.DisplayEnv, error) {
	if os.Getenv("TERM") == "dumb" {
		displayEnv.Mode = display.DisplayModeCLI
		return displayEnv, nil
	}
	switch cliConfig.Display.Mode {
	case "gui":
		if !displayEnv.HasDisplay || !gui.IsGUIAvailable() {
			return display.DisplayEnv{}, NewExitError(ExitGeneral, fmt.Errorf("%s", translateCLIMessage("error.display.gui_unavailable")))
		}
		displayEnv.Mode = display.DisplayModeGUI
	case "tui":
		if !displayEnv.IsTerminal || !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
			return display.DisplayEnv{}, NewExitError(ExitGeneral, fmt.Errorf("%s", translateCLIMessage("error.display.tui_unavailable")))
		}
		displayEnv.Mode = display.DisplayModeTUI
	case "", "auto":
		if displayEnv.Mode == display.DisplayModeGUI && !gui.IsGUIAvailable() {
			if displayEnv.IsTerminal && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
				displayEnv.Mode = display.DisplayModeTUI
			} else {
				displayEnv.Mode = display.DisplayModeHeadless
			}
		}
	default:
		return display.DisplayEnv{}, NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.display.invalid", "mode", cliConfig.Display.Mode)))
	}
	return displayEnv, nil
}

func shouldRunCLIInlineSetup(displayEnv display.DisplayEnv) bool {
	return !IsServerConfigured() && displayEnv.Mode != display.DisplayModeGUI &&
		term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) &&
		(displayEnv.Mode == display.DisplayModeCLI || displayEnv.Cols < 40)
}

func runCLIInlineSetup() error {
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

func shouldRunCLITUI(displayEnv display.DisplayEnv) bool {
	return displayEnv.Mode == display.DisplayModeTUI && displayEnv.IsTerminal && IsCLITUIEnabled()
}

func runCLITUI(displayEnv display.DisplayEnv) error {
	if !IsServerConfigured() {
		if err := runSetupWizard(); err != nil {
			return err
		}
		if err := initializeCLILogging(); err != nil {
			return err
		}
		initAPIClient()
		if err := checkCLIUpdateBeforeRequests(displayEnv.IsTerminal || displayEnv.HasDisplay); err != nil {
			return err
		}
	}
	return runInteractiveTUI()
}

func launchCLIGUI() error {
	guiCfg := cliGUIConfig()
	return gui.Launch(guiCfg)
}

func cliGUIConfig() *gui.GUIConfig {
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
		CheckUpdate:    cliGUIUpdateStatus,
		ApplyUpdate:    func() error { return RunCLIUpdateCommand([]string{"yes"}) },
	}
	if cliAutostartSupported() {
		guiCfg.AutostartEnabled = cliAutostartEnabled
		guiCfg.SetAutostart = setCLIAutostartEnabled
	}
	if cliConfig != nil {
		if cliResponseCacheEnabled() {
			cacheTTL, _ := cliResponseCacheDuration(cliConfig.Cache.ResponseExpiry)
			cacheSize, _ := config.ParseSizeBytes(cliConfig.Cache.MaxSize)
			guiCfg.CacheDirectory = paths.CacheDir()
			guiCfg.CacheEnabled = true
			guiCfg.CacheTTL = cacheTTL
			guiCfg.CacheMaxBytes = int64(cacheSize)
		}
		guiCfg.ServerURL = cliConfig.Server.Address
		guiCfg.Token = cliConfig.Server.Token
		guiCfg.APIVersion = cliConfig.Server.APIVersion
		guiCfg.Timeout = cliConfig.Server.Timeout
		guiCfg.Retry = cliConfig.Server.Retry
		guiCfg.RetryDelay = time.Duration(cliConfig.Server.RetryDelay) * time.Second
	}
	return guiCfg
}

func cliGUIUpdateStatus() (string, error) {
	info, err := CheckCLIUpdate()
	if err != nil {
		return "", err
	}
	if info == nil || !info.UpdateAvailable {
		return i18n.Translate(resolveCLILanguage(), "cli.update.current"), nil
	}
	return i18n.TranslateFormat(resolveCLILanguage(), "cli.update.available", "version", info.LatestVersion), nil
}

func dispatchCLICommand(args []string) error {
	if args[0] == "--" {
		return RunSearchCommand(args[1:])
	}
	command := newCLICommandTree(args)
	command.SetArgs(args)
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	return command.Execute()
}

func newCLICommandTree(rawArgs []string) *cobra.Command {
	commandRunners := map[string]func([]string) error{
		"search":    runCLICommandSearch,
		"engines":   func(args []string) error { return runCLICommandSearchRelated(RunEnginesCommand, args) },
		"bangs":     func(args []string) error { return runCLICommandSearchRelated(RunBangsCommand, args) },
		"login":     RunLoginCommand,
		"probe":     RunProbeCommand,
		"health":    RunHealthCommand,
		"favorites": RunFavoritesCommand,
		"api":       RunAPICommand,
	}
	runRawCommand := func(name string) error {
		if len(rawArgs) > 0 && rawArgs[0] == name {
			return commandRunners[name](rawArgs[1:])
		}
		return runCLICommandSearch(rawArgs)
	}
	root := &cobra.Command{
		Use:              filepath.Base(os.Args[0]) + " [args] [flags]",
		Args:             cobra.ArbitraryArgs,
		TraverseChildren: true,
		SilenceErrors:    true,
		SilenceUsage:     true,
		RunE:             func(_ *cobra.Command, _ []string) error { return runCLICommandSearch(rawArgs) },
	}
	addCLICompletionFlags(root.PersistentFlags(), cliCompletionGlobalFlags)
	root.InitDefaultHelpFlag()
	for _, definition := range cliCompletionCommands {
		root.AddCommand(newCLIChildCommand(definition, func(_ []string) error { return runRawCommand(definition.name) }))
	}
	root.InitDefaultHelpCmd()
	for _, command := range root.Commands() {
		command.InitDefaultHelpCmd()
	}
	root.SetHelpFunc(func(command *cobra.Command, _ []string) {
		printCLICommandHelp(command.Name())
	})
	return root
}

func newCLIChildCommand(definition cliCompletionCommandDefinition, run func([]string) error) *cobra.Command {
	command := &cobra.Command{
		Use:   definition.usage,
		Short: cliCommandDescription(definition.name),
		Args:  cobra.ArbitraryArgs,
		RunE:  func(_ *cobra.Command, args []string) error { return run(args) },
	}
	command.InitDefaultHelpFlag()
	addCLICompletionFlags(command.Flags(), definition.flags)
	return command
}

func cliCommandDescription(name string) string {
	message := translateCLIMessage("help."+name, "binary", BinaryName)
	return strings.SplitN(message, "\n", 2)[0]
}

func addCLICompletionFlags(flags *pflag.FlagSet, definitions []cliCompletionFlagDefinition) {
	for _, definition := range definitions {
		name := strings.TrimLeft(definition.name, "-")
		if definition.name == "--help" || definition.name == "-h" || definition.name == "--version" {
			continue
		}
		if definition.name == "-v" {
			flags.BoolP("version", "v", false, definition.description)
			continue
		}
		if definition.value {
			flags.String(name, "", definition.description)
			if definition.name == "--update" {
				flags.Lookup(name).NoOptDefVal = "yes"
			}
			continue
		}
		flags.Bool(name, false, definition.description)
	}
}

func runCLICommandSearch(args []string) error {
	if healthy, err := CheckServerConnection(); !healthy && cliConfig.Server.Address != "" {
		printConnectionWarning(err)
	}
	return RunSearchCommand(args)
}

func runCLICommandSearchRelated(run func([]string) error, args []string) error {
	if healthy, err := CheckServerConnection(); !healthy && cliConfig.Server.Address != "" {
		printConnectionWarning(err)
	}
	return run(args)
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
		return fmt.Errorf("%s", translateCLIMessage("error.log.path_required"))
	}

	defaultLogFilePath := paths.LogFile()
	if cliConfig != nil && strings.TrimSpace(cliConfig.Logging.File) != "" {
		if !filepath.IsAbs(logFilePath) {
			log.Print(translateCLIMessage("warning.log.path_fallback", "path", defaultLogFilePath))
			logFilePath = defaultLogFilePath
		} else if _, err := os.Stat(filepath.Dir(logFilePath)); err != nil {
			log.Print(translateCLIMessage("warning.log.directory_fallback", "path", defaultLogFilePath))
			logFilePath = defaultLogFilePath
		}
	}

	rotatingLogFile, err := openCLIRotatingLogFile(logFilePath)
	if err != nil && logFilePath != defaultLogFilePath {
		log.Print(translateCLIMessage("warning.log.file_fallback", "path", defaultLogFilePath))
		logFilePath = defaultLogFilePath
		rotatingLogFile, err = openCLIRotatingLogFile(logFilePath)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.log.open"), err)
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
		if configuredRetention := strings.TrimSpace(cliConfig.Logging.Retention); configuredRetention != "" {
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

// ParseCLIGlobalFlags parses CLI arguments through the Cobra and pflag command tree.
func ParseCLIGlobalFlags(args []string) []string {
	resetCLIGlobalFlagState()
	if handleCLIRequestedFlagHelp(args) {
		return nil
	}
	root, command, err := parseCLIGlobalFlagCommand(args)
	if err != nil {
		cliFlagParseError = NewExitError(ExitUsage, err)
		return nil
	}
	if err := applyCLIGlobalFlagValues(command); err != nil {
		cliFlagParseError = NewExitError(ExitUsage, err)
		return nil
	}
	if handleCLIEarlyFlagAction(command, root) {
		return nil
	}
	return cliRebuildCommandArguments(command, root)
}

func resetCLIGlobalFlagState() {
	updateConsentProvided = false
	versionFlagRequested = false
	cliFlagParseError = nil
	cliEarlyActionComplete = false
}

func handleCLIRequestedFlagHelp(args []string) bool {
	flagName, ok := cliRequestedCommandFlagHelp(args)
	if !ok {
		return false
	}
	if flagName == "shell" {
		printShellCommandHelp()
	} else {
		printCLIUpdateHelp()
	}
	cliEarlyActionComplete = true
	return true
}

func parseCLIGlobalFlagCommand(args []string) (*cobra.Command, *cobra.Command, error) {
	args = cliNormalizeOptionalUpdateValue(args)
	root := newCLICommandTree(nil)
	command, commandArgs, err := root.Find(args)
	if err != nil {
		return root, nil, err
	}
	command.Flags().SetOutput(io.Discard)
	if err := command.ParseFlags(commandArgs); err != nil {
		return root, nil, err
	}
	return root, command, nil
}

func applyCLIGlobalFlagValues(command *cobra.Command) error {
	versionFlagRequested = cliCommandBoolFlag(command, "version")
	debugModeEnabled = cliCommandBoolFlag(command, "debug")
	debugFlagProvided = cliCommandFlagChanged(command, "debug")
	serverAddressFlag = cliCommandStringFlag(command, "server")
	apiTokenFlag = cliCommandStringFlag(command, "token")
	tokenFilePath = cliCommandStringFlag(command, "token-file")
	outputFormatFlag = ""
	if cliCommandFlagChanged(command, "format") {
		if err := setCLIOutputFormat(cliCommandStringFlag(command, "format")); err != nil {
			return err
		}
	}
	if cliCommandFlagChanged(command, "config") {
		cliConfigFilePath = paths.ResolveConfigFilePath(cliCommandStringFlag(command, "config"))
	}
	if cliCommandFlagChanged(command, "color") {
		if err := setCLIColorValue(cliCommandStringFlag(command, "color")); err != nil {
			return err
		}
	}
	cliLanguageFlag = cliCommandStringFlag(command, "lang")
	return nil
}

func handleCLIEarlyFlagAction(command, root *cobra.Command) bool {
	if cliCommandBoolFlag(command, "help") || command.Name() == "help" {
		printCLICommandHelp(cliCommandHelpTarget(command))
		cliEarlyActionComplete = true
		return true
	}
	if versionFlagRequested {
		return true
	}
	if cliCommandFlagChanged(command, "shell") {
		shellArgs := append([]string{cliCommandStringFlag(command, "shell")}, command.Flags().Args()...)
		if err := RunShellCommand(shellArgs); err != nil {
			cliFlagParseError = err
		}
		cliEarlyActionComplete = true
		return true
	}
	return handleCLIUpdateFlagAction(command, root)
}

func handleCLIUpdateFlagAction(command, root *cobra.Command) bool {
	if !cliCommandFlagChanged(command, "update") {
		return false
	}
	updateCommand := cliCommandStringFlag(command, "update")
	if updateCommand == "yes" && cliCommandHasWork(command, root) {
		updateConsentProvided = true
		return false
	}
	if err := RunCLIUpdateCommand([]string{updateCommand}); err != nil {
		cliFlagParseError = err
	}
	cliEarlyActionComplete = true
	return true
}

func cliNormalizeOptionalUpdateValue(args []string) []string {
	normalized := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--" {
			normalized = append(normalized, args[index:]...)
			break
		}
		if argument == "--update" && index+1 < len(args) && args[index+1] != "--" && !strings.HasPrefix(args[index+1], "-") {
			normalized = append(normalized, "--update="+args[index+1])
			index++
			continue
		}
		normalized = append(normalized, argument)
	}
	return normalized
}

func cliRequestedCommandFlagHelp(args []string) (string, bool) {
	for index := 0; index+1 < len(args); index++ {
		next := args[index+1]
		if next != "--help" && next != "-h" && next != "help" {
			continue
		}
		if args[index] == "--shell" || strings.HasPrefix(args[index], "--shell=") {
			return "shell", true
		}
		if args[index] == "--update" || strings.HasPrefix(args[index], "--update=") {
			return "update", true
		}
	}
	return "", false
}

func cliCommandBoolFlag(command *cobra.Command, name string) bool {
	value, err := command.Flags().GetBool(name)
	return err == nil && value
}

func cliCommandStringFlag(command *cobra.Command, name string) string {
	value, err := command.Flags().GetString(name)
	if err != nil {
		return ""
	}
	return value
}

func cliCommandFlagChanged(command *cobra.Command, name string) bool {
	flag := command.Flags().Lookup(name)
	return flag != nil && flag.Changed
}

func cliCommandHasWork(command, root *cobra.Command) bool {
	return command != root || len(command.Flags().Args()) > 0
}

func cliCommandHelpTarget(command *cobra.Command) string {
	if command.Name() == "help" {
		if args := command.Flags().Args(); len(args) > 0 {
			return args[0]
		}
		if parent := command.Parent(); parent != nil && parent != command.Root() {
			return parent.Name()
		}
		return "root"
	}
	return command.Name()
}

func cliRebuildCommandArguments(command, root *cobra.Command) []string {
	var rebuilt []string
	if command != root {
		rebuilt = append(rebuilt, command.Name())
	}
	positionals := command.Flags().Args()
	dashIndex := command.Flags().ArgsLenAtDash()
	if dashIndex < 0 || dashIndex > len(positionals) {
		dashIndex = len(positionals)
	}
	rebuilt = append(rebuilt, positionals[:dashIndex]...)
	for _, definition := range cliCommandFlagDefinitions(command.Name()) {
		name := strings.TrimLeft(definition.name, "-")
		if cliGlobalFlagName(name) || !cliCommandFlagChanged(command, name) {
			continue
		}
		flag := command.Flags().Lookup(name)
		if flag != nil {
			if flag.Value.Type() == "bool" && flag.Value.String() == "true" {
				rebuilt = append(rebuilt, "--"+name)
			} else {
				rebuilt = append(rebuilt, "--"+name+"="+flag.Value.String())
			}
		}
	}
	if command.Flags().ArgsLenAtDash() >= 0 {
		rebuilt = append(rebuilt, "--")
		rebuilt = append(rebuilt, positionals[dashIndex:]...)
	} else {
		rebuilt = append(rebuilt, positionals[dashIndex:]...)
	}
	return rebuilt
}

func cliCommandFlagDefinitions(name string) []cliCompletionFlagDefinition {
	for _, definition := range cliCompletionCommands {
		if definition.name == name {
			return definition.flags
		}
	}
	return nil
}

func cliGlobalFlagName(name string) bool {
	for _, definition := range cliCompletionGlobalFlags {
		if strings.TrimLeft(definition.name, "-") == name {
			return true
		}
	}
	return false
}

func setCLIOutputFormat(value string) error {
	if !isSupportedCLIOutputFormat(value) {
		return fmt.Errorf("%s", translateCLIMessage("error.output.format", "format", value))
	}
	outputFormatFlag = value
	return nil
}

func setCLIColorValue(value string) error {
	if strings.EqualFold(strings.TrimSpace(value), "auto") {
		colorFlag = "auto"
		return nil
	}
	parsedColor, err := config.ParseBool(value, false)
	if err != nil {
		return fmt.Errorf("%s", translateCLIMessage("error.output.color"))
	}
	colorFlag = "off"
	if parsedColor {
		colorFlag = "on"
	}
	compatibilityValue := strings.ToLower(strings.TrimSpace(value))
	if compatibilityValue == "yes" || compatibilityValue == "no" {
		colorFlag = compatibilityValue
	}
	return nil
}

// LoadCLIConfigFromFile loads CLI configuration from file
// Per AI.md PART 1: Function names MUST reveal intent - "loadConfig" is ambiguous
func LoadCLIConfigFromFile() error {
	cliConfig = defaultCLIConfig()
	cliConfigHasSavedServerAddress = false
	cliConfigFilePath = getCLIConfigFilePath()
	if err := loadOrCreateCLIConfig(cliConfigFilePath); err != nil {
		return err
	}
	if err := EnsureCLIConfigFilePermissions(cliConfigFilePath); err != nil {
		return NewExitError(ExitConfig, err)
	}
	if err := removeUnknownCLIConfigKeys(cliConfigFilePath); err != nil {
		return NewExitError(ExitConfig, err)
	}
	if err := ensureClientSpecVersionFile(cliConfigFilePath); err != nil {
		return err
	}
	if err := validateCLIConfigDisplayMode(); err != nil {
		return err
	}
	if err := validateCLIConfigResponseCache(); err != nil {
		return err
	}
	loadConfiguredCLIToken()
	if err := loadDefaultCLITokenFile(); err != nil {
		return err
	}
	if err := applyCLIEnvironmentOverrides(); err != nil {
		return err
	}
	applyCLITokenFileFlag()
	if err := applyCLIFlagsToConfig(); err != nil {
		return err
	}
	return applyCLIOutputModes()
}

func removeUnknownCLIConfigKeys(configFilePath string) error {
	original, err := os.ReadFile(configFilePath)
	if err != nil {
		return err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(original, &document); err != nil || len(document.Content) == 0 {
		return nil
	}
	if !removeUnknownCLIYAMLKeys(document.Content[0], reflect.TypeOf(CLIConfig{})) {
		return nil
	}
	encoded, err := yaml.Marshal(&document)
	if err != nil {
		return nil
	}
	writePath := configFilePath
	if info, err := os.Lstat(configFilePath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		writePath, err = filepath.EvalSymlinks(configFilePath)
		if err != nil {
			return nil
		}
	}
	if err := writeCLIConfigBytes(writePath+".bak", original); err != nil {
		return nil
	}
	_ = writeCLIConfigBytes(writePath, encoded)
	return nil
}

func removeUnknownCLIYAMLKeys(node *yaml.Node, valueType reflect.Type) bool {
	for valueType.Kind() == reflect.Pointer {
		valueType = valueType.Elem()
	}
	if node == nil {
		return false
	}
	if valueType.Kind() == reflect.Map {
		changed := false
		for index := 1; index < len(node.Content); index += 2 {
			changed = removeUnknownCLIYAMLKeys(node.Content[index], valueType.Elem()) || changed
		}
		return changed
	}
	if node.Kind == yaml.SequenceNode {
		changed := false
		if valueType.Kind() == reflect.Slice || valueType.Kind() == reflect.Array {
			for _, child := range node.Content {
				changed = removeUnknownCLIYAMLKeys(child, valueType.Elem()) || changed
			}
		}
		return changed
	}
	if node.Kind != yaml.MappingNode || valueType.Kind() != reflect.Struct {
		return false
	}
	changed := false
	for index := 0; index+1 < len(node.Content); {
		keyNode, child := node.Content[index], node.Content[index+1]
		fieldType, known := cliYAMLFieldType(valueType, keyNode.Value)
		if !known {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			changed = true
			continue
		}
		changed = removeUnknownCLIYAMLKeys(child, fieldType) || changed
		index += 2
	}
	return changed
}

func cliYAMLFieldType(valueType reflect.Type, key string) (reflect.Type, bool) {
	if valueType == reflect.TypeOf(CLIServerConfig{}) {
		for fieldName, fieldType := range map[string]reflect.Type{
			"url": reflect.TypeOf(""), "api_version": reflect.TypeOf(""),
			"timeout": reflect.TypeOf(0), "retry": reflect.TypeOf(0), "retry_delay": reflect.TypeOf(0),
		} {
			if key == fieldName {
				return fieldType, true
			}
		}
		return nil, false
	}
	for index := 0; index < valueType.NumField(); index++ {
		field := valueType.Field(index)
		name := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		if name == key {
			return field.Type, true
		}
	}
	return nil, false
}

func writeCLIConfigBytes(path string, data []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}

func defaultCLIConfig() *CLIConfig {
	defaults := &CLIConfig{App: CLIAppConfig{SpecVersion: config.SpecVersionToRecord(time.Now())}}
	defaults.Defaults.Lang = "auto"
	defaults.Display.Mode = "auto"
	defaults.Server.APIVersion = "v1"
	defaults.Server.Timeout = 30
	defaults.Server.Retry = 3
	defaults.Server.RetryDelay = 1
	defaults.Output.Format = "table"
	defaults.Terminal.Color = "auto"
	defaults.Terminal.Emoji = ""
	defaults.Terminal.Pager = "auto"
	defaults.Logging.Level = "warn"
	defaults.Logging.Rotate = "weekly,50MB"
	defaults.Logging.Retention = "none"
	defaults.Cache.ResponseExpiry = "5m"
	defaults.Cache.MaxSize = "100MB"
	defaults.TUI.Enabled = true
	defaults.TUI.Theme = "dark"
	defaults.TUI.Mouse = true
	defaults.TUI.Unicode = true
	return defaults
}

func loadOrCreateCLIConfig(configFilePath string) error {
	data, err := os.ReadFile(configFilePath)
	if err == nil {
		if err := config.UnmarshalConfigYAML(data, cliConfig); err != nil {
			return NewExitError(ExitConfig, fmt.Errorf("%s: %w", translateCLIMessage("error.config.invalid", "path", configFilePath), err))
		}
	} else if os.IsNotExist(err) {
		if !isCLIConfigPathWritable(configFilePath) {
			return NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.config.outside", "path", paths.ConfigDir())))
		}
		if err := writeCLIConfigFile(*cliConfig, configFilePath); err != nil {
			return err
		}
	} else {
		return NewExitError(ExitIO, fmt.Errorf("%s: %w", translateCLIMessage("error.config.read", "path", configFilePath), err))
	}
	return nil
}

func validateCLIConfigDisplayMode() error {
	if cliConfig.Display.Mode != "" && cliConfig.Display.Mode != "auto" && cliConfig.Display.Mode != "gui" && cliConfig.Display.Mode != "tui" {
		return NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.display.invalid", "mode", cliConfig.Display.Mode)))
	}
	return nil
}

func validateCLIConfigResponseCache() error {
	if _, err := cliResponseCacheDuration(cliConfig.Cache.ResponseExpiry); err != nil {
		return NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.cache.ttl")))
	}
	if !cliResponseCacheEnabled() {
		return nil
	}
	if _, err := config.ParseSizeBytes(cliConfig.Cache.MaxSize); err != nil {
		return NewExitError(ExitConfig, fmt.Errorf("%s: %w", translateCLIMessage("error.cache.max_size"), err))
	}
	return nil
}

func loadConfiguredCLIToken() {
	configAuthToken := strings.TrimSpace(cliConfig.Auth.Token)
	configuredTokenOnDisk = configAuthToken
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
		}
	}
	cliConfigHasSavedServerAddress = cliConfig.Server.Address != ""
	configuredServerAddressOnDisk = strings.TrimSpace(cliConfig.Server.Address)
	cliServerAddressResolved = false
	debugModeEnabled = cliConfig.Debug
}

func loadDefaultCLITokenFile() error {
	if cliConfig.Server.Token != "" {
		return nil
	}
	defaultTokenFilePath := paths.TokenFile()
	if err := EnsureCLIDefaultTokenFilePermissions(defaultTokenFilePath); err != nil {
		return err
	}
	if token, err := readCLIAuthTokenFile(defaultTokenFilePath); err == nil {
		cliConfig.Server.Token = token
	}
	return nil
}

func applyCLITokenFileFlag() {
	if tokenFilePath == "" {
		return
	}
	if token, err := readCLIAuthTokenFile(tokenFilePath); err == nil {
		cliConfig.Server.Token = token
	}
}

func applyCLIFlagsToConfig() error {
	if serverAddressFlag != "" {
		if err := validateCLIServerURL(serverAddressFlag); err != nil {
			return NewExitError(ExitUsage, fmt.Errorf("%s: %w", translateCLIMessage("error.server.invalid_flag"), err))
		}
		cliConfig.Server.Address = serverAddressFlag
	}
	if apiTokenFlag != "" {
		cliConfig.Server.Token = apiTokenFlag
	}
	if outputFormatFlag != "" {
		cliConfig.Output.Format = outputFormatFlag
	}
	if !isSupportedCLIOutputFormat(cliConfig.Output.Format) {
		return NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.output.format", "format", cliConfig.Output.Format)))
	}
	if colorFlag != "" {
		cliConfig.Terminal.Color = colorFlag
	}
	if debugFlagProvided {
		debugModeEnabled = true
	}
	return nil
}

func applyCLIOutputModes() error {
	colorMode, err := cliOutputColorMode(cliConfig.Terminal.Color)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: %s: output.color: invalid value; using auto\n", getCLIConfigFilePath())
		colorMode = terminal.ColorModeAuto
	}
	terminal.SetColorMode(colorMode)
	emojiMode := terminal.ColorModeAuto
	if emojiValue := strings.TrimSpace(cliConfig.Terminal.Emoji); emojiValue != "" {
		emojisEnabled, err := config.ParseBool(emojiValue, false)
		if err != nil {
			return NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.output.emoji")))
		}
		emojiMode = terminal.ColorModeFromBool(emojisEnabled)
	}
	terminal.SetEmojiMode(emojiMode)
	if colorFlag != "" {
		flagMode, err := cliOutputColorMode(colorFlag)
		if err != nil {
			return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.output.color")))
		}
		terminal.SetColorFlag(flagMode)
	}
	return nil
}

func cliOutputColorMode(value string) (terminal.ColorMode, error) {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, "auto") || value == "" {
		return terminal.ColorModeAuto, nil
	}
	enabled, err := config.ParseBool(value, false)
	if err != nil {
		return terminal.ColorModeAuto, err
	}
	return terminal.ColorModeFromBool(enabled), nil
}

func isSupportedCLIOutputFormat(format string) bool {
	switch format {
	case "table", "json", "plain":
		return true
	default:
		return false
	}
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
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	if !isCLIConfigPathWritable(configFilePath) {
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s", translateCLIMessage("error.config.group_writable", "path", configFilePath))
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o044 != 0 && configFileContainsCredential(configFilePath) {
			log.Print(translateCLIMessage("warning.credentials.readable", "path", configFilePath))
		}
		return nil
	}
	if info.Mode().Perm()&0o077 != 0 {
		fmt.Fprintln(os.Stderr, translateCLIMessage("warning.permissions.config", "path", configFilePath, "mode", info.Mode().Perm()))
		return fmt.Errorf("%s", translateCLIMessage("error.permissions.config", "path", configFilePath))
	}
	if err := paths.EnsurePathOwnership(configFilePath, resolveCLILanguage()); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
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
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		fmt.Fprintln(os.Stderr, translateCLIMessage("warning.permissions.token", "path", tokenFilePath, "mode", info.Mode().Perm()))
		return fmt.Errorf("%s", translateCLIMessage("error.permissions.token", "path", tokenFilePath))
	}
	if err := paths.EnsurePathOwnership(tokenFilePath, resolveCLILanguage()); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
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
		return fmt.Errorf("%s", translateCLIMessage("error.config.readonly", "path", configFilePath))
	}
	var fileCLIConfig CLIConfig
	if data, err := os.ReadFile(configFilePath); err == nil {
		if err := config.UnmarshalConfigYAML(data, &fileCLIConfig); err != nil {
			return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	if strings.TrimSpace(fileCLIConfig.Auth.Token) != "" {
		return nil
	}
	fileCLIConfig.Auth.Token = token
	if err := writeCLIConfigFile(fileCLIConfig, configFilePath); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	if cliConfig != nil {
		cliConfig.Auth.Token = token
		cliConfig.Server.Token = token
	}
	ownerTokenNoticeMu.Lock()
	if !ownerTokenNoticeShown {
		_, _ = fmt.Fprintln(os.Stderr, translateCLIMessage("output.owner_token_saved", "path", configFilePath))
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

// getCLIServerAddressFromEnv returns the documented server URL environment variable.
func getCLIServerAddressFromEnv() string {
	return os.Getenv("VIDVEIL_SERVER_URL")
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
		return 0, NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.timeout.invalid", "value", timeoutEnvValue)))
	}

	return timeoutSeconds, nil
}

// applyCLIEnvironmentOverrides applies env vars after config load but before flags.
func applyCLIEnvironmentOverrides() error {
	if envServerAddress := getCLIServerAddressFromEnv(); envServerAddress != "" {
		if err := validateCLIServerURL(envServerAddress); err != nil {
			return NewExitError(ExitConfig, fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err))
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
		if _, err := cliOutputColorMode(envOutputColor); err != nil {
			fmt.Fprintln(os.Stderr, "Warning: VIDVEIL_OUTPUT_COLOR: output.color: invalid value; ignoring this override")
		} else {
			color, _ := normalizeCLIOutputColor(envOutputColor)
			cliConfig.Terminal.Color = color
		}
	}
	if envOutputEmoji := strings.TrimSpace(os.Getenv("VIDVEIL_OUTPUT_EMOJI")); envOutputEmoji != "" {
		emoji, err := normalizeCLIOutputEmoji(envOutputEmoji)
		if err != nil {
			return NewExitError(ExitConfig, fmt.Errorf("%s: %w", translateCLIMessage("error.output.emoji"), err))
		}
		cliConfig.Terminal.Emoji = emoji
	}

	timeoutSeconds, err := getCLITimeoutSecondsFromEnv()
	if err != nil {
		return err
	}
	if timeoutSeconds > 0 {
		cliConfig.Server.Timeout = timeoutSeconds
	}

	if debugEnvValue := os.Getenv("VIDVEIL_DEBUG"); debugEnvValue != "" {
		debugModeEnabled = config.ParseBoolOrDefault("VIDVEIL_DEBUG", debugEnvValue, debugModeEnabled)
	}

	return nil
}

// validateCLIServerURL verifies that a server URL is absolute and uses http or https.
func validateCLIServerURL(serverURL string) error {
	if serverURL == "" {
		return NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.server.url_required")))
	}

	parsedServerURL, err := url.ParseRequestURI(serverURL)
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	if parsedServerURL.Scheme != "http" && parsedServerURL.Scheme != "https" {
		return fmt.Errorf("%s", translateCLIMessage("error.server.url_scheme"))
	}
	if parsedServerURL.Host == "" || parsedServerURL.User != nil {
		return fmt.Errorf("%s", translateCLIMessage("error.server.url_host"))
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
		return NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.config.unavailable")))
	}
	candidates, err := cliServerAddressCandidates()
	if err != nil {
		return NewExitError(ExitConfig, err)
	}
	tried := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		tried = append(tried, candidate.address)
		if err := verifyCLIServerAddress(candidate.address); err != nil {
			if candidate.explicit {
				return NewExitError(ExitConfig, fmt.Errorf("%s: %w", translateCLIMessage("error.server.discovery_failed", "source", candidate.source, "address", candidate.address), err))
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
		triedMessage = " (" + strings.Join(tried, ", ") + ")"
	}
	return NewExitError(ExitConfig, fmt.Errorf("%s", translateCLIMessage("error.server.discovery_none", "tried", triedMessage)))
}

func cliServerAddressCandidates() ([]cliServerCandidate, error) {
	candidates := make([]cliServerCandidate, 0, 5)
	if serverAddressFlag != "" {
		candidates = append(candidates, cliServerCandidate{source: "--server", address: serverAddressFlag, explicit: true, saveFlag: true})
	}
	if address := strings.TrimSpace(os.Getenv("VIDVEIL_SERVER_URL")); address != "" {
		candidates = append(candidates, cliServerCandidate{source: "VIDVEIL_SERVER_URL", address: address, explicit: true})
	} else if address, set, err := domainEnvironmentServerAddress(); err != nil {
		return nil, err
	} else if set {
		candidates = append(candidates, cliServerCandidate{source: "DOMAIN", address: address, explicit: true})
	}
	if configuredServerAddressOnDisk != "" {
		candidates = append(candidates, cliServerCandidate{source: "server.url", address: configuredServerAddressOnDisk})
	}
	if address := officialSiteServerDefault(); address != "" {
		candidates = append(candidates, cliServerCandidate{source: "OfficialSite", address: address})
	}
	return candidates, nil
}
func domainEnvironmentServerAddress() (string, bool, error) {
	domain := strings.TrimSpace(os.Getenv("DOMAIN"))
	if domain == "" {
		return "", false, nil
	}
	if strings.Contains(domain, "://") {
		if err := validateCLIServerURL(domain); err != nil {
			return "", false, fmt.Errorf("%s: %w", translateCLIMessage("error.server.domain_invalid"), err)
		}
		return domain, true, nil
	}
	if strings.ContainsAny(domain, "/?#@") {
		return "", false, fmt.Errorf("%s", translateCLIMessage("error.server.domain_invalid"))
	}
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port != "" {
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 1 || portNumber > 65535 {
			return "", false, fmt.Errorf("%s", translateCLIMessage("error.server.port_invalid"))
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
			return "", false, fmt.Errorf("%s", translateCLIMessage("error.server.host_invalid"))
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
		return "", false, fmt.Errorf("%s: %w", translateCLIMessage("error.server.domain_invalid"), err)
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
	if cliConfig != nil {
		serverClient.SetRetryPolicy(cliConfig.Server.Retry, time.Duration(cliConfig.Server.RetryDelay)*time.Second)
	}
	discovery, err := serverClient.Autodiscover()
	if err != nil {
		return err
	}
	if discovery == nil || !discovery.Ok || !strings.EqualFold(discovery.Name, ProjectName) {
		return fmt.Errorf("%s", translateCLIMessage("error.server.wrong_project", "project", ProjectName))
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
			return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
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
		return fmt.Errorf("%s", translateCLIMessage("error.config.readonly", "path", configFilePath))
	}
	if err := prepareCLIConfigDirectory(configFilePath); err != nil {
		return err
	}
	applyCLIConfigWriteDefaults(&fileCLIConfig)
	data, err := yaml.Marshal(fileCLIConfig)
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	content := "# " + i18n.Translate(resolveCLILanguage(), "cli.config.comment_title") + "\n# " + i18n.Translate(resolveCLILanguage(), "cli.config.comment_edit") + "\n\n" + string(data)
	if err := os.WriteFile(configFilePath, []byte(content), 0600); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	return nil
}

func prepareCLIConfigDirectory(configFilePath string) error {
	configDirPath := filepath.Dir(configFilePath)
	if err := os.MkdirAll(configDirPath, 0700); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	if err := os.Chmod(configDirPath, 0700); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	if err := paths.EnsurePathOwnership(configDirPath, resolveCLILanguage()); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	return nil
}

func applyCLIConfigWriteDefaults(fileCLIConfig *CLIConfig) {
	if fileCLIConfig.Server.APIVersion == "" {
		fileCLIConfig.Server.APIVersion = "v1"
	}
	if fileCLIConfig.Defaults.Lang == "" {
		fileCLIConfig.Defaults.Lang = "auto"
	}
	if fileCLIConfig.Server.Retry == 0 {
		fileCLIConfig.Server.Retry = 3
	}
	if fileCLIConfig.Server.RetryDelay == 0 {
		fileCLIConfig.Server.RetryDelay = 1
	}
	if fileCLIConfig.Terminal.Pager == "" {
		fileCLIConfig.Terminal.Pager = "auto"
	}
	if fileCLIConfig.Logging.Level == "" {
		fileCLIConfig.Logging.Level = "warn"
	}
	if fileCLIConfig.Logging.Rotate == "" {
		fileCLIConfig.Logging.Rotate = "weekly,50MB"
	}
	if fileCLIConfig.Logging.Retention == "" {
		fileCLIConfig.Logging.Retention = "none"
	}
	if fileCLIConfig.Cache.ResponseExpiry == "" {
		fileCLIConfig.Cache.ResponseExpiry = "5m"
	}
	if fileCLIConfig.Cache.MaxSize == "" {
		fileCLIConfig.Cache.MaxSize = "100MB"
	}
	fileCLIConfig.Server.Token = ""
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
	apiClient.SetRetryPolicy(cliConfig.Server.Retry, time.Duration(cliConfig.Server.RetryDelay)*time.Second)
	if cliResponseCacheEnabled() {
		cacheTTL, _ := cliResponseCacheDuration(cliConfig.Cache.ResponseExpiry)
		cacheSize, _ := config.ParseSizeBytes(cliConfig.Cache.MaxSize)
		apiClient.SetResponseCache(paths.CacheDir(), cacheTTL, int64(cacheSize))
	}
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
		if matched, ok := supportedCLILanguage(language); ok {
			return matched
		}
		return i18n.DefaultLocale
	}
	if cliConfig != nil && cliConfig.Defaults.Lang != "" && cliConfig.Defaults.Lang != "auto" {
		if matched, ok := supportedCLILanguage(cliConfig.Defaults.Lang); ok {
			return matched
		}
	}
	if matched, ok := environmentCLILanguage(); ok {
		return matched
	}
	return i18n.DefaultLocale
}

func environmentCLILanguage() (string, bool) {
	for _, variable := range []string{"LC_ALL", "LANG"} {
		value := strings.TrimSpace(os.Getenv(variable))
		if value == "" {
			continue
		}
		if matched, ok := supportedCLILanguage(value); ok {
			return matched, true
		}
	}
	return "", false
}

func supportedCLILanguage(value string) (string, bool) {
	value = strings.TrimSpace(strings.SplitN(value, ".", 2)[0])
	value = strings.ReplaceAll(value, "_", "-")
	if i18n.GlobalTranslator().HasLocale(value) {
		return value, true
	}
	if prefix, _, found := strings.Cut(value, "-"); found && i18n.GlobalTranslator().HasLocale(prefix) {
		return prefix, true
	}
	return "", false
}

func translateCLIMessage(key string, values ...interface{}) string {
	return i18n.TranslateFormat(resolveCLILanguage(), "cli."+key, values...)
}

// CLIErrorPrefix returns the localized label used for command failures.
func CLIErrorPrefix() string {
	return translateCLIMessage("error.prefix")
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
	serverClient.SetRetryPolicy(cliConfig.Server.Retry, time.Duration(cliConfig.Server.RetryDelay)*time.Second)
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

// printConnectionWarning prints a warning if server is unreachable
// Per AI.md PART 1: Function names MUST reveal intent
// Per AI.md PART 8: Respects NO_COLOR
func printConnectionWarning(err error) {
	fmt.Fprintf(os.Stderr, "%s %s\n", terminal.WarningIcon(), translateCLIMessage("output.connection_unavailable", "url", cliConfig.Server.Address))
	if err != nil && debugModeEnabled {
		fmt.Fprintf(os.Stderr, "  %s\n", translateCLIMessage("output.connection_error", "error", err))
	}
}

// printCLIHelpMessage prints CLI help message
// Per AI.md PART 1: Function names MUST reveal intent - "printHelp" is ambiguous
func printCLIHelpMessage() {
	serverHelp := ""
	if serverDefault := GetCLIHelpServerDefault(); serverDefault != "" {
		serverHelp = translateCLIMessage("help.server_default", "url", serverDefault)
	}
	fmt.Println(translateCLIMessage("help.root", "binary", BinaryName, "version", Version, "server_default", serverHelp))
	fmt.Print("\nExit Codes (0 success, 1 error, 2 usage; the codes above 2 this binary can return):\n" +
		"65  invalid input data              66  input not found\n" +
		"69  server unreachable              74  I/O error\n" +
		"75  temporary failure, retry        77  permission denied or invalid token\n" +
		"78  configuration cannot be used\n")
}

func printCLICommandHelp(name string) {
	switch name {
	case "", "root", "vidveil-cli":
		printCLIHelpMessage()
	case "search":
		printSearchCommandHelp()
	case "engines":
		PrintEnginesCommandHelp()
	case "bangs":
		PrintBangsCommandHelp()
	case "probe":
		printProbeCommandHelp()
	case "health":
		fmt.Println(translateCLIMessage("output.health_help") + "\n\nUsage:\n  " + BinaryName + " health")
	case "favorites":
		printFavoritesHelp()
	case "api":
		printAPICommandHelp()
	case "login":
		printLoginCommandHelp()
	default:
		printCLIHelpMessage()
	}
}

func GetCLIHelpServerDefault() string {
	return officialSiteServerDefault()
}

func cliTUITitle() string {
	name := BinaryName
	if name == "" {
		name = filepath.Base(os.Args[0])
	}
	if Version == "" {
		return name
	}
	return name + " · " + Version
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
	fmt.Println(translateCLIMessage("output.version.built", "date", BuildDate))
	fmt.Println(translateCLIMessage("output.version.go", "version", runtime.Version()))
	fmt.Println(translateCLIMessage("output.version.platform", "platform", runtime.GOOS+"/"+runtime.GOARCH))
}
