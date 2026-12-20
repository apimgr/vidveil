// SPDX-License-Identifier: MIT
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	pathsecurity "github.com/apimgr/vidveil/src/paths"
)

type runtimeFlags struct {
	configDir   *string
	dataDir     *string
	cacheDir    *string
	logDir      *string
	backupDir   *string
	pidFile     *string
	address     *string
	port        *string
	baseURL     *string
	mode        *string
	color       *string
	language    *string
	debug       bool
	debugValue  *runtimeBoolFlag
	daemon      bool
	showVersion *bool
	showHelp    *bool
	parsed      map[string]bool
	flagAddress string
	flagPort    string
	flagMode    string
	command     []string
	args        []string
}

func parseRuntimeFlags(args []string) (runtimeFlags, error) {
	fs := flag.NewFlagSet("vidveil", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	flags := runtimeFlags{
		configDir: fs.String("config", "", "Configuration directory"),
		dataDir:   fs.String("data", "", "Data directory"),
		cacheDir:  fs.String("cache", "", "Cache directory"),
		logDir:    fs.String("log", "", "Log directory"),
		backupDir: fs.String("backup", "", "Backup directory"),
		pidFile:   fs.String("pid", "", "PID file path"),
		address:   fs.String("address", "", "Listen address"),
		port:      fs.String("port", "", "Listen port"),
		baseURL:   fs.String("baseurl", "", "URL path prefix"),
		mode:      fs.String("mode", "", "Application mode"),
		color:     fs.String("color", "", "Color output: auto, on, off"),
		language:  fs.String("lang", "", "Output language"),
		args:      append([]string(nil), args...),
	}
	flags.debugValue = &runtimeBoolFlag{name: "--debug", value: &flags.debug}
	fs.Var(flags.debugValue, "debug", "Enable debug logging")
	fs.Var(&runtimeBoolFlag{name: "--daemon", value: &flags.daemon}, "daemon", "Run as background daemon")
	flags.showVersion = fs.Bool("version", false, "Show version and exit")
	flags.showHelp = new(bool)
	helpFlag := &runtimeHelpFlag{show: flags.showHelp, command: &flags.command}
	fs.Var(helpFlag, "help", "Show help and exit")
	fs.BoolVar(flags.showVersion, "v", false, "Show version and exit (alias)")
	fs.Var(helpFlag, "h", "Show help and exit (alias)")
	for _, name := range []string{"status", "shell", "service", "update", "maintenance"} {
		fs.Var(&runtimeCommandFlag{command: &flags.command, name: name}, name, "Runtime command")
	}
	for _, name := range []string{"install", "uninstall", "disable"} {
		fs.Var(&runtimeCommandSubflag{command: &flags.command, name: name}, name, "Service command")
	}
	if err := fs.Parse(args); err != nil && !errors.Is(err, flag.ErrHelp) {
		return runtimeFlags{}, FlagError{Err: err}
	}
	flags.command = append(flags.command, fs.Args()...)
	flags.parsed = make(map[string]bool)
	fs.Visit(func(parsed *flag.Flag) { flags.parsed[parsed.Name] = true })
	if !flags.debugValue.wasSet {
		delete(flags.parsed, "debug")
	}
	flags.flagAddress = *flags.address
	flags.flagPort = *flags.port
	flags.flagMode = *flags.mode
	return flags, nil
}

type runtimeCommandFlag struct {
	command *[]string
	name    string
}

func (f *runtimeCommandFlag) String() string {
	return "false"
}

func (f *runtimeCommandFlag) Set(value string) error {
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return err
	}
	if !enabled {
		return errors.New("runtime command flags do not accept false")
	}
	if len(*f.command) != 0 {
		return errors.New("only one runtime command may be specified")
	}
	*f.command = []string{"--" + f.name}
	return nil
}

func (f *runtimeCommandFlag) IsBoolFlag() bool {
	return true
}

type runtimeCommandSubflag struct {
	command *[]string
	name    string
}

func (f *runtimeCommandSubflag) String() string { return "false" }

func (f *runtimeCommandSubflag) Set(value string) error {
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return err
	}
	if !enabled {
		return fmt.Errorf("service command flag --%s does not accept false", f.name)
	}
	if len(*f.command) == 0 || (*f.command)[0] != "--service" {
		return fmt.Errorf("--%s requires --service", f.name)
	}
	*f.command = append(*f.command, "--"+f.name)
	return nil
}

func (f *runtimeCommandSubflag) IsBoolFlag() bool { return true }

type runtimeHelpFlag struct {
	show    *bool
	command *[]string
}

func (f *runtimeHelpFlag) String() string { return "false" }

func (f *runtimeHelpFlag) Set(value string) error {
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return err
	}
	if enabled {
		if len(*f.command) == 0 {
			*f.show = true
		} else {
			*f.command = append(*f.command, "--help")
		}
	}
	return nil
}

func (f *runtimeHelpFlag) IsBoolFlag() bool { return true }

func ParseRuntime(args []string) (ServerConfig, error) {
	flags, err := parseRuntimeFlags(args)
	if err != nil {
		return ServerConfig{}, err
	}
	applyRuntimeEnvironment(&flags)
	if err := validateRuntimeOverrides(&flags); err != nil {
		return ServerConfig{}, err
	}
	addressSource, portSource, modeSource := runtimeOverrideSources(flags)
	if err := validateRuntimePaths(&flags); err != nil {
		return ServerConfig{}, err
	}
	setRuntimeDirectoryEnvironment(flags)
	return buildRuntimeConfig(flags, addressSource, portSource, modeSource), nil
}

func applyRuntimeEnvironment(flags *runtimeFlags) {
	for _, value := range []struct {
		target *string
		name   string
	}{
		{flags.configDir, "CONFIG_DIR"}, {flags.dataDir, "DATA_DIR"}, {flags.cacheDir, "CACHE_DIR"},
		{flags.logDir, "LOG_DIR"}, {flags.backupDir, "BACKUP_DIR"}, {flags.pidFile, "PID_FILE"},
		{flags.address, "LISTEN"}, {flags.port, "PORT"}, {flags.mode, "MODE"},
	} {
		if *value.target == "" {
			*value.target = os.Getenv(value.name)
		}
	}
	if *flags.language == "" {
		*flags.language = os.Getenv("LC_ALL")
	}
	if *flags.language == "" {
		*flags.language = os.Getenv("LANG")
	}
}

func validateRuntimeOverrides(flags *runtimeFlags) error {
	if *flags.pidFile != "" {
		safe, err := pathsecurity.SafeDirPath(*flags.pidFile)
		if err != nil {
			return fmt.Errorf("invalid --pid path: %w", err)
		}
		*flags.pidFile = safe
	}
	validateRuntimeAddress(flags)
	validateRuntimePort(flags)
	validateRuntimeMode(flags)
	validateRuntimeColor(flags)
	if !flags.parsed["debug"] {
		flags.debug = ParseBoolOrDefault("DEBUG", os.Getenv("DEBUG"), false)
	}
	return nil
}

func validateRuntimeColor(flags *runtimeFlags) {
	color := strings.TrimSpace(*flags.color)
	if color == "" || strings.EqualFold(color, "auto") {
		return
	}
	if _, err := ParseBool(color, false); err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "Warning: --color: output.color: invalid value; ignoring this override")
	*flags.color = ""
}

func validateRuntimeAddress(flags *runtimeFlags) {
	if flags.parsed["address"] && flags.flagAddress != "" && !validServerAddress(flags.flagAddress) {
		fmt.Fprintln(os.Stderr, "Warning: --address: server.address: invalid IP address; ignoring this override")
		*flags.address = os.Getenv("LISTEN")
		if *flags.address != "" && !validServerAddress(*flags.address) {
			fmt.Fprintln(os.Stderr, "Warning: LISTEN: server.address: invalid IP address; ignoring this override")
			*flags.address = ""
		}
	} else if *flags.address != "" && !validServerAddress(*flags.address) {
		fmt.Fprintln(os.Stderr, "Warning: LISTEN: server.address: invalid IP address; ignoring this override")
		*flags.address = ""
	}
}

func validateRuntimePort(flags *runtimeFlags) {
	if flags.parsed["port"] && flags.flagPort != "" && !validRuntimePort(flags.flagPort) {
		fmt.Fprintln(os.Stderr, "Warning: --port: server.port: invalid value; ignoring this override")
		*flags.port = os.Getenv("PORT")
		if *flags.port != "" && !validRuntimePort(*flags.port) {
			fmt.Fprintln(os.Stderr, "Warning: PORT: server.port: invalid value; ignoring this override")
			*flags.port = ""
		}
	} else if *flags.port != "" && !validRuntimePort(*flags.port) {
		fmt.Fprintln(os.Stderr, "Warning: PORT: server.port: invalid value; ignoring this override")
		*flags.port = ""
	}
}

func validateRuntimeMode(flags *runtimeFlags) {
	if flags.parsed["mode"] && flags.flagMode != "" && !validRuntimeMode(flags.flagMode) {
		fmt.Fprintln(os.Stderr, "Warning: --mode: server.mode: invalid value; ignoring this override")
		*flags.mode = os.Getenv("MODE")
		if *flags.mode != "" && !validRuntimeMode(*flags.mode) {
			fmt.Fprintln(os.Stderr, "Warning: MODE: server.mode: invalid value; ignoring this override")
			*flags.mode = ""
		}
	} else if *flags.mode != "" && !validRuntimeMode(*flags.mode) {
		fmt.Fprintln(os.Stderr, "Warning: MODE: server.mode: invalid value; ignoring this override")
		*flags.mode = ""
	}
}

func runtimeOverrideSources(flags runtimeFlags) (string, string, string) {
	return runtimeAddressSource(flags), runtimePortSource(flags), runtimeModeSource(flags)
}

func runtimeAddressSource(flags runtimeFlags) string {
	if *flags.address == "" {
		return ""
	}
	if flags.parsed["address"] && flags.flagAddress != "" && validServerAddress(flags.flagAddress) {
		return "--address"
	}
	return "LISTEN"
}

func runtimePortSource(flags runtimeFlags) string {
	if *flags.port == "" {
		return ""
	}
	if flags.parsed["port"] && flags.flagPort != "" && validRuntimePort(flags.flagPort) {
		return "--port"
	}
	return "PORT"
}

func runtimeModeSource(flags runtimeFlags) string {
	if *flags.mode == "" {
		return ""
	}
	if flags.parsed["mode"] && flags.flagMode != "" && validRuntimeMode(flags.flagMode) {
		return "--mode"
	}
	return "MODE"
}

func validateRuntimePaths(flags *runtimeFlags) error {
	for _, directory := range []struct {
		name  string
		value *string
	}{
		{"config", flags.configDir}, {"data", flags.dataDir}, {"cache", flags.cacheDir},
		{"log", flags.logDir}, {"backup", flags.backupDir},
	} {
		if *directory.value == "" {
			continue
		}
		safe, err := pathsecurity.SafeDirPath(*directory.value)
		if err != nil {
			return fmt.Errorf("invalid --%s directory: %w", directory.name, err)
		}
		*directory.value = safe
	}
	return nil
}

func setRuntimeDirectoryEnvironment(flags runtimeFlags) {
	setRuntimePathEnv("CONFIG_DIR", *flags.configDir)
	setRuntimePathEnv("DATA_DIR", *flags.dataDir)
	setRuntimePathEnv("CACHE_DIR", *flags.cacheDir)
	setRuntimePathEnv("LOG_DIR", *flags.logDir)
	setRuntimePathEnv("BACKUP_DIR", *flags.backupDir)
	setRuntimePathEnv("LANG", *flags.language)
}

func buildRuntimeConfig(flags runtimeFlags, addressSource, portSource, modeSource string) ServerConfig {
	runtime := RuntimeConfig{
		ConfigDir: *flags.configDir, DataDir: *flags.dataDir, CacheDir: *flags.cacheDir,
		LogDir: *flags.logDir, BackupDir: *flags.backupDir, PIDFile: *flags.pidFile,
		Address: *flags.address, AddressSource: addressSource, Port: *flags.port,
		PortSource: portSource, BaseURL: *flags.baseURL, Mode: *flags.mode,
		ModeSource: modeSource, Color: *flags.color, OutputColor: os.Getenv("VIDVEIL_OUTPUT_COLOR"),
		OutputEmoji: os.Getenv("VIDVEIL_OUTPUT_EMOJI"), Language: *flags.language,
		Debug: flags.debug, DebugSet: flags.parsed["debug"], Daemon: flags.daemon, DaemonSet: flags.parsed["daemon"],
		PIDFileSet: flags.parsed["pid"], Arguments: flags.args, Command: flags.command,
		Help: *flags.showHelp, Version: *flags.showVersion,
	}
	// Configuration files and directories are loaded only after startup path
	// resolution and the privileged staged-update check in app.run.
	cfg := *DefaultAppConfig()
	cfg.Runtime = runtime
	return cfg
}

type runtimeBoolFlag struct {
	name   string
	value  *bool
	wasSet bool
}

func (value *runtimeBoolFlag) String() string {
	return strconv.FormatBool(*value.value)
}

func (value *runtimeBoolFlag) Set(raw string) error {
	parsed, err := ParseBool(raw, false)
	if err != nil {
		if shouldWarnInvalidBool(value.name, raw) {
			fmt.Fprintf(os.Stderr, "Warning: %s: invalid boolean; ignoring this override\n", value.name)
		}
		return nil
	}
	*value.value = parsed
	value.wasSet = true
	return nil
}

func (*runtimeBoolFlag) IsBoolFlag() bool { return true }

func Load(args []string) (ServerConfig, error) {
	cfg, err := ParseRuntime(args)
	if err != nil {
		return ServerConfig{}, err
	}
	if cfg.Runtime.Help || cfg.Runtime.Version || runtimeCommandSkipsConfig(cfg.Runtime.Command) {
		return cfg, nil
	}
	appConfig, configPath, err := LoadAppConfig(cfg.Runtime.ConfigDir, cfg.Runtime.DataDir, cfg.Runtime)
	if err != nil {
		return ServerConfig{}, err
	}
	cfg.Runtime.ConfigDir = appConfig.Runtime.ConfigDir
	cfg.Runtime.DataDir = appConfig.Runtime.DataDir
	cfg.Runtime.CacheDir = appConfig.Runtime.CacheDir
	cfg.Runtime.LogDir = appConfig.Runtime.LogDir
	cfg.Runtime.BackupDir = appConfig.Runtime.BackupDir
	pathsecurity.SetRuntimeDirectoryDefaults(cfg.Runtime.DataDir, cfg.Runtime.CacheDir, cfg.Runtime.LogDir, cfg.Runtime.BackupDir)
	appConfig.Runtime = cfg.Runtime
	appConfig.Runtime.ConfigPath = configPath
	if appConfig.Runtime.Address == "" {
		appConfig.Runtime.Address = appConfig.Server.Address
	}
	if appConfig.Runtime.Port == "" {
		appConfig.Runtime.Port = appConfig.Server.Port
	}
	if appConfig.Runtime.Mode == "" {
		appConfig.Runtime.Mode = appConfig.Server.Mode
	}
	_, _, appConfig.Runtime.PeekDaemonize = PeekServerStartupConfig(configPath)
	return *appConfig, nil
}

// FlagError distinguishes command-line usage errors from configuration and
// runtime failures so the server can return the required usage exit code.
type FlagError struct {
	Err error
}

func (err FlagError) Error() string { return fmt.Sprintf("%v", err.Err) }

func (err FlagError) Unwrap() error { return err.Err }

func validRuntimePort(value string) bool {
	parts := strings.Split(value, ",")
	if len(parts) < 1 || len(parts) > 2 {
		return false
	}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return false
		}
		port, err := strconv.Atoi(part)
		if err != nil || port < 1 || port > 65535 {
			return false
		}
	}
	return true
}

func validRuntimeMode(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "prod", "production", "dev", "devel", "development", "debug":
		return true
	default:
		return false
	}
}

func runtimeCommandSkipsConfig(command []string) bool {
	if len(command) == 0 {
		return false
	}
	if command[0] == "--maintenance" && len(command) == 1 {
		return false
	}
	return true
}

func setRuntimePathEnv(name, value string) {
	if value == "" || strings.TrimSpace(value) == "" {
		return
	}
	_ = os.Setenv(name, value)
}
