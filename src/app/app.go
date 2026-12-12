// SPDX-License-Identifier: MIT
// Vidveil - Privacy-respecting adult video meta search engine

package app

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
	"gopkg.in/yaml.v3"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/netutil"
	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/mode"
	pathpkg "github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server"
	serverbanner "github.com/apimgr/vidveil/src/server/banner"
	daemonpkg "github.com/apimgr/vidveil/src/server/daemon"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/blocklist"
	"github.com/apimgr/vidveil/src/server/service/cve"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/email"
	"github.com/apimgr/vidveil/src/server/service/engine"
	"github.com/apimgr/vidveil/src/server/service/geoip"
	"github.com/apimgr/vidveil/src/server/service/health"
	"github.com/apimgr/vidveil/src/server/service/i2p"
	"github.com/apimgr/vidveil/src/server/service/ipblock"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/maintenance"
	svcmetrics "github.com/apimgr/vidveil/src/server/service/metric"
	"github.com/apimgr/vidveil/src/server/service/pgp"
	"github.com/apimgr/vidveil/src/server/service/scheduler"
	"github.com/apimgr/vidveil/src/server/service/secreport"
	"github.com/apimgr/vidveil/src/server/service/secret"
	"github.com/apimgr/vidveil/src/server/service/ssl"
	"github.com/apimgr/vidveil/src/server/service/system"
	"github.com/apimgr/vidveil/src/server/service/tor"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	signalpkg "github.com/apimgr/vidveil/src/server/signal"
	"github.com/apimgr/vidveil/src/svcmgr"
)

func setPGPKeyURLFromDetectedHost(appConfig *config.AppConfig) {
	appConfig.Web.Security.PGPKeyURL = ""
	if publicURL := appConfig.GetPublicURL(); publicURL != "" {
		appConfig.Web.Security.PGPKeyURL = strings.TrimRight(publicURL, "/") + "/.well-known/pgp-key.asc"
	}
}

func pingDatabaseForRecovery(db *database.AppDatabase) error {
	if db == nil {
		return fmt.Errorf("database handle is unavailable")
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		lastErr = db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
			return readDB.PingContext(readCtx)
		})
		cancel()
		if lastErr == nil {
			return nil
		}
		if attempt < 2 {
			time.Sleep(time.Duration(attempt+1) * time.Second)
		}
	}
	return fmt.Errorf("database unavailable after 3 recovery probes: %w", lastErr)
}

func buildEpoch() int64 {
	if loadedServerConfig == nil {
		return 0
	}
	epoch, err := strconv.ParseInt(loadedServerConfig.BuildEpoch, 10, 64)
	if err != nil {
		return 0
	}
	return epoch
}

func appendConfiguredBaseURL(displayURL, baseURL string) string {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" || baseURL == "/" {
		return displayURL
	}
	return strings.TrimRight(displayURL, "/") + "/" + strings.Trim(baseURL, "/")
}

func startupBannerURLs(displayURL string) []string {
	if strings.TrimSpace(displayURL) == "" {
		return nil
	}
	return []string{displayURL}
}

func startupOverlayURL(address string) string {
	if address == "" {
		return ""
	}
	return "http://" + address
}

func startupSMTPAddress(host string, port int) string {
	if host == "" || port <= 0 {
		return ""
	}
	return net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
}

func probeDataDirectoryWrite(dataDir string) error {
	probe, err := os.CreateTemp(dataDir, ".vidveil-write-probe-*")
	if err != nil {
		return fmt.Errorf("create data-directory write probe: %w", err)
	}
	probePath := probe.Name()
	if err := probe.Chmod(0600); err != nil {
		_ = probe.Close()
		_ = os.Remove(probePath)
		return fmt.Errorf("secure data-directory write probe: %w", err)
	}
	if _, err := probe.Write([]byte("probe")); err != nil {
		_ = probe.Close()
		_ = os.Remove(probePath)
		return fmt.Errorf("write data-directory probe: %w", err)
	}
	if err := probe.Sync(); err != nil {
		_ = probe.Close()
		_ = os.Remove(probePath)
		return fmt.Errorf("sync data-directory probe: %w", err)
	}
	if err := probe.Close(); err != nil {
		_ = os.Remove(probePath)
		return fmt.Errorf("close data-directory probe: %w", err)
	}
	if err := os.Remove(probePath); err != nil {
		return fmt.Errorf("remove data-directory write probe: %w", err)
	}
	return nil
}

func probeBackupDirectoryWrite(backupDir, serviceUser string) error {
	info, err := os.Stat(backupDir)
	if err != nil {
		return fmt.Errorf("inspect backup directory %q: %w", backupDir, err)
	}
	owner := "unknown"
	if stat := reflect.ValueOf(info.Sys()); stat.IsValid() {
		if stat.Kind() == reflect.Pointer {
			stat = stat.Elem()
		}
		uid := stat.FieldByName("Uid")
		if uid.IsValid() && uid.CanUint() {
			ownerID := strconv.FormatUint(uid.Uint(), 10)
			owner = ownerID
			if account, lookupErr := user.LookupId(ownerID); lookupErr == nil {
				owner = account.Username
			}
		}
	}
	probe, err := os.CreateTemp(backupDir, ".vidveil-backup-write-probe-*")
	if err == nil {
		probePath := probe.Name()
		if closeErr := probe.Close(); closeErr != nil {
			err = closeErr
		}
		if removeErr := os.Remove(probePath); err == nil && removeErr != nil {
			err = removeErr
		}
	}
	if err != nil {
		return fmt.Errorf("backup directory %q write probe failed (owner=%s mode=%#o service_user=%s): %w", backupDir, owner, info.Mode().Perm(), serviceUser, err)
	}
	return nil
}

func maintenanceDiagnostic(databaseErr, fileWriteErr error) string {
	return errors.Join(databaseErr, fileWriteErr).Error()
}

func applySchedulerConfig(sched *scheduler.Scheduler, appConfig *config.AppConfig, logger *logging.AppLogger) {
	if zone := appConfig.Server.Schedule.Timezone; zone != "" {
		if err := sched.SetTimezone(zone); err != nil {
			logger.Warn("invalid server.scheduler.timezone; using America/New_York", map[string]interface{}{"key": "server.scheduler.timezone", "value": zone, "default": "America/New_York", "error": err.Error()})
			if fallbackErr := sched.SetTimezone("America/New_York"); fallbackErr != nil {
				logger.Warn("America/New_York scheduler timezone unavailable; using UTC", map[string]interface{}{"key": "server.scheduler.timezone", "default": "UTC", "error": fallbackErr.Error()})
				_ = sched.SetTimezone("UTC")
			}
		}
	}
	if window := appConfig.Server.Schedule.CatchUpWindow; window != "" {
		if duration, err := time.ParseDuration(window); err == nil {
			sched.SetCatchUpWindow(duration)
		} else {
			logger.Warn("invalid server.scheduler.catch_up_window; retaining current value", map[string]interface{}{"key": "server.scheduler.catch_up_window", "value": window, "error": err.Error()})
		}
	}
	for id, taskConfig := range appConfig.Server.Schedule.Tasks {
		schedule := taskConfig.Schedule
		if schedule == "" {
			continue
		}
		if err := sched.SetSchedule(id, schedule); err != nil {
			if strings.Contains(err.Error(), "task not found:") {
				continue
			}
			logger.Warn("invalid configured scheduler task schedule", map[string]interface{}{"task_id": id, "schedule": schedule, "error": err.Error()})
			continue
		}
		if err := sched.SetRetryPolicy(id, taskConfig.RetryOnFail, taskConfig.RetryDelay); err != nil {
			if !strings.Contains(err.Error(), "task not found:") {
				logger.Warn("invalid configured scheduler retry policy", map[string]interface{}{"task_id": id, "error": err.Error()})
			}
			continue
		}
		if err := sched.SetTaskTimeout(id, taskConfig.Timeout); err != nil {
			if !strings.Contains(err.Error(), "task not found:") {
				logger.Warn("invalid configured scheduler task timeout", map[string]interface{}{"task_id": id, "timeout": taskConfig.Timeout, "error": err.Error()})
			}
		}
		enabled := taskConfig.Enabled
		if scheduler.IsRequiredTask(id) {
			if !enabled && logger != nil {
				logger.Warn("required scheduler task cannot be disabled; enabling it", map[string]interface{}{"task_id": id, "key": "server.scheduler.tasks." + id + ".enabled"})
			}
			enabled = true
		}
		switch id {
		case "database_check":
			enabled = enabled && appConfig.Server.Notifications.DatabaseError.Enabled
		case "disk_check":
			enabled = enabled && appConfig.Server.Notifications.DiskLow.Enabled
		}
		var err error
		if enabled {
			err = sched.EnableTask(id)
		} else {
			err = sched.DisableTask(id)
		}
		if err != nil && !strings.Contains(err.Error(), "task not found:") {
			logger.Warn("failed to apply configured scheduler task state", map[string]interface{}{"task_id": id, "enabled": enabled, "error": err.Error()})
		}
	}
}

func registeredSchedulerTaskIDs(sched *scheduler.Scheduler) []string {
	tasks := sched.ListTasks()
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	sort.Strings(ids)
	return ids
}

func handleSchedulerCommand(sched *scheduler.Scheduler, args []string, appConfig *config.AppConfig, configPath string, logger *logging.AppLogger) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Println("Usage: vidveil --maintenance scheduler {list|show <id>|run <id>|enable <id>|disable <id>|history <id>}")
		return 0
	}
	command := args[0]
	if command == "list" {
		fmt.Printf("%-24s %-24s %-10s %-24s %-24s\n", "TASK", "SCHEDULE", "STATUS", "LAST RUN", "NEXT RUN")
		for _, task := range sched.ListTasks() {
			status := task.LastResult
			if task.Enabled && status == "" {
				status = "pending"
			} else if !task.Enabled {
				status = "disabled"
			}
			lastRun, nextRun := "-", "-"
			if !task.LastRun.IsZero() {
				lastRun = task.LastRun.Local().Format("2006-01-02 15:04:05")
			}
			if !task.NextRun.IsZero() {
				nextRun = task.NextRun.Local().Format("2006-01-02 15:04:05")
			}
			fmt.Printf("%-24s %-24s %-10s %-24s %-24s\n", task.ID, task.Schedule, status, lastRun, nextRun)
		}
		return 0
	}
	if len(args) < 2 || args[1] == "" {
		fmt.Fprintln(os.Stderr, "scheduler command requires a task ID")
		return 2
	}
	taskID := args[1]
	task, err := sched.GetTask(taskID)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	switch command {
	case "show":
		fmt.Printf("Task: %s (%s)\nDescription: %s\nEnabled: %t\nSchedule: %s\nLast status: %s\nLast run: %s\nNext run: %s\nRuns: %d successful, %d failed\n",
			task.Name, task.ID, task.Description, task.Enabled, task.Schedule, task.LastResult,
			formatSchedulerTime(task.LastRun), formatSchedulerTime(task.NextRun), task.RunCount, task.FailCount)
		if strings.HasPrefix(taskID, "backup_") {
			retention := appConfig.Server.Backup.Retention
			fmt.Printf("Retention: max %d backups, weekly %d, monthly %d, yearly %d\nEncryption: %t\n",
				retention.MaxBackups, retention.KeepWeekly, retention.KeepMonthly, retention.KeepYearly,
				appConfig.Server.Backup.EncryptionPassword != "")
		}
		return 0
	case "history":
		history := sched.GetHistory(taskID, 100)
		fmt.Printf("%-24s %-20s %-10s %-12s %s\n", "STARTED", "DURATION", "STATUS", "FINISHED", "ERROR")
		for _, item := range history {
			fmt.Printf("%-24s %-20s %-10s %-12s %s\n", item.StartTime.Local().Format("2006-01-02 15:04:05"), item.Duration.String(), item.Result, item.EndTime.Local().Format("15:04:05"), item.Error)
		}
		return 0
	case "run":
		if err := sched.RunTaskNowAndWait(taskID); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("Task %s completed successfully.\n", taskID)
		return 0
	case "enable", "disable":
		enabled := command == "enable"
		oldEnabled := task.Enabled
		if appConfig.Server.Schedule.Tasks == nil {
			appConfig.Server.Schedule.Tasks = make(map[string]config.ScheduleTaskConfig)
		}
		oldConfig, hadConfig := appConfig.Server.Schedule.Tasks[taskID]
		if !hadConfig {
			oldConfig = config.ScheduleTaskConfig{Schedule: task.Schedule}
		}
		newConfig := oldConfig
		newConfig.Enabled = enabled
		newConfig.Schedule = task.Schedule
		appConfig.Server.Schedule.Tasks[taskID] = newConfig
		if err := config.SaveAppConfig(appConfig, configPath); err != nil {
			if hadConfig {
				appConfig.Server.Schedule.Tasks[taskID] = oldConfig
			} else {
				delete(appConfig.Server.Schedule.Tasks, taskID)
			}
			fmt.Fprintf(os.Stderr, "save scheduler configuration: %v\n", err)
			return 1
		}
		if enabled {
			err = sched.EnableTask(taskID)
		} else {
			err = sched.DisableTask(taskID)
		}
		if err != nil {
			if hadConfig {
				appConfig.Server.Schedule.Tasks[taskID] = oldConfig
			} else {
				delete(appConfig.Server.Schedule.Tasks, taskID)
			}
			if saveErr := config.SaveAppConfig(appConfig, configPath); saveErr != nil {
				err = errors.Join(err, fmt.Errorf("restore scheduler configuration: %w", saveErr))
			}
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		if logger != nil {
			event := "scheduler.task_enabled"
			if !enabled {
				event = "scheduler.task_disabled"
			}
			logger.Audit(event, taskID, "cli", "", "success", map[string]interface{}{"task_id": taskID, "source": "cli", "old_enabled": oldEnabled, "new_enabled": enabled})
		}
		fmt.Printf("Task %s %s.\n", taskID, command+"d")
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown scheduler command %q\n", command)
		return 2
	}
}

func formatSchedulerTime(value time.Time) string {
	if value.IsZero() {
		return "-"
	}
	return value.Local().Format("2006-01-02 15:04:05")
}

func formatServerStartupTime(started time.Time) string {
	zone := os.Getenv("TZ")
	if zone == "" {
		zone = "America/New_York"
	}
	location, err := time.LoadLocation(zone)
	if err != nil {
		location = time.Local
	}
	return started.In(location).Format("January 02, 2006 at 15:04:05 MST")
}

func configureMaintenanceDatabaseCache(manager *maintenance.MaintenanceManager, appConfig *config.AppConfig, dataDir string) {
	if manager != nil && appConfig != nil {
		manager.SetDatabaseCachePath(config.SQLiteCachePath(appConfig.Server.Database.Cache.Path, dataDir))
	}
}

func openAuditMirrorDatabase(appConfig *config.AppConfig, configDir, dataDir string) (*database.SchemaManager, error) {
	return openConfiguredSchemaManager(appConfig, configDir, dataDir)
}

func attachAuditMirror(logger *logging.AppLogger, manager *database.SchemaManager) {
	logger.SetAuditMirror(func(entry logging.AuditEntry) error {
		return manager.InsertAuditMirror(context.Background(), entry)
	})
	logger.ReportAuditChainIssue()
}

func newCLIAuditLogger(appConfig *config.AppConfig, configDir, dataDir string) (*logging.AppLogger, func(), error) {
	logger, err := logging.NewAppLogger(appConfig)
	if err != nil {
		return nil, nil, err
	}
	manager, err := openAuditMirrorDatabase(appConfig, configDir, dataDir)
	if err != nil {
		logger.Close()
		return nil, nil, err
	}
	if err := manager.EnsureSchema(); err != nil {
		_ = manager.Close()
		logger.Close()
		return nil, nil, err
	}
	attachAuditMirror(logger, manager)
	return logger, func() {
		logger.Close()
		_ = manager.Close()
	}, nil
}

func waitForOverlayAddresses(torService *tor.TorService, i2pService *i2p.Service, torDone, i2pDone <-chan struct{}) (string, string) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	torFinished := func() bool {
		select {
		case <-torDone:
			return true
		default:
			return false
		}
	}
	i2pFinished := func() bool {
		select {
		case <-i2pDone:
			return true
		default:
			return false
		}
	}
	for {
		onionAddress, i2pAddress := torService.GetOnionAddress(), i2pService.Address()
		if torFinished() && !torService.IsEnabled() {
			onionAddress = ""
		}
		if i2pFinished() && !i2pService.Enabled() {
			i2pAddress = ""
		}
		if (onionAddress != "" || torFinished()) && (i2pAddress != "" || i2pFinished()) {
			return onionAddress, i2pAddress
		}
		select {
		case <-ticker.C:
		case <-timer.C:
			return torService.GetOnionAddress(), i2pService.Address()
		}
	}
}

// parseUpdateArgs parses the arguments that follow "--update" (or its alias
// "--maintenance update") per AI.md PART 22: [check|yes|branch {stable|beta|devel}].
// rest is the slice of args after the update token. It returns the update
// subcommand (default "yes"), its argument (branch name, if any), and the
// number of args from rest that were consumed.
func parseUpdateArgs(rest []string) (cmd, arg string, consumed int) {
	cmd = "yes"
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "--") {
		cmd = rest[0]
		consumed = 1
		if cmd == "branch" && len(rest) > 1 && !strings.HasPrefix(rest[1], "--") {
			arg = rest[1]
			consumed = 2
		}
	}
	return cmd, arg, consumed
}

// applyPortOverride sets the configured server port from an explicit port value
// (--port flag or PORT env var) and persists the change to
// server.yml immediately. Per AI.md PART 5 Port Rules: "Once a port is
// selected (randomly or specified), it is saved to server.yml and persists
// across restarts" - so an explicit override must be written to disk right
// away, not only the randomly-generated first-run port. Returns true if the
// config file was rewritten.
func applyPortOverride(appConfig *config.AppConfig, port, configPath string) (bool, error) {
	priorPort := appConfig.Server.Port
	if port != "" {
		appConfig.Server.Port = port
	}
	if appConfig.Server.Port == priorPort {
		return false, nil
	}
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		return false, err
	}
	return true, nil
}

var loadedServerConfig *config.AppConfig

type ExitError struct {
	Code int
}

func (err ExitError) Error() string {
	return fmt.Sprintf("application command exited with status %d", err.Code)
}

type exitRequest struct {
	code int
}

func requestExit(code int) {
	panic(exitRequest{code: code})
}

var startedElevated bool
var errStagedUpdateRestart = errors.New("staged update applied; restart required")

func Run(ctx context.Context, serverConfig config.ServerConfig) (runErr error) {
	logging.UseLockedConsoleLogger()
	startedElevated = system.IsRunningElevated()
	applyOutputEnvironment(&serverConfig)
	if serverConfig.Runtime.TestMode {
		serverConfig.Server.Tor.UseNetwork = false
		serverConfig.Server.Tor.Expose = false
		serverConfig.Server.I2P.Enabled = false
		serverConfig.Server.SSL.Enabled = false
	}
	loadedServerConfig = &serverConfig
	defer func() {
		loadedServerConfig = nil
		if recovered := recover(); recovered != nil {
			request, ok := recovered.(exitRequest)
			if !ok {
				panic(recovered)
			}
			if request.code != 0 {
				runErr = ExitError{Code: request.code}
			}
		}
	}()
	if serverConfig.Runtime.Help {
		printHelp()
		return nil
	}
	if serverConfig.Runtime.Version {
		printVersion()
		return nil
	}
	if system.IsWindowsService() {
		return system.RunAsWindowsService(run)
	}
	runErr = run(ctx)
	if errors.Is(runErr, errStagedUpdateRestart) {
		requestExit(75)
	}
	return runErr
}

func applyOutputEnvironment(appConfig *config.ServerConfig) {
	if appConfig == nil {
		return
	}
	for _, setting := range []struct {
		name  string
		value **bool
	}{
		{name: "VIDVEIL_OUTPUT_COLOR", value: &appConfig.Output.Color},
		{name: "VIDVEIL_OUTPUT_EMOJI", value: &appConfig.Output.Emoji},
	} {
		raw, exists := os.LookupEnv(setting.name)
		if !exists || strings.TrimSpace(raw) == "" {
			continue
		}
		parsed, err := config.ParseBool(raw, false)
		if err != nil {
			continue
		}
		value := parsed
		*setting.value = &value
	}
}

func dispatchRuntimeCommand(sub []string, configDir, dataDir, serviceLanguage string) bool {
	if len(sub) == 0 {
		return false
	}
	rest := sub[1:]
	switch sub[0] {
	case "--status":
		requestExit(checkStatus())
		return true
	case "--shell":
		dispatchShellCommand(rest)
		return true
	case "--service":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, serviceText(cliOutputLocale(serviceLanguage, configDir, dataDir), "cli.service.dispatch_usage"))
			requestExit(2)
		}
		handleServiceCommand(rest[0], configDir, dataDir, serviceLanguage)
		return true
	case "--update":
		command, argument, _ := parseUpdateArgs(rest)
		handleUpdateCommand(command, argument)
		return true
	case "--maintenance":
		return dispatchMaintenanceCommand(rest, configDir, dataDir)
	default:
		return false
	}
}

func dispatchShellCommand(arguments []string) {
	if len(arguments) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: --shell [completions|init] [SHELL]")
		requestExit(2)
		return
	}
	shell := ""
	if len(arguments) > 1 && !strings.HasPrefix(arguments[1], "-") {
		shell = arguments[1]
	}
	handleShellCommand(arguments[0], shell)
	requestExit(0)
}

func dispatchMaintenanceCommand(arguments []string, configDir, dataDir string) bool {
	if len(arguments) == 0 {
		return false
	}
	if arguments[0] == "tor" {
		requestExit(handleTorCommand(arguments[1:], configDir, dataDir))
		return true
	}
	if arguments[0] == "scheduler" {
		return false
	}
	if arguments[0] == "update" {
		command, argument, _ := parseUpdateArgs(arguments[1:])
		handleUpdateCommand(command, argument)
		return true
	}
	maintenanceArgument := ""
	if arguments[0] == "mode" || arguments[0] == "setup" {
		maintenanceArgument = strings.Join(arguments[1:], " ")
	} else if (arguments[0] == "data" || arguments[0] == "security" || arguments[0] == "email" || (arguments[0] == "backup" && len(arguments) > 1 && arguments[1] == "test")) && len(arguments) > 1 {
		maintenanceArgument = strings.Join(arguments[1:], " ")
	} else if len(arguments) > 1 && !strings.HasPrefix(arguments[1], "--") {
		maintenanceArgument = arguments[1]
	}
	handleMaintenanceCommand(arguments[0], maintenanceArgument, configDir, dataDir)
	return true
}

func applyLoadedRuntimeConfig(appConfig *config.AppConfig, runtimeConfig config.RuntimeConfig, configPath, mode string) string {
	appConfig.Runtime = runtimeConfig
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
	if runtimeConfig.TestMode {
		appConfig.Server.Tor.UseNetwork = false
		appConfig.Server.Tor.Expose = false
		appConfig.Server.I2P.Enabled = false
		appConfig.Server.SSL.Enabled = false
	}
	if mode == "" {
		mode = appConfig.Server.Mode
	}
	return mode
}

func applyServerOverrides(appConfig *config.AppConfig, address, port, baseURL, mode, configPath string) error {
	if address != "" {
		appConfig.Server.Address = address
	}
	_, portErr := applyPortOverride(appConfig, port, configPath)
	if baseURL != "" {
		appConfig.Server.BaseURL = baseURL
	} else if appConfig.Server.BaseURL == "" {
		appConfig.Server.BaseURL = "/"
	}
	if mode != "" {
		appConfig.Server.Mode = config.NormalizeMode(mode)
	} else if appConfig.Server.Mode == "" {
		appConfig.Server.Mode = "production"
	} else {
		appConfig.Server.Mode = config.NormalizeMode(appConfig.Server.Mode)
	}
	return portErr
}

func startupDirectoriesToOwn(paths *config.AppPaths, i2pEnabled bool) []string {
	dbDir := config.GetDatabaseDir(paths.Data)
	torDataDir := filepath.Join(paths.Data, "tor")
	directories := []string{
		paths.Config,
		paths.Data,
		dbDir,
		paths.Cache,
		paths.Log,
		paths.Backup,
		filepath.Join(paths.Data, "update"),
		pathpkg.GetMaintenanceLockDir(paths.Data),
		torDataDir,
		filepath.Join(torDataDir, "site"),
	}
	if runtime.GOOS == "linux" && paths.PIDFile == pathpkg.GetDefaultPIDFile(true) {
		directories = append(directories, filepath.Dir(paths.PIDFile))
	}
	if i2pEnabled {
		directories = append(directories,
			filepath.Join(paths.Config, "i2p"),
			filepath.Join(paths.Data, "i2p"),
			filepath.Join(paths.Data, "i2p", "site"),
		)
	}
	return directories
}

func prepareAuditLogPermissions(logDir string, audit config.AuditLogConfig, systemMode bool) (os.FileMode, error) {
	if runtime.GOOS == "windows" {
		return 0600, nil
	}
	groupID := -1
	if audit.Group != "" {
		if !systemMode {
			fmt.Fprintln(os.Stderr, "Warning: server.logs.audit.group is ignored in user mode")
		} else {
			group, err := user.LookupGroup(audit.Group)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Warning: audit log group %q does not exist; using private permissions\n", audit.Group)
			} else if id, parseErr := strconv.Atoi(group.Gid); parseErr != nil {
				fmt.Fprintf(os.Stderr, "Warning: audit log group %q has an invalid id; using private permissions\n", audit.Group)
			} else {
				groupID = id
			}
		}
	}

	dirMode := os.FileMode(0700)
	fileMode := os.FileMode(0600)
	if systemMode {
		dirMode = 0755
	}
	if groupID >= 0 {
		if err := os.Chown(logDir, -1, groupID); err != nil {
			return 0600, fmt.Errorf("set audit reader group on log directory %q: %w", logDir, err)
		}
		dirMode = 02750
		fileMode = 0640
	}
	if err := os.Chmod(logDir, dirMode); err != nil {
		return 0600, fmt.Errorf("set log directory permissions on %q: %w", logDir, err)
	}
	if groupID >= 0 {
		info, err := os.Stat(logDir)
		if err != nil {
			return 0600, fmt.Errorf("verify audit log directory permissions on %q: %w", logDir, err)
		}
		if info.Mode()&os.ModeSetgid == 0 {
			fmt.Fprintf(os.Stderr, "Warning: filesystem does not support a group-readable audit log at %s; using private permissions\n", logDir)
			groupID = -1
			dirMode = 0755
			fileMode = 0600
			if err := os.Chmod(logDir, dirMode); err != nil {
				return 0600, fmt.Errorf("set fallback log directory permissions on %q: %w", logDir, err)
			}
		}
	}
	if !audit.Enabled || audit.Filename == "" {
		return fileMode, nil
	}
	auditPath := filepath.Join(logDir, audit.Filename)
	if _, err := os.Stat(auditPath); errors.Is(err, os.ErrNotExist) {
		return fileMode, nil
	} else if err != nil {
		return 0600, fmt.Errorf("inspect audit log %q: %w", auditPath, err)
	}
	if groupID >= 0 {
		if err := os.Chown(auditPath, -1, groupID); err != nil {
			return 0600, fmt.Errorf("set audit reader group on %q: %w", auditPath, err)
		}
	}
	if err := os.Chmod(auditPath, fileMode); err != nil {
		return 0600, fmt.Errorf("set audit log permissions on %q: %w", auditPath, err)
	}
	return fileMode, nil
}

type acceptNotifyingListener struct {
	net.Listener
	ready chan struct{}
	once  sync.Once
}

func (l *acceptNotifyingListener) Accept() (net.Conn, error) {
	l.once.Do(func() { close(l.ready) })
	return l.Listener.Accept()
}

func run(ctx context.Context) error {
	signalpkg.ResetShutdown()
	startTime := time.Now()
	if loadedServerConfig == nil {
		return errors.New("app.Run requires parsed runtime configuration")
	}
	serverConfig := loadedServerConfig
	runtimeConfig := loadedServerConfig.Runtime
	sub := runtimeConfig.Command
	configDir := runtimeConfig.ConfigDir
	dataDir := runtimeConfig.DataDir
	cacheDir := runtimeConfig.CacheDir
	logDir := runtimeConfig.LogDir
	backupDir := runtimeConfig.BackupDir
	pidFile := runtimeConfig.PIDFile
	address := runtimeConfig.Address
	port := runtimeConfig.Port
	baseURL := runtimeConfig.BaseURL
	modeStr := runtimeConfig.Mode
	colorFlag := runtimeConfig.Color
	langFlag := runtimeConfig.Language
	serviceLanguage := runtimeConfig.Language
	debug := runtimeConfig.Debug
	daemon := runtimeConfig.Daemon

	// Per AI.md PART 8: Initialize color mode early (before any output)
	// A non-empty NO_COLOR takes precedence over the CLI flag and configuration.
	terminal.SetColorMode(terminal.ColorModeAuto)
	terminal.SetEmojiMode(terminal.ColorModeAuto)
	if serverConfig.Output.Color != nil {
		if *serverConfig.Output.Color {
			terminal.SetColorMode(terminal.ColorModeAlways)
		} else {
			terminal.SetColorMode(terminal.ColorModeNever)
		}
	}
	if colorFlag != "" {
		terminal.SetColorFlag(terminal.ParseColorFlag(colorFlag))
	}
	if serverConfig.Output.Emoji != nil {
		if *serverConfig.Output.Emoji {
			terminal.SetEmojiMode(terminal.ColorModeAlways)
		} else {
			terminal.SetEmojiMode(terminal.ColorModeNever)
		}
	}

	// Handle service command
	// Check for environment variables (init only per AI.md)
	if configDir == "" && os.Getenv("CONFIG_DIR") != "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if dataDir == "" && os.Getenv("DATA_DIR") != "" {
		dataDir = os.Getenv("DATA_DIR")
	}
	if cacheDir == "" && os.Getenv("CACHE_DIR") != "" {
		cacheDir = os.Getenv("CACHE_DIR")
	}
	if logDir == "" && os.Getenv("LOG_DIR") != "" {
		logDir = os.Getenv("LOG_DIR")
	}
	if backupDir == "" && os.Getenv("BACKUP_DIR") != "" {
		backupDir = os.Getenv("BACKUP_DIR")
	}
	if pidFile == "" && os.Getenv("PID_FILE") != "" {
		pidFile = os.Getenv("PID_FILE")
	}
	// Port chain per AI.md: --port > PORT > config > random
	if port == "" && os.Getenv("PORT") != "" {
		port = os.Getenv("PORT")
	}
	if address == "" && os.Getenv("LISTEN") != "" {
		address = os.Getenv("LISTEN")
	}
	// Per AI.md PART 8: --baseurl PATH (URL path prefix, default "/").
	// Env var fallback: BASEURL.
	if baseURL == "" && os.Getenv("BASEURL") != "" {
		baseURL = os.Getenv("BASEURL")
	}

	// Per AI.md PART 8: --lang CODE (output language, default "auto").
	// Env var fallback: LANG (POSIX standard, e.g. "en_US.UTF-8").
	if langFlag == "" && os.Getenv("LC_ALL") != "" {
		langFlag = os.Getenv("LC_ALL")
	} else if langFlag == "" && os.Getenv("LANG") != "" {
		langFlag = os.Getenv("LANG")
	}

	// MODE env var is runtime - always checked per AI.md
	// Priority: CLI flag > env var > config file
	if modeStr == "" && os.Getenv("MODE") != "" {
		modeStr = os.Getenv("MODE")
	}

	setPathEnv := func(name, value string) {
		if value == "" {
			return
		}

		if err := os.Setenv(name, value); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to set %s: %v\n", name, err)
			requestExit(1)
		}
	}

	setPathEnv("CONFIG_DIR", configDir)
	setPathEnv("DATA_DIR", dataDir)
	setPathEnv("CACHE_DIR", cacheDir)
	setPathEnv("LOG_DIR", logDir)
	setPathEnv("BACKUP_DIR", backupDir)
	// Propagate --baseurl / --lang via env so child code paths (config
	// loader, server router, i18n) can read them without an extra
	// plumbing parameter.
	setPathEnv("BASEURL", baseURL)
	setPathEnv("LANG", langFlag)

	// Subcommands that need the running scheduler return false until the
	// server graph has registered the same task callbacks as normal startup.
	if dispatchRuntimeCommand(sub, configDir, dataDir, serviceLanguage) {
		return nil
	}

	peekConfigDir := configDir
	if peekConfigDir == "" {
		peekConfigDir = pathpkg.GetDefaultConfigDir(pathpkg.IsPrivilegedMode())
	}
	startupPeek := config.PeekServerStartupSettings(filepath.Join(peekConfigDir, "server.yml"))
	if address == "" {
		address = startupPeek.Address
	}
	if address == "" {
		address = serverConfig.Server.Address
	}
	if port == "" {
		port = startupPeek.Port
	}
	if port == "" {
		port = serverConfig.Server.Port
	}
	runtimeConfig.PeekDaemonize = startupPeek.Daemonize

	testMode := runtimeConfig.TestMode

	// Prepare system paths and the service identity before loading the full
	// configuration. The early startup peek above is the only configuration
	// read needed before this root phase.
	paths := config.GetAppPaths(configDir, dataDir)
	if logDir != "" {
		paths.Log = logDir
	}
	appName := system.ServiceUserName()
	dirsToOwn := startupDirectoriesToOwn(paths, true)
	if !testMode && system.IsRunningAsRoot() {
		uid, gid, err := system.EnsureSystemUserWithBackupDir(appName, dirsToOwn, paths.Backup)
		if err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to ensure system user: %v\n", err)
			requestExit(1)
		} else if system.IsRunningAsRoot() && uid > 0 {
			fmt.Printf(terminal.UserIcon()+" Running as user %s (uid=%d, gid=%d)\n", appName, uid, gid)
		}
	}
	if testMode || !system.IsRunningAsRoot() {
		for _, directory := range dirsToOwn {
			if err := os.MkdirAll(directory, 0700); err != nil {
				return fmt.Errorf("create user startup directory %q: %w", directory, err)
			}
			if err := os.Chmod(directory, 0700); err != nil {
				return fmt.Errorf("secure user startup directory %q: %w", directory, err)
			}
		}
	}

	updateAttempt := maintenance.PendingUpdateAttemptFromEnvironment()
	updateManager := maintenance.NewMaintenanceManager(paths.Config, paths.Data, version.GetVersion())
	updateManager.SetBuildEpoch(buildEpoch())
	updateReadiness, err := updateManager.BeginUpdateReadiness(updateAttempt)
	if err != nil {
		return fmt.Errorf("start update readiness watchdog: %w", err)
	}
	defer updateReadiness.Stop()

	logDirMode := os.FileMode(0755)
	if !startedElevated {
		logDirMode = 0700
	}
	if err := os.MkdirAll(paths.Log, logDirMode); err != nil {
		return fmt.Errorf("create log directory %q: %w", paths.Log, err)
	}
	if err := os.Chmod(paths.Log, logDirMode); err != nil {
		return fmt.Errorf("secure log directory %q: %w", paths.Log, err)
	}

	auditConfig := serverConfig.Server.Logs.Audit
	auditConfig.Group = startupPeek.AuditGroup
	auditConfig.Filename = startupPeek.AuditFilename
	auditFileMode, auditPermissionErr := prepareAuditLogPermissions(paths.Log, auditConfig, startedElevated)
	if auditPermissionErr != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Audit log permission setup failed: %v\n", auditPermissionErr)
	}

	// Manual daemonization follows root directory and audit-log setup, but
	// remains before privileged sockets are bound. Service commands return
	// above, and container runtimes must supervise the process.
	if !testMode && !system.IsRunningInContainer() && system.ShouldDaemonize(false, daemon, startupPeek.Daemonize) {
		if err := daemonpkg.Daemonize(); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to daemonize: %v\n", err)
			requestExit(1)
		}
	}

	// Bind privileged listeners before dropping privileges; remaining ports
	// are opened after configuration is loaded and services are initialized.
	earlyHTTPPort, earlyHTTPSPort := config.ParsePorts(port, serverConfig.Server.SSL.Enabled)
	preboundListeners := make(map[string]net.Listener)
	if runtimeConfig.Listener != nil {
		preboundListeners[port] = runtimeConfig.Listener
	} else {
		for _, bindPort := range []string{earlyHTTPPort, earlyHTTPSPort} {
			portNumber, parseErr := strconv.Atoi(bindPort)
			if parseErr != nil || portNumber >= 1024 {
				continue
			}
			addr := net.JoinHostPort(strings.Trim(address, "[]"), bindPort)
			listener, listenErr := netutil.ListenTCP(addr)
			if listenErr != nil {
				fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to bind privileged listener %s: %v\n", addr, listenErr)
				requestExit(1)
			}
			preboundListeners[bindPort] = listener
		}
	}

	if !testMode && system.ShouldDropPrivileges() {
		if err := system.DropPrivileges(appName, paths.Config, paths.Data); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to drop privileges: %v\n", err)
			requestExit(1)
		}
		fmt.Printf(terminal.UserIcon()+" Dropped privileges to %s\n", appName)
	}
	if !testMode && startedElevated {
		if err := probeBackupDirectoryWrite(paths.Backup, appName); err != nil {
			fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" %v\n", err)
		}
	}

	startupLogConfig := config.DefaultAppConfig()
	startupLogConfig.Runtime = runtimeConfig
	startupLogConfig.Server.Logs.Level = "info"
	startupLogConfig.Server.Logs.Debug.Enabled = false
	startupLogConfig.Server.Logs.Access.Enabled = false
	startupLogConfig.Server.Logs.Error.Enabled = false
	startupLogConfig.Server.Logs.Audit.Enabled = false
	startupLogConfig.Server.Logs.Security.Enabled = false
	startupLogConfig.Server.Logs.Auth.Enabled = false
	startupLogConfig.Server.Logs.App.Enabled = false
	startupLogConfig.Server.Logs.Server.Enabled = true
	startupLogConfig.Server.Logs.Server.Filename = "server.log"
	logger, err := logging.NewAppLogger(startupLogConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Logger initialization failed: %v\n", err)
		return fmt.Errorf("initialize required startup logging: %w", err)
	}
	defer func() {
		if logger != nil {
			logger.Close()
		}
	}()
	logger.Info("Server starting, version "+version.GetVersion(), nil)

	pidFileExplicit := runtimeConfig.PIDFileSet || os.Getenv("PID_FILE") != ""
	pidFileEnabled := serverConfig.Server.PIDFile
	if startupPeek.PIDFileSet {
		pidFileEnabled = startupPeek.PIDFile
	}
	if pidFile == "" {
		pidFile = paths.PIDFile
	}
	if !testMode && (pidFileExplicit || pidFileEnabled) && pidFile != "" && runtime.GOOS != "windows" && !system.IsRunningInContainer() {
		if err := signalpkg.WritePIDFile(pidFile, appName); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
			requestExit(1)
		}
		defer func() { _ = signalpkg.RemovePIDFile(pidFile) }()
	}

	appConfig, configPath, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}
	modeStr = applyLoadedRuntimeConfig(appConfig, runtimeConfig, configPath, modeStr)
	loadedServerConfig = appConfig
	mode.InitializeAppModeWithDebugOverride(modeStr, debug, runtimeConfig.DebugSet)
	svcmetrics.InitMetricsAppInfo(version.GetVersion(), version.CommitID, version.BuildTime, runtime.Version())
	if err := svcmetrics.ConfigureHTTPBuckets(appConfig.Server.Metrics.DurationBuckets, appConfig.Server.Metrics.SizeBuckets); err != nil {
		return fmt.Errorf("configure Prometheus histogram buckets: %w", err)
	}
	svcmetrics.ConfigureSystemMetrics(appConfig.Server.Metrics.IncludeSystem, config.GetAppPaths(configDir, dataDir).Data)
	svcmetrics.ConfigureRuntimeMetrics(appConfig.Server.Metrics.IncludeRuntime)
	if runtimeConfig.I2PSet {
		appConfig.Server.I2P.Enabled = runtimeConfig.I2P
	}
	if err := applyServerOverrides(appConfig, address, port, baseURL, modeStr, configPath); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Failed to persist port to config: %v\n", err)
	}

	logger.Close()
	logger, err = logging.NewAppLogger(appConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Logger initialization failed: %v\n", err)
		return fmt.Errorf("initialize configured logging: %w", err)
	}
	if err := logger.SetAuditFileMode(auditFileMode); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Audit log file mode update failed: %v\n", err)
	}

	httpPort, httpsPort := config.ParsePorts(appConfig.Server.Port, appConfig.Server.SSL.Enabled)
	var httpListener, httpsListener net.Listener
	if listener := loadedServerConfig.Runtime.Listener; listener != nil {
		httpListener = listener
		httpPort = strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
		httpsPort = ""
	} else {
		if listener := preboundListeners[httpPort]; listener != nil {
			httpListener = listener
		}
		if listener := preboundListeners[httpsPort]; listener != nil {
			httpsListener = listener
		}
	}
	primaryPort := httpsPort
	primaryIsHTTPS := true
	if primaryPort == "" {
		primaryPort = httpPort
		primaryIsHTTPS = false
	}

	// Initialize database per AI.md PART 10
	// VidVeil is stateless/privacy-first: only server.db (admin/config/audit).
	// The project definition excludes regular user accounts, organizations, and custom domains.
	migrationMgr, err := openStartupSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to initialize database: %v\n", err)
		return fmt.Errorf("failed to prepare database: %w", err)
	}
	defer func() { _ = migrationMgr.Close() }()

	store := migrationMgr.GetAppDatabase()
	startupDBCtx, cancelStartupDB := context.WithTimeout(context.Background(), database.TimeoutSimpleSelect)
	databaseReady := store.PingContext(startupDBCtx) == nil
	cancelStartupDB()
	if !databaseReady && appConfig.Server.Database.Driver == string(database.DriverLibSQL) && appConfig.Server.Database.Cache.Enabled {
		fmt.Fprintln(os.Stderr, terminal.WarningIcon()+" Remote database is unavailable; starting with the configured read cache in maintenance mode")
	}
	if databaseReady {
		startupInitCtx, cancelStartupInit := context.WithTimeout(context.Background(), 5*time.Minute)
		if initErr := initializeRecoveredDatabase(startupInitCtx, migrationMgr, appConfig, configPath, configDir, dataDir); initErr != nil {
			fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Database initialization is incomplete; starting in maintenance mode: %v\n", initErr)
			databaseReady = false
		}
		cancelStartupInit()
	}
	// Initialize search engines
	engineMgr := engine.NewEngineManager(appConfig)
	engineMgr.InitializeEngines()

	// Set custom autocomplete terms from config (adds to built-in suggestions)
	if len(appConfig.Search.CustomTerms) > 0 {
		engine.SetCustomTerms(appConfig.Search.CustomTerms)
	}

	// Initialize services per AI.md specifications
	// SSL service (PART 15)
	sslSvc := ssl.NewSSLManager(appConfig, paths.Config)
	sslSvc.SetDatabase(store)
	if err := sslSvc.Initialize(); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" SSL service initialization failed: %v\n", err)
	}

	// GeoIP service (PART 19)
	geoipSvc := geoip.NewGeoIPService(appConfig)
	geoipSvc.SetLogger(logger)
	if err := geoipSvc.Initialize(); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" GeoIP service initialization failed: %v\n", err)
	}

	// Attach database-backed audit mirroring after database initialization.
	logger.SetAuditMirror(func(entry logging.AuditEntry) error {
		return migrationMgr.InsertAuditMirror(context.Background(), entry)
	})
	logger.ReportAuditChainIssue()
	for _, key := range appConfig.GeneratedSecretKeys {
		logger.Audit("config.secret_generated", "system", "system", "", "success", map[string]interface{}{"key_name": key})
	}
	// Route engine debug logging through the governed AppLogger/debug.log
	// pipeline (AI.md PART 11) instead of the package's stdlib log.Printf
	// fallback.
	engine.SetDebugLogger(logger)

	// Tor hidden service (PART 31) - auto-enabled if tor binary is found
	// Per PART 31: Also supports outbound network routing for engine queries
	// Pass paths.Data so NewTorService can append "tor" internally → {data_dir}/tor/
	torSvc := tor.NewTorService(paths.Data, logger)
	// Pass Tor config for outbound network settings
	torSvc.SetConfig(&appConfig.Server.Tor)
	// Pass config dir for torrc generation
	torSvc.SetConfigDir(filepath.Join(paths.Config, "tor"))
	// Pass log dir so Tor writes its notice log to {log_dir}/tor.log
	torSvc.SetLogDir(paths.Log)
	i2pSvc := i2p.NewService(appConfig.Server.I2P, paths.Config, paths.Data, paths.Log, logger)
	i2pCtx, cancelI2P := context.WithCancel(context.Background())
	defer cancelI2P()
	defer func() {
		if err := i2pSvc.Close(); err != nil {
			logger.Warn("I2P shutdown failed", map[string]interface{}{"error": err.Error()})
		}
	}()

	// Blocklist service (PART 11)
	blocklistSvc := blocklist.NewBlocklistService(appConfig)
	blocklistSvc.SetLogger(logger)
	if err := blocklistSvc.Initialize(); err != nil {
		logger.Warn("Failed to start blocklist service", map[string]interface{}{"error": err.Error()})
	}
	ipBlockDB := store
	if !databaseReady {
		ipBlockDB = nil
	}
	ipBlockSvc, err := ipblock.NewIPBlockService(context.Background(), ipBlockDB, appConfig.Server.Security.Allowlist, appConfig.Server.Security.BlockedIPs)
	if err != nil {
		return fmt.Errorf("initialize IP block service: %w", err)
	}

	// CVE service (PART 11)
	cveSvc := cve.NewCVEService(appConfig)
	cveSvc.SetLogger(logger)
	if err := cveSvc.Initialize(); err != nil {
		logger.Warn("Failed to start CVE service", map[string]interface{}{"error": err.Error()})
	}
	healthRegistry := health.NewRegistry()
	geoipSvc.RegisterHealthChecks(healthRegistry)
	blocklistSvc.RegisterHealthChecks(healthRegistry)
	cveSvc.RegisterHealthChecks(healthRegistry)
	healthRegistry.Refresh()

	// Initialize scheduler with database persistence per AI.md PART 18
	// Task state (run_count, fail_count, last_run) survives restarts
	sched := scheduler.NewSchedulerWithDB(migrationMgr.GetAppDatabase())
	sched.SetLogger(logger)
	var i2pHealthTask scheduler.TaskFunc
	if appConfig.Server.I2P.Enabled {
		i2pHealthTask = func(ctx context.Context) error {
			if err := i2pSvc.CheckHealth(ctx); err == nil {
				return nil
			}
			if err := i2pSvc.Restart(ctx); err != nil {
				return fmt.Errorf("I2P provider health check and restart: %w", err)
			}
			appConfig.Server.I2P.Address = i2pSvc.Address()
			return nil
		}
	}

	// Register all built-in tasks per AI.md PART 18
	go urlvar.RefreshPublicIP()
	var cacheWarmServer *server.Server
	torHealthTask := scheduler.TaskFunc(nil)
	if torSvc.IsAvailable() {
		torHealthTask = func(ctx context.Context) error {
			running := torSvc.IsRunning()
			if !running {
				if err := torSvc.Restart(ctx); err != nil {
					svcmetrics.SetTorState(torSvc.IsEnabled(), torSvc.IsRunning(),
						torSvc.GetStatus() == tor.TorServiceStatusConnected)
					return fmt.Errorf("restart unhealthy Tor service: %w", err)
				}
			}
			running = torSvc.IsRunning()
			circuit := torSvc.GetStatus() == tor.TorServiceStatusConnected
			svcmetrics.SetTorState(torSvc.IsEnabled(), running, circuit)
			if !running || !circuit {
				return fmt.Errorf("tor service is not connected after health check")
			}
			return nil
		}
	}
	serviceManager := svcmgr.NewServiceManager(appName, "", paths.Config, paths.Data)
	if err := sched.RegisterBuiltinTasks(scheduler.BuiltinTaskFuncs{
		SSLRenewal: func(ctx context.Context) error {
			// SSL certificate renewal check per PART 15
			if !appConfig.Server.SSL.Enabled {
				return nil
			}
			certInfo, certInfoErr := sslSvc.GetCertInfo()
			if certInfoErr == nil && cacheWarmServer != nil {
				cacheWarmServer.NotifySSLExpiring(certInfo.Domain, certInfo.DaysLeft, certInfo.NotAfter)
			}
			if sslSvc.NeedsRenewal() {
				if err := sslSvc.RenewCertificate(ctx); err != nil {
					return err
				}
			}
			return nil
		},
		GeoIPUpdate: func(ctx context.Context) error {
			// GeoIP database update per PART 19
			if appConfig.Runtime.TestMode {
				return nil
			}
			err := geoipSvc.Update(ctx)
			healthRegistry.Refresh()
			if err == nil && cacheWarmServer != nil {
				if warmErr := cacheWarmServer.WarmDatasetCache(ctx); warmErr != nil {
					logger.Warn("dataset cache warming failed after GeoIP update", map[string]interface{}{"error": warmErr.Error()})
				}
			}
			return err
		},
		BlocklistUpdate: func(ctx context.Context) error {
			// IP/domain blocklist update per PART 11
			err := blocklistSvc.Update(ctx)
			healthRegistry.Refresh()
			if err == nil && cacheWarmServer != nil {
				if warmErr := cacheWarmServer.WarmDatasetCache(ctx); warmErr != nil {
					logger.Warn("dataset cache warming failed after blocklist update", map[string]interface{}{"error": warmErr.Error()})
				}
			}
			return err
		},
		CVEUpdate: func(ctx context.Context) error {
			// CVE/security database update per PART 11
			err := cveSvc.Update(ctx)
			healthRegistry.Refresh()
			return err
		},
		HealthProbe: func(context.Context) error {
			healthRegistry.Refresh()
			return svcmetrics.RefreshOwnerTokenMetrics(store)
		},
		TokenCleanup: func(ctx context.Context) error {
			cleanupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			cleanupExpired := func(query, label string, cutoff any) (int64, error) {
				const batchSize = 500
				var total int64
				for {
					var batchCount int64
					err := store.Write(cleanupCtx, func(tx *sql.Tx) error {
						batchCount = 0
						result, err := tx.ExecContext(cleanupCtx, query, cutoff, batchSize)
						if err != nil {
							return fmt.Errorf("remove expired %s: %w", label, err)
						}
						batchCount, err = result.RowsAffected()
						if err != nil {
							return fmt.Errorf("count removed expired %s: %w", label, err)
						}
						return nil
					})
					if err != nil {
						return 0, err
					}
					total += batchCount
					if batchCount < batchSize {
						return total, nil
					}
					timer := time.NewTimer(10 * time.Millisecond)
					select {
					case <-cleanupCtx.Done():
						timer.Stop()
						return 0, cleanupCtx.Err()
					case <-timer.C:
					}
				}
			}
			removed, err := cleanupExpired(`DELETE FROM api_tokens WHERE id IN (
				SELECT id FROM api_tokens WHERE expires_at IS NOT NULL AND expires_at <= ? LIMIT ?
			)`, "API tokens", time.Now().Unix())
			if err != nil {
				return err
			}
			removedChallenges, err := cleanupExpired(`DELETE FROM captcha_challenges WHERE id IN (
				SELECT id FROM captcha_challenges WHERE expires_at <= ? LIMIT ?
			)`, "CAPTCHA challenges", time.Now())
			if err != nil {
				return err
			}
			removedViewNonces, err := cleanupExpired(`DELETE FROM token_view_nonces WHERE nonce IN (
				SELECT nonce FROM token_view_nonces WHERE expires_at <= ? LIMIT ?
			)`, "token view nonces", time.Now().Unix())
			if err != nil {
				return err
			}
			if removed > 0 {
				logger.Info("expired API tokens removed", map[string]interface{}{"count": removed})
			}
			if removedViewNonces > 0 {
				logger.Debug("expired token view nonces removed", map[string]interface{}{"count": removedViewNonces})
			}
			if removedChallenges > 0 {
				logger.Info("expired CAPTCHA challenges removed", map[string]interface{}{"count": removedChallenges})
			}
			idleDays := appConfig.Server.Tokens.IdlePurgeDays
			if idleDays > 0 {
				manager, err := apitoken.NewManager(store, appConfig.Server.Security.EncryptionKey)
				if err != nil {
					return fmt.Errorf("initialize idle owner purge: %w", err)
				}
				purged, err := manager.PurgeIdleOwners(cleanupCtx, idleDays)
				if err != nil {
					return fmt.Errorf("purge idle owners: %w", err)
				}
				if purged > 0 {
					logger.Info("idle owner identities purged", map[string]interface{}{"count": purged})
				}
			}
			return nil
		},
		IPBlockCleanup: func(ctx context.Context) error { return ipBlockSvc.CleanupExpired(ctx) },
		LogRotation: func(ctx context.Context) error {
			// Log rotation per AI.md PART 18: trigger log file reopen/rotation
			logger.Reopen()
			return nil
		},
		BackupDaily: func(ctx context.Context) error {
			// Daily backup per AI.md PART 18/21 (enabled by default, daily at 02:00)
			// Threads server.backup.retention into the full+daily-incremental backup pair.
			if appConfig.Server.Backup.PasswordUnreadable {
				return errors.New("backup.password_unreadable")
			}
			maint := maintenance.NewMaintenanceManager(paths.Config, paths.Data, version.GetVersion())
			configureMaintenanceDatabaseCache(maint, appConfig, paths.Data)
			maint.SetDatabase(store)
			maint.SetDiskThreshold(appConfig.Server.Maintenance.Cleanup.DiskThreshold)
			maint.SetLogger(logger)
			maint.SetLogger(logger)
			retention := appConfig.Server.Backup.Retention
			if err := maint.BackupDailyFull(maintenance.BackupOptions{
				Password:       appConfig.Server.Backup.EncryptionPassword,
				IncludeData:    true,
				MaxBackups:     retention.MaxBackups,
				KeepWeekly:     retention.KeepWeekly,
				KeepMonthly:    retention.KeepMonthly,
				KeepYearly:     retention.KeepYearly,
				MaxTotalSize:   retention.MaxTotalSize,
				ComplianceMode: appConfig.Server.Compliance.IsEnabled(),
			}); err != nil {
				return err
			}
			backups, err := maint.ListBackups()
			if err != nil {
				logger.Warn("could not read completed backup metadata", map[string]interface{}{"error": err.Error()})
				return nil
			}
			if len(backups) > 0 && cacheWarmServer != nil {
				cacheWarmServer.NotifyBackupComplete(backups[0].Filename, backups[0].SizeHuman)
			}
			return nil
		},
		BackupHourly: func(ctx context.Context) error {
			// Hourly incremental backup per AI.md PART 18/21 (disabled by default)
			if appConfig.Server.Backup.PasswordUnreadable {
				return errors.New("backup.password_unreadable")
			}
			maint := maintenance.NewMaintenanceManager(paths.Config, paths.Data, version.GetVersion())
			configureMaintenanceDatabaseCache(maint, appConfig, paths.Data)
			maint.SetDatabase(store)
			maint.SetDiskThreshold(appConfig.Server.Maintenance.Cleanup.DiskThreshold)
			maint.SetLogger(logger)
			if err := maint.BackupIncrementalWithPassword("", appConfig.Server.Backup.EncryptionPassword); err != nil {
				return err
			}
			backups, err := maint.ListBackups()
			if err != nil {
				logger.Warn("could not read completed backup metadata", map[string]interface{}{"error": err.Error()})
				return nil
			}
			if len(backups) > 0 && cacheWarmServer != nil {
				cacheWarmServer.NotifyBackupComplete(backups[0].Filename, backups[0].SizeHuman)
			}
			return nil
		},
		HealthcheckSelf: func(ctx context.Context) error {
			if err := store.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error { return db.PingContext(readCtx) }); err != nil {
				return fmt.Errorf("database health check failed: %w", err)
			}
			if !sched.IsRunning() {
				return fmt.Errorf("scheduler health check failed: scheduler is stopped")
			}
			listener, useTLS := httpListener, false
			if httpsListener != nil {
				listener, useTLS = httpsListener, true
			}
			if listener == nil {
				return fmt.Errorf("self health check has no bound HTTP listener")
			}
			return probeLocalHealthEndpoint(ctx, listener, useTLS, appConfig.Server.BaseURL)
		},
		TorHealth: torHealthTask,
		I2PHealth: i2pHealthTask,
		UpdateCheck: func(ctx context.Context) error {
			// Update check per AI.md PART 18/22 — daily at 06:00
			// Notify-only unless update.auto_install is true; honors update.defer_days
			maint := maintenance.NewMaintenanceManager(paths.Config, paths.Data, version.GetVersion())
			maint.SetBuildEpoch(buildEpoch())
			maint.SetDatabase(store)
			deferDays := appConfig.Server.Update.DeferDays
			info, err := maint.CheckUpdateContextWithDefer(ctx, deferDays)
			if err != nil {
				return fmt.Errorf("update check: %w", err)
			}
			if err := maint.RecordUpdateCheck(ctx, info, time.Now().UTC()); err != nil {
				return fmt.Errorf("persist update check: %w", err)
			}
			if !info.UpdateAvailable {
				return nil
			}
			claimed, claimErr := maint.ClaimUpdateAvailableNotification(ctx, info.LatestVersion)
			if claimErr != nil {
				return fmt.Errorf("claim update notification: %w", claimErr)
			}
			manualCommand := "vidveil --update yes"
			if runtime.GOOS == "windows" {
				manualCommand += " from an elevated prompt"
			} else if !startedElevated && serviceManager.SystemServiceInstalled() {
				manualCommand = "sudo " + manualCommand
			}
			if claimed {
				if cacheWarmServer != nil {
					cacheWarmServer.NotifyUpdateAvailable(info.CurrentVersion, info.LatestVersion, maint.GetUpdateBranch(), manualCommand)
				}
				logger.Warn("update available", map[string]interface{}{
					"current": info.CurrentVersion,
					"latest":  info.LatestVersion,
					"url":     info.ReleaseURL,
				})
			}
			// Auto-install only when explicitly configured
			if appConfig.Server.Update.AutoInstall {
				if !startedElevated || runtime.GOOS == "windows" {
					maint.RecordUpdateSkipped(info.LatestVersion, "not_elevated")
					logger.Info("update install skipped; use the manual update command", map[string]interface{}{"version": info.LatestVersion, "command": manualCommand})
					return nil
				}
				if err := maint.StageUpdateContext(ctx, info.LatestVersion, info.DownloadURL); err != nil {
					return err
				}
				if !serviceManager.SupportsUpdateRestart() {
					if cacheWarmServer != nil {
						cacheWarmServer.NotifyUpdateStaged(info.LatestVersion)
					}
					logger.Info("update staged; manual service restart required", map[string]interface{}{"version": info.LatestVersion})
					return nil
				}
				logger.Info("update staged; requesting supervised restart", map[string]interface{}{"version": info.LatestVersion})
				signalpkg.RequestUpdateRestart()
			}
			return nil
		},
		KeyserverRetry: func(ctx context.Context) error {
			return pgpKeyserverRetry(ctx, paths.Config, paths.Data)
		},
		PublicIPRefresh: func(context.Context) error {
			urlvar.RefreshPublicIP()
			return nil
		},
	}); err != nil {
		logger.Error("failed to register built-in scheduler tasks", map[string]interface{}{"error": err.Error()})
		return fmt.Errorf("register built-in scheduler tasks: %w", err)
	}
	// Set Tor provider for engine manager per PART 31
	// This enables Tor outbound network for anonymized engine queries when UseNetwork is true
	engineMgr.SetTorProvider(torSvc)
	defer func() { _ = torSvc.Stop() }()

	// Load scheduler history from database per AI.md PART 18
	if err := sched.LoadHistoryFromDB(100); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Failed to load scheduler history: %v\n", err)
	}

	// Create server with migration manager, scheduler, and logger per AI.md PART 11
	srv := server.NewServer(appConfig, configDir, dataDir, engineMgr, migrationMgr, sched, logger)
	cacheWarmServer = srv
	if !databaseReady {
		now := time.Now().UTC()
		retryInterval, parseErr := time.ParseDuration(appConfig.Server.Maintenance.SelfHealing.RetryInterval)
		if parseErr != nil || retryInterval <= 0 {
			retryInterval = maintenance.MaintenanceRetryInterval
		}
		status := maintenance.MaintenanceStatus{
			Reason: "database_connection", Message: "The server cannot connect to its database. It is read-only while recovery is attempted.",
			Since: now, SelfHealing: maintenance.SelfHealingAttemptStatus(0, appConfig.Server.Maintenance.SelfHealing.MaxAttempts, now, now.Add(retryInterval)),
		}
		srv.SetMaintenanceStatus(&status)
		if err := maintenance.WriteMaintenanceStatus(dataDir, status); err != nil {
			logger.Warn("could not persist initial database maintenance status", map[string]interface{}{"error": err.Error()})
		}
		if err := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion()).SetMaintenanceMode(true); err != nil {
			logger.Warn("could not persist initial maintenance mode", map[string]interface{}{"error": err.Error()})
		}
	}
	applySchedulerConfig(sched, appConfig, logger)
	if err := sched.RecoverInterruptedTasks(); err != nil {
		logger.Warn("scheduler startup recovery failed", map[string]interface{}{"error": err.Error()})
	}
	if len(sub) >= 2 && sub[0] == "--maintenance" && sub[1] == "scheduler" {
		requestExit(handleSchedulerCommand(sched, sub[2:], appConfig, configPath, logger))
	}
	serveTorProxy := func(listener net.Listener) {
		if listener == nil {
			return
		}
		go func() {
			if err := srv.ServeOn(listener); err != nil && err != http.ErrServerClosed && !errors.Is(err, net.ErrClosed) {
				logger.Warn("Tor proxy listener failed", map[string]interface{}{"error": err.Error()})
			}
		}()
	}

	// Set Tor service for handlers per AI.md PART 31
	srv.SetTorService(torSvc)
	srv.SetI2PService(i2pSvc)
	srv.SetHealthRegistry(healthRegistry)

	// Wire the internal loopback-only Tor control channel used by the
	// `{project_name} tor ...` CLI subcommand per AI.md PART 31
	srv.SetTorControl(torSvc)

	// Set GeoIP service for content restriction checks and country blocking per AI.md PART 19
	srv.SetGeoIPService(geoipSvc)

	// Set blocklist service for IP/domain blocklist middleware per AI.md PART 11
	srv.SetBlocklistService(blocklistSvc)
	if err := srv.WarmDatasetCache(context.Background()); err != nil {
		logger.Warn("initial dataset cache warming failed", map[string]interface{}{"error": err.Error()})
	}
	srv.SetIPBlockService(ipBlockSvc)
	updateManager.SetLogger(logger)
	if runtime.GOOS != "windows" && startedElevated {
		recovery, recoveryErr := updateManager.RecoverPendingUpdate(updateAttempt)
		if recoveryErr != nil {
			srv.NotifyUpdateFailure("unknown", "unknown", "recovery", "pending update recovery failed; the backup was retained for manual recovery")
			return fmt.Errorf("recover pending update: %w", recoveryErr)
		}
		if recovery != nil && recovery.Installed {
			srv.NotifyUpdateInstalled(recovery.PreviousVersion, recovery.AttemptedVersion)
		}
		if recovery != nil && recovery.RolledBack {
			srv.NotifyUpdateFailure(recovery.PreviousVersion, recovery.AttemptedVersion, recovery.FailureStage, recovery.Reason)
			if err := updateManager.RestartAfterUpdate(); err != nil {
				return fmt.Errorf("restart restored update binary: %w", err)
			}
			return fmt.Errorf("restored previous update binary; restart did not replace this process")
		}
		if startedElevated {
			if err := updateManager.ApplyStagedUpdateContext(ctx); err != nil {
				cleanupErr := updateManager.FailStagedUpdate(err)
				updateErr := errors.Join(err, cleanupErr)
				currentExecutable, resolveErr := os.Executable()
				if resolveErr == nil && startedElevated {
					currentExecutable, resolveErr = filepath.EvalSymlinks(currentExecutable)
				}
				pending, pendingErr := false, resolveErr
				if pendingErr == nil {
					pending, pendingErr = maintenance.PendingUpdateArtifactPresent(currentExecutable)
				}
				if pendingErr != nil || pending {
					srv.NotifyUpdateFailure("unknown", "unknown", "replacement", "the verified replacement is pending recovery; the service will stop and recover on its next start")
					return errors.Join(updateErr, pendingErr)
				}
				srv.NotifyUpdateFailure(version.GetVersion(), "unknown", "verification", "the update could not be verified or installed; the current version remains active")
				logger.Error("staged update could not be installed; continuing with current binary", map[string]interface{}{"error": updateErr.Error()})
			}
		}
	}

	// Wire SSL manager for HTTPS serving and ACME challenges per AI.md PART 15
	srv.SetSSLManager(sslSvc)

	// Start the scheduler only after server handlers and failure notifications
	// are wired, so startup catch-up runs cannot miss their configured channels.
	logger.Info("starting scheduler", map[string]interface{}{"registered_tasks": registeredSchedulerTaskIDs(sched)})
	sched.Start(context.Background())
	if !cveSvc.HasData() || !cveSvc.HasFreshTrivyData() {
		if err := sched.RunTaskNow("cve_update"); err != nil {
			logger.Warn("initial NVD update could not be queued", map[string]interface{}{"error": err.Error()})
		}
	}
	if blocklistSvc.NeedsInitialUpdate() {
		if err := sched.RunTaskNow("blocklist_update"); err != nil {
			logger.Warn("initial blocklist update could not be queued", map[string]interface{}{"error": err.Error()})
		}
	}
	healthRegistry.Refresh()
	defer sched.Stop()

	// Register the process-wide active config for the Output Sanitization
	// Pipeline (AI.md PART 11 stage 5) — packages outside the request path
	// use config.IsProductionMode() instead of threading a config pointer
	// through every handler. The watcher below mutates this same pointer
	// in place on hot-reload, so this call is only needed once.
	config.SetCurrent(appConfig)

	// Start live config watcher per AI.md PART 8 NON-NEGOTIABLE
	configWatcher := config.NewWatcher(configPath, appConfig)
	var torConfigMu sync.Mutex
	var torRestartMu sync.Mutex
	var i2pConfigMu sync.Mutex
	var smtpConfigMu sync.Mutex
	lastSMTPHost, lastSMTPPort, lastSMTPMode, _ := email.ResolveSMTPSettings(appConfig.Server.Notifications.Email.SMTP.Host, appConfig.Server.Notifications.Email.SMTP.Port, appConfig.Server.Notifications.Email.SMTP.TLS)
	lastTorConfig := appConfig.Server.Tor
	lastI2PConfig := appConfig.Server.I2P
	lastOperatorToken := appConfig.Server.Token
	torStartupComplete := make(chan struct{})
	i2pStartupComplete := make(chan struct{})
	torStartAttempted := false
	configWatcher.OnReload(func(newCfg *config.AppConfig) {
		defer srv.RefreshHealthSnapshot()
		srv.RefreshActiveRequestLimit()
		if err := logger.ReloadRemoteSinks(newCfg); err != nil {
			logger.Warn("remote log sink reload failed", map[string]interface{}{"error": err.Error()})
		}
		applySchedulerConfig(sched, newCfg, logger)
		if err := ipBlockSvc.SetConfig(newCfg.Server.Security.Allowlist, newCfg.Server.Security.BlockedIPs); err != nil {
			logger.Warn("IP block config reload could not release allowlisted blocks", map[string]interface{}{"error": err.Error()})
		}
		if err := blocklistSvc.ReloadConfig(newCfg, healthRegistry); err != nil {
			logger.Warn("blocklist config reload failed", map[string]interface{}{"error": err.Error()})
		}
		smtpConfigMu.Lock()
		reloadedSMTPHost, reloadedSMTPPort, reloadedSMTPMode, smtpWarnings := email.ResolveSMTPSettings(newCfg.Server.Notifications.Email.SMTP.Host, newCfg.Server.Notifications.Email.SMTP.Port, newCfg.Server.Notifications.Email.SMTP.TLS)
		for _, warning := range smtpWarnings {
			logger.Warn(warning, nil)
		}
		if reloadedSMTPHost == "" {
			reloadedSMTPHost, reloadedSMTPPort = email.AutodetectSMTP(email.SMTPAutodetectHosts(config.GetFQDN()), nil)
		}
		srv.SetRuntimeSMTP(reloadedSMTPHost, reloadedSMTPPort)
		smtpConfigChanged := reloadedSMTPHost != lastSMTPHost || reloadedSMTPPort != lastSMTPPort || reloadedSMTPMode != lastSMTPMode
		lastSMTPHost, lastSMTPPort, lastSMTPMode = reloadedSMTPHost, reloadedSMTPPort, reloadedSMTPMode
		if reloadedSMTPHost == "" {
			srv.SetEmailTransportAvailable(false)
			logger.Warn("email.configured=false; no SMTP server is available", nil)
		} else if err := email.TestSMTPConfigMode(reloadedSMTPHost, reloadedSMTPPort, reloadedSMTPMode); err != nil {
			srv.SetEmailTransportAvailable(false)
			logger.Warn("smtp connection test failed after configuration reload; email features disabled", map[string]interface{}{"host": reloadedSMTPHost, "port": reloadedSMTPPort, "error": err.Error()})
		} else {
			srv.SetEmailTransportAvailable(true)
		}
		if smtpConfigChanged && email.SMTPTLSVerificationSkipped(reloadedSMTPHost) && reloadedSMTPMode != "none" {
			logger.Info("SMTP host "+reloadedSMTPHost+" is a private address: TLS certificate verification skipped", nil)
		}
		smtpConfigMu.Unlock()
		torConfigMu.Lock()
		operatorTokenChanged := lastOperatorToken != newCfg.Server.Token
		lastOperatorToken = newCfg.Server.Token
		torChanged := !reflect.DeepEqual(lastTorConfig, newCfg.Server.Tor)
		lastTorConfig = newCfg.Server.Tor
		torConfigMu.Unlock()
		i2pConfigMu.Lock()
		i2pChanged := !reflect.DeepEqual(lastI2PConfig, newCfg.Server.I2P)
		lastI2PConfig = newCfg.Server.I2P
		i2pConfigMu.Unlock()
		if torChanged {
			go func() {
				<-torStartupComplete
				if !torStartAttempted {
					return
				}
				torRestartMu.Lock()
				defer torRestartMu.Unlock()
				if err := torSvc.Restart(context.Background()); err != nil {
					logger.Warn("Tor restart after configuration reload failed", map[string]interface{}{"error": err.Error()})
					return
				}
				svcmetrics.SetTorState(torSvc.IsEnabled(), torSvc.IsRunning(),
					torSvc.GetStatus() == tor.TorServiceStatusConnected)
				serveTorProxy(torSvc.GetProxyListener())
			}()
		}
		if i2pChanged {
			reloadedI2PConfig := newCfg.Server.I2P
			go func() {
				<-i2pStartupComplete
				oldListener := i2pSvc.Listener()
				if err := i2pSvc.UpdateConfig(context.Background(), reloadedI2PConfig); err != nil {
					logger.Warn("I2P restart after configuration reload failed", map[string]interface{}{"error": err.Error()})
					return
				}
				appConfig.Server.I2P.Address = i2pSvc.Address()
				newListener := i2pSvc.Listener()
				if oldListener == nil && newListener != nil {
					if err := srv.ServeOn(newListener); err != nil && err != http.ErrServerClosed {
						logger.Warn("I2P backend listener failed after configuration reload", map[string]interface{}{"error": err.Error()})
					}
				}
			}()
		}
		if operatorTokenChanged {
			if err := srv.RotateCSRFSecretAfterOperatorTokenChange(context.Background()); err != nil {
				logger.Warn("CSRF secret rotation after operator token regeneration failed", map[string]interface{}{"error": err.Error()})
			}
		}
		// Config has been reloaded - the shared appConfig pointer is already updated
		// Refresh token-auth state so server.token changes take effect immediately.
		srv.RefreshOperatorTokenHash()
		srv.RefreshEncryptionKey(newCfg.Server.Security.EncryptionKey)
		go func() {
			if err := srv.RefreshBrandingImages(context.Background()); err != nil {
				logger.Warn("branding image refresh after config reload failed", nil)
			}
		}()
	})
	configWatcher.Start()
	defer configWatcher.Stop()

	// Re-apply ownership immediately before dropping privileges per AI.md PART 23
	// step 8c — catches files created since the initial EnsureSystemUser call
	// above (step 15's database file, downloaded GeoIP databases), which the
	// earlier one-time chown could not have covered since they did not exist yet.
	if !testMode && system.IsRunningAsRoot() {
		if _, _, err := system.EnsureSystemUserWithBackupDir(appName, dirsToOwn, paths.Backup); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to re-apply ownership before privilege drop: %v\n", err)
			requestExit(1)
		}
	}
	for _, listener := range []struct {
		port   string
		target *net.Listener
	}{{httpPort, &httpListener}, {httpsPort, &httpsListener}} {
		if listener.port == "" || *listener.target != nil {
			continue
		}
		addr := net.JoinHostPort(strings.Trim(appConfig.Server.Address, "[]"), listener.port)
		*listener.target, err = netutil.ListenTCP(addr)
		if err != nil {
			logger.Error("listener bind failed", map[string]interface{}{"address": addr, "error": err.Error()})
		}
	}
	if httpListener == nil && httpsListener == nil {
		return errors.New("no configured HTTP listener could be bound")
	}
	if httpsListener != nil {
		primaryPort, primaryIsHTTPS = httpsPort, true
	} else {
		primaryPort, primaryIsHTTPS = httpPort, false
	}
	if appConfig.Server.I2P.Enabled {
		go func() {
			defer close(i2pStartupComplete)
			var startErr error
			for attempt, delay := range [...]time.Duration{0, 30 * time.Second, 60 * time.Second, 120 * time.Second} {
				if attempt > 0 {
					if startErr == nil || i2pSvc.State() != "error" || !strings.Contains(startErr.Error(), "i2pd SAM startup timed out") {
						break
					}
					timer := time.NewTimer(delay)
					select {
					case <-i2pCtx.Done():
						if !timer.Stop() {
							<-timer.C
						}
						return
					case <-timer.C:
					}
				}
				startErr = i2pSvc.Start(i2pCtx)
				if startErr == nil {
					break
				}
				logger.Warn("I2P eepsite startup attempt failed", map[string]interface{}{"attempt": attempt + 1, "error": startErr.Error()})
			}
			if startErr != nil {
				if i2pCtx.Err() == nil {
					logger.Warn("I2P eepsite unavailable", map[string]interface{}{"error": startErr.Error()})
				}
				return
			}
			appConfig.Server.I2P.Address = i2pSvc.Address()
			logger.Info("I2P eepsite started", map[string]interface{}{"address": i2pSvc.Address(), "provider": i2pSvc.Provider()})
			if listener := i2pSvc.Listener(); listener != nil {
				if err := srv.ServeOn(listener); err != nil && err != http.ErrServerClosed {
					logger.Warn("I2P backend listener stopped", map[string]interface{}{"error": err.Error()})
				}
			}
		}()
	} else {
		close(i2pStartupComplete)
	}

	// Start Tor hidden service per PART 31 (in background to not block HTTP server).
	// Auto-enabled if tor binary is installed - no enable flag needed.
	// Per PART 31: torrc declares HiddenServiceDir/HiddenServicePort 80 pointing at a
	// dedicated loopback PROXY-protocol listener (torSvc.GetProxyListener()), not the
	// public HTTP listener directly — HiddenServiceExportCircuitID haproxy prepends a
	// PROXY protocol v1 header to each backend connection, which that listener parses.
	// Started only after privilege drop above so its directory/key ownership
	// (self-chowned to os.Getuid()/os.Getgid() inside torSvc.Start) always
	// targets the final, stable process uid — starting it earlier raced the
	// drop and intermittently left root-owned files the dropped process
	// could not write to.
	if !testMode {
		go func() {
			defer close(torStartupComplete)
			torCtx := context.Background()
			// Parse server port from config — Tor forwards .onion traffic to the local
			// serving port. Per AI.md PART 15 overlays prefer the HTTP port; fall back to
			// the HTTPS port in HTTPS-only mode. Handles dual "80,443" without a parse error.
			torHTTPPort, torHTTPSPort := config.ParsePorts(appConfig.Server.Port, appConfig.Server.SSL.Enabled)
			torTargetPort := torHTTPPort
			if torTargetPort == "" {
				torTargetPort = torHTTPSPort
			}
			serverPort, portErr := strconv.Atoi(torTargetPort)
			if portErr != nil {
				fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Tor hidden service: invalid target port %q: %v\n", torTargetPort, portErr)
				return
			}
			torStartAttempted = true
			if err := torSvc.Start(torCtx, serverPort); err != nil {
				// PART 31: Tor errors are WARN level, server continues without Tor
				fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Tor hidden service: %v\n", err)
				// Publish the PART 20 gauges immediately rather than waiting for the
				// first tor_health run ten minutes later.
				svcmetrics.SetTorState(false, false, false)
			} else {
				svcmetrics.SetTorState(torSvc.IsEnabled(), torSvc.IsRunning(),
					torSvc.GetStatus() == tor.TorServiceStatusConnected)
				// Wire resolved onion address back to config so PART 12 Tor request
				// detection (urlvars.isTorRequest) can match the Host header.
				if addr := torSvc.GetOnionAddress(); addr != "" {
					appConfig.Server.Tor.OnionAddress = addr
				}
				if torSvc.UseNetworkEnabled() && torSvc.OutboundEnabled() {
					fmt.Println("[INFO] Tor outbound network enabled - engine queries are anonymized")
				}
				// Serve the same handler chain on the dedicated loopback PROXY-protocol
				// listener that torrc's HiddenServicePort 80 forwards .onion traffic to.
				serveTorProxy(torSvc.GetProxyListener())
			}
		}()
	} else {
		close(torStartupComplete)
	}

	// Start server goroutine — serves on the pre-bound listener.
	signalReady := make(chan struct{})
	serverErrors := make(chan error, 1)
	go func() {
		serverReady := make([]<-chan struct{}, 0, 2)
		startServing := func(listener net.Listener, serve func(net.Listener) error, label string) {
			if listener == nil {
				return
			}
			ready := make(chan struct{})
			serverReady = append(serverReady, ready)
			notifyingListener := &acceptNotifyingListener{Listener: listener, ready: ready}
			go func() {
				if err := serve(notifyingListener); err != nil && err != http.ErrServerClosed && !errors.Is(err, net.ErrClosed) {
					serverErrors <- fmt.Errorf("%s: %w", label, err)
				}
			}()
		}
		if httpListener != nil && httpsListener != nil {
			startServing(httpListener, func(listener net.Listener) error { return srv.ServeHTTPRedirectOn(listener, httpsPort) }, "HTTP redirect server")
		} else {
			startServing(httpListener, srv.ServeOn, "HTTP server")
		}
		startServing(httpsListener, srv.ServeTLSOn, "HTTPS server")
		for _, ready := range serverReady {
			select {
			case <-ready:
			case err := <-serverErrors:
				serverErrors <- err
				return
			case <-time.After(5 * time.Second):
				serverErrors <- errors.New("HTTP listener did not begin accepting connections within 5 seconds")
				return
			}
		}
		if loadedServerConfig != nil && loadedServerConfig.Runtime.Ready != nil {
			select {
			case <-loadedServerConfig.Runtime.Ready:
			default:
				close(loadedServerConfig.Runtime.Ready)
			}
		}
		select {
		case <-signalReady:
		case <-ctx.Done():
			return
		}

		// Per AI.md PART 8: Display Rules
		// - Never show: 0.0.0.0, 127.0.0.1, localhost
		// - Show only: One address, the most relevant
		displayAddr := getDisplayAddress(appConfig, primaryPort)

		// Check SMTP status per AI.md PART 17
		// enabled is determined by SMTP connectivity, not a manual toggle
		smtpInfo := ""
		smtpHost := appConfig.Server.Notifications.Email.SMTP.Host
		smtpPort := appConfig.Server.Notifications.Email.SMTP.Port
		smtpHost, smtpPort, smtpTLSMode, smtpWarnings := email.ResolveSMTPSettings(smtpHost, smtpPort, appConfig.Server.Notifications.Email.SMTP.TLS)
		for _, warning := range smtpWarnings {
			logger.Warn(warning, nil)
		}
		if smtpHost != "" && smtpPort > 0 {
			// Per PART 17: Test configured SMTP on every startup
			if err := email.TestSMTPConfigMode(smtpHost, smtpPort, smtpTLSMode); err == nil {
				smtpInfo = startupSMTPAddress(smtpHost, smtpPort)
				srv.SetEmailTransportAvailable(true)
			} else {
				// Per PART 17: On failure disable email, log a warning, keep running, retry next startup
				srv.SetEmailTransportAvailable(false)
				logger.Warn("smtp connection test failed, email features disabled until next startup", map[string]interface{}{
					"host":  smtpHost,
					"port":  smtpPort,
					"error": err.Error(),
				})
			}
		} else {
			// Auto-detect a transient relay when no host is configured.
			detectedHost, detectedPort := email.AutodetectSMTP(email.SMTPAutodetectHosts(config.GetFQDN()), nil)
			if detectedHost != "" && detectedPort > 0 {
				smtpHost = detectedHost
				smtpInfo = startupSMTPAddress(detectedHost, detectedPort)
				srv.SetRuntimeSMTP(detectedHost, detectedPort)
				srv.SetEmailTransportAvailable(true)
			}
		}
		if smtpHost == "" {
			srv.SetEmailTransportAvailable(false)
			logger.Warn("email.configured=false; no SMTP server is available", nil)
		}
		if smtpHost != "" && email.SMTPTLSVerificationSkipped(smtpHost) && smtpTLSMode != "none" {
			logger.Info("SMTP host "+smtpHost+" is a private address: TLS certificate verification skipped", nil)
		}

		// Build URL per AI.md PART 8 / PART 15:
		// - NEVER show localhost, 127.0.0.1, 0.0.0.0
		// - Show only one address, the most relevant (the primary listener)
		// - Strip :80 and :443 from URLs
		proto := "http"
		if primaryIsHTTPS {
			proto = "https"
		}
		displayURL := ""
		if displayAddr != "" {
			displayURL = proto + "://" + displayAddr
			if primaryPort == "80" || primaryPort == "443" {
				displayURL = proto + "://" + config.GetDisplayHost(appConfig)
			}
			displayURL = appendConfiguredBaseURL(displayURL, appConfig.Server.BaseURL)
		} else {
			logger.Warn("public host unresolved; omitting startup URL", nil)
		}

		// Print the responsive startup banner after resolving every public address.
		onionAddress, i2pAddress := waitForOverlayAddresses(torSvc, i2pSvc, torStartupComplete, i2pStartupComplete)
		setupToken := ""
		if appConfig.GeneratedServerToken {
			setupToken = appConfig.Server.Token
		}
		serverbanner.PrintServerStartupBanner(serverbanner.ServerBannerInfo{
			AppName:         "VidVeil",
			Version:         version.GetVersion(),
			AppMode:         mode.AppModeString(),
			StartupDatetime: formatServerStartupTime(time.Now()),
			URLs:            startupBannerURLs(displayURL),
			OnionURL:        startupOverlayURL(onionAddress),
			I2PURL:          startupOverlayURL(i2pAddress),
			SMTPAddress:     smtpInfo,
			AdminToken:      setupToken,
			Lang:            langFlag,
		})

		if updateReadiness != nil {
			readyListener := httpListener
			useTLS := false
			if httpsListener != nil {
				readyListener = httpsListener
				useTLS = true
			}
			if err := waitForLocalUpdateReadiness(readyListener, useTLS, maintenance.UpdateReadinessTimeout); err != nil {
				serverErrors <- fmt.Errorf("update candidate readiness: %w", err)
				return
			}
			if err := updateReadiness.MarkReady(); err != nil {
				serverErrors <- fmt.Errorf("mark update candidate ready: %w", err)
				return
			}
		}
		srv.NotifyLifecycle(false, "")
	}()

	// Register signals after the listeners begin accepting and before the banner,
	// matching AI.md PART 8 startup steps 18–20.
	signalpkg.SetLogReopenFunc(func() { logger.Reopen() })
	signalpkg.SetStatusDumpFunc(func() {
		fmt.Fprintf(os.Stderr, "[STATUS] Server running on %s\n", net.JoinHostPort(strings.Trim(appConfig.Server.Address, "[]"), appConfig.Server.Port))
		fmt.Fprintf(os.Stderr, "[STATUS] Mode: %s, Debug: %v\n", appConfig.Server.Mode, mode.IsDebugEnabled())
		fmt.Fprintf(os.Stderr, "[STATUS] Uptime: %v\n", time.Since(startTime))
	})
	signalContext, cancelSignalWait := context.WithCancel(ctx)
	defer cancelSignalWait()
	shutdownSignal := make(chan os.Signal, 1)
	go func() {
		shutdownSignal <- signalpkg.WaitForShutdown(signalContext)
	}()
	close(signalReady)

	// DB health monitor — auto-enters/exits maintenance mode per AI.md PART 5/6.
	// Maintenance mode triggers ONLY for DB connection failure or file-write failure.
	// Self-heals continuously (retry every 30s) — no human intervention required.
	maintMgr := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion())
	maintMgr.SetDatabase(store)
	databaseInitialized := databaseReady
	if !testMode {
		go func() {
			healInterval, parseErr := time.ParseDuration(appConfig.Server.Maintenance.SelfHealing.RetryInterval)
			if parseErr != nil || healInterval <= 0 {
				healInterval = maintenance.MaintenanceRetryInterval
			}
			inMaintenance := false
			recoveredAfterRestart := false
			var maintenanceSince time.Time
			var healingAttempts uint64
			if persisted, active := maintenance.ReadMaintenanceStatus(dataDir); active && persisted != nil && (persisted.Reason == "database_connection" || persisted.Reason == "file_write") {
				inMaintenance = true
				recoveredAfterRestart = databaseReady
				maintenanceSince = persisted.Since
			}
			for {
				if ctx.Err() != nil {
					return
				}
				// Probe database access with the PART 13 retry schedule and verify
				// that the data directory can durably create and remove a file.
				dbErr := pingDatabaseForRecovery(store)
				if dbErr == nil && !databaseInitialized {
					initCtx, cancelInit := context.WithTimeout(ctx, 5*time.Minute)
					if initErr := initializeRecoveredDatabase(initCtx, migrationMgr, appConfig, configPath, configDir, dataDir); initErr != nil {
						dbErr = initErr
					} else if initCtx.Err() != nil {
						dbErr = initCtx.Err()
					} else if initErr := ipBlockSvc.SetDatabase(initCtx, store); initErr != nil {
						dbErr = initErr
					} else if refreshErr := srv.RefreshDatabaseDependencies(); refreshErr != nil {
						dbErr = refreshErr
					} else {
						databaseInitialized = true
					}
					cancelInit()
				}
				writeErr := probeDataDirectoryWrite(paths.Data)
				unhealthy := dbErr != nil || writeErr != nil

				if unhealthy && !inMaintenance {
					// Auto-enter maintenance mode
					if enterErr := maintMgr.SetMaintenanceMode(true); enterErr != nil {
						fmt.Fprintf(os.Stderr, "[WARN] Unable to persist maintenance mode: %v\n", enterErr)
					}
					inMaintenance = true
					maintenanceSince = time.Now().UTC()
					healingAttempts = 0
					srv.NotifyMaintenance(true, "database_connection or file_write", 0)
					if dbErr != nil {
						fmt.Fprintf(os.Stderr, "[WARN] DB unavailable (%v) — entering maintenance mode; retrying every %s\n", dbErr, healInterval)
					} else {
						fmt.Fprintf(os.Stderr, "[WARN] File-write failure (%v) — entering maintenance mode; retrying every %s\n", writeErr, healInterval)
					}
				}
				if unhealthy && inMaintenance {
					healingAttempts++
					lastAttempt := time.Now().UTC()
					nextAttempt := lastAttempt.Add(healInterval)
					if total, free, diskErr := maintenance.DiskSpace(paths.Data); diskErr == nil && total > 0 {
						usedPercent := int((total - free) * 100 / total)
						if usedPercent >= appConfig.Server.Maintenance.Cleanup.DiskThreshold {
							retention := appConfig.Server.Backup.Retention
							freed, cleanupErr := maintMgr.CleanupDiskPressure(retention, paths.Log, appConfig.Server.Maintenance.Cleanup.LogRetentionDays)
							if cleanupErr != nil {
								logger.Warn("maintenance disk cleanup failed", map[string]interface{}{"error": cleanupErr.Error(), "used_percent": usedPercent})
							} else {
								logger.Info("maintenance disk cleanup completed", map[string]interface{}{"bytes_freed": freed, "used_percent": usedPercent})
							}
						}
					}
					reason := "file_write"
					message := "The server cannot write to its data directory. It is read-only while recovery is attempted."
					if dbErr != nil {
						reason = "database_connection"
						message = "The server cannot connect to its database. It is read-only while recovery is attempted."
					}
					selfHealing := maintenance.SelfHealingAttemptStatus(healingAttempts, appConfig.Server.Maintenance.SelfHealing.MaxAttempts, lastAttempt, nextAttempt)
					status := maintenance.MaintenanceStatus{
						Reason: reason, Message: message, Diagnostic: maintenanceDiagnostic(dbErr, writeErr), Since: maintenanceSince,
						SelfHealing: selfHealing,
					}
					if statusErr := maintenance.WriteMaintenanceStatus(dataDir, status); statusErr != nil {
						fmt.Fprintf(os.Stderr, "[WARN] Unable to persist maintenance recovery status: %v\n", statusErr)
					}
					srv.SetMaintenanceStatus(&status)
					if selfHealing.Exhausted {
						logger.Audit("server.self_healing_exhausted", "system", "system", "", "failure", map[string]interface{}{"reason": reason, "attempts": healingAttempts})
						srv.NotifySelfHealingExhausted(reason, healingAttempts)
						return
					}
				} else if !unhealthy && inMaintenance {
					// Self-heal: condition cleared, exit maintenance mode
					if exitErr := maintMgr.SetMaintenanceMode(false); exitErr == nil {
						inMaintenance = false
						srv.SetMaintenanceStatus(nil)
						recoveryCause := "self_healing"
						if recoveredAfterRestart {
							recoveryCause = "operator_restart"
						}
						srv.NotifyMaintenance(false, recoveryCause, time.Since(maintenanceSince))
						fmt.Println("[INFO] Health restored — exiting maintenance mode")
					}
				}

				select {
				case <-ctx.Done():
					return
				case <-time.After(healInterval):
				}
			}
		}()
	}

	// Wait for shutdown signal per AI.md PART 8
	// Handles: SIGTERM(15), SIGINT(2), SIGQUIT(3), SIGRTMIN+3(37)
	// Ignores: SIGHUP(1) - config auto-reloads via file watcher
	var sig os.Signal
	select {
	case sig = <-shutdownSignal:
	case serverErr := <-serverErrors:
		cancelI2P()
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelShutdown()
		if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil {
			return errors.Join(serverErr, fmt.Errorf("server shutdown: %w", shutdownErr))
		}
		return serverErr
	}
	fmt.Printf("\n%s Received %v, shutting down gracefully...\n", terminal.StopIcon(), sig)
	signalpkg.BeginShutdown()
	cancelI2P()

	// Graceful shutdown with timeout (30 seconds per AI.md PART 8)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := srv.Shutdown(ctx); err != nil {
		return fmt.Errorf("server shutdown: %w", err)
	}
	shutdownReason := "signal"
	if signalpkg.IsUpdateRestart(sig) {
		shutdownReason = "update restart"
	}
	srv.NotifyLifecycle(true, shutdownReason)
	if signalpkg.IsUpdateRestart(sig) {
		return errStagedUpdateRestart
	}

	fmt.Printf("%s Server stopped\n", terminal.StatusIcon(true))
	return nil
}

func printHelp() {
	// Per AI.md PART 8: Exact --help output format with " - " separator
	binaryName := filepath.Base(os.Args[0])
	fmt.Printf(`%s %s - Privacy-respecting adult video meta search engine

Usage:
  %s [flags]

Information:
-h, --help                             - Show help (--help for any command shows its help)
-v, --version                          - Show version
--status                               - Show server status and health

Shell Integration:
--shell completions [SHELL]            - Print shell completions
--shell init [SHELL]                   - Print shell init command
--shell help                           - Show shell help

Server Configuration:
--mode {production|development|debug}  - Application mode (default: production)
--config DIR                           - Config directory
--data DIR                             - Data directory
--cache DIR                            - Cache directory
--log DIR                              - Log directory
--backup DIR                           - Backup directory
--pid FILE                             - PID file path
--address ADDR                         - Listen address (default: [::], dual-stack; IPv4-only fallback if IPv6 is unavailable)
--port PORT                            - Listen port (default: random 64xxx, 80 in container)
--baseurl PATH                         - URL path prefix (default: /)
--daemon                               - Run as daemon (detach from terminal)
--debug                                - Enable debug mode
--i2p                                  - Enable the optional I2P eepsite
--color {auto|yes|no}                  - Color output (default: auto)
--lang CODE                            - Language for output (default: auto)

Service Management:
--service CMD                          - Service management (run --service help for details)
--maintenance {backup|restore|update|mode|setup|pgp|security|secret|token|data|compliance|scheduler|email|tor}
                                       - Maintenance operations
--maintenance scheduler CMD            - Scheduler: list, show, run, enable, disable, history
--update [CMD]                         - Check/perform updates (run --update help for details)

Tor Hidden Service:
tor CMD                                - Tor management (run tor help for details)

Run '%s <command> help' for detailed help on any command.
`, binaryName, version.GetVersion(), binaryName, binaryName)
}

func printVersion() {
	// Use main.go build variables per AI.md PART 13: --version Output
	// Per AI.md PART 8: Use actual binary name, not hardcoded
	binaryName := filepath.Base(os.Args[0])
	fmt.Printf("%s %s (%s)\n", binaryName, version.GetVersion(), version.GetShortCommitID())
	fmt.Printf("Built: %s\n", version.BuildTime)
	fmt.Printf("Go: %s\n", runtime.Version())
	fmt.Printf("OS/Arch: %s/%s\n", runtime.GOOS, runtime.GOARCH)
}

func checkStatus() int {
	// Per AI.md PART 31 CLI: server, Tor, and I2P lifecycle status.
	appPaths := config.GetAppPaths("", "")

	// Try to load config to check if initialized
	statusConfig, _, err := config.LoadAppConfig("", "")
	if err != nil {
		return reportStatusFailure("Unknown", fmt.Sprintf("server is not initialized (config dir: %s)", appPaths.Config))
	}

	// Resolve the effective port the same way the running server does
	// (Port chain per AI.md: --port > PORT > config > random).
	// The server never persists an env-resolved port back to server.yml, so
	// reading statusConfig.Server.Port alone would report a stale/wrong port
	// whenever PORT overrides the config file (e.g. the
	// standard Docker deployment sets PORT=80) — causing --status, and thus
	// the Docker HEALTHCHECK, to falsely report "Stopped" against a healthy
	// server listening on a different port.
	statusPort := statusConfig.Server.Port
	if envPort := os.Getenv("PORT"); envPort != "" {
		statusPort = envPort
	}

	// Try to connect to the server
	addr := net.JoinHostPort("127.0.0.1", statusPort)
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return reportStatusFailure("Stopped", fmt.Sprintf("server is stopped on port %s", statusPort))
	}
	_ = conn.Close()

	// Server is listening - query /server/healthz for mode, uptime, and Tor status
	health := queryHealthz(addr)
	if health == nil {
		fmt.Println("Server Status: Running")
		fmt.Printf("  Port: %s\n", statusPort)
		fmt.Println("  Health: unknown")
		displayPersistedUpdateStatus(statusConfig, appPaths.Config, appPaths.Data)
		return reportStatusError(fmt.Sprintf("server health endpoint is unavailable on port %s", statusPort))
	}

	fmt.Println("Server Status: Running")
	fmt.Printf("  Port: %s\n", statusPort)
	fmt.Printf("  Mode: %s\n", health.Mode)
	fmt.Printf("  Uptime: %s\n", health.Uptime)
	healthStatus := strings.ToLower(strings.TrimSpace(health.Status))
	if healthStatus == "" {
		healthStatus = "unknown"
	}
	fmt.Printf("  Health: %s\n", healthStatus)
	fmt.Println()
	healthFailure := ""
	if !strings.EqualFold(strings.TrimSpace(health.Status), "healthy") {
		status := strings.TrimSpace(health.Status)
		if status == "" {
			status = "unknown"
		}
		healthFailure = fmt.Sprintf("server health is %s", status)
	}

	// Per AI.md PART 31: Tor status field is Connected/disabled + onion address
	t := health.Features.Tor
	switch {
	case t.Running:
		fmt.Println("Tor Hidden Service: Connected")
		fmt.Printf("  Address: %s\n", t.Hostname)
	case t.Status == "starting":
		fmt.Println("Tor Hidden Service: Starting")
	default:
		fmt.Println("Tor Hidden Service: Disabled")
	}
	i2p := health.Features.I2P
	i2pState := i2p.State
	if i2pState == "" {
		switch {
		case !i2p.Enabled:
			i2pState = "disabled"
		case i2p.Running:
			i2pState = "running"
		case i2p.Provider == "none":
			i2pState = "no_provider"
		default:
			i2pState = "error"
		}
	}
	switch i2pState {
	case "disabled", "no_provider", "starting", "building", "error":
		fmt.Printf("\nI2P Eepsite: %s\n", i2pState)
	case "running":
		if i2p.Provider == "" || i2p.Provider == "none" {
			fmt.Println("\nI2P Eepsite: error")
			break
		}
		fmt.Printf("\nI2P Eepsite: running (%s)\n", i2p.Provider)
		address := i2p.Hostname
		if address == "" {
			address = readI2PHostname(appPaths.Data)
		}
		if address != "" {
			fmt.Printf("  Address: %s\n", address)
		}
	default:
		fmt.Println("\nI2P Eepsite: error")
	}
	displayPersistedUpdateStatus(statusConfig, appPaths.Config, appPaths.Data)
	if healthFailure != "" {
		return reportStatusError(healthFailure)
	}
	return 0
}

func displayPersistedUpdateStatus(appConfig *config.AppConfig, configDir, dataDir string) {
	manager, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		fmt.Println("\nUpdate Status: unknown")
		return
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		fmt.Println("\nUpdate Status: unknown")
		return
	}
	maint := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion())
	maint.SetDatabase(manager.GetAppDatabase())
	ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutSimpleSelect)
	defer cancel()
	state, stateErr := maint.ReadUpdateCheckState(ctx)
	var taskStatus, taskError string
	queryErr := manager.GetAppDatabase().Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(readCtx, `SELECT status, COALESCE(error, '') FROM scheduler_history WHERE task_id = 'update_check' ORDER BY started_at DESC LIMIT 1`).Scan(&taskStatus, &taskError)
	})
	if queryErr != nil {
		taskStatus = ""
	}
	status := "unknown"
	fresh := false
	if stateErr == nil && state != nil {
		checkAge := time.Since(state.CheckedAt)
		fresh = checkAge >= 0 && checkAge <= 48*time.Hour && state.CurrentVersion == version.GetVersion()
	}
	if fresh {
		if state.Available {
			status = "available"
		} else {
			status = "current"
		}
	}
	fmt.Printf("\nUpdate Status: %s\n", status)
	if stateErr == nil && state != nil {
		fmt.Printf("  Last successful check: %s\n", state.CheckedAt.Format(time.RFC3339))
	}
	if taskStatus == "failed" || taskStatus == "error" {
		fmt.Printf("  Latest update_check task: failed (%s)\n", taskError)
	}
}

func reportStatusFailure(status, reason string) int {
	fmt.Printf("Server Status: %s\n", status)
	return reportStatusError(reason)
}

func reportStatusError(reason string) int {
	name := filepath.Base(os.Args[0])
	fmt.Fprintf(os.Stderr, "%s: %s\n", name, reason)
	return 1
}

func persistManualUpdateCheck(configDir, dataDir string, maint *maintenance.MaintenanceManager, info *maintenance.UpdateInfo) error {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("load update-check configuration: %w", err)
	}
	manager, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return fmt.Errorf("open update-check database: %w", err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		return fmt.Errorf("initialize update-check database: %w", err)
	}
	maint.SetDatabase(manager.GetAppDatabase())
	ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutSimpleSelect)
	defer cancel()
	if err := maint.RecordUpdateCheck(ctx, info, time.Now().UTC()); err != nil {
		return fmt.Errorf("persist update-check result: %w", err)
	}
	return nil
}

// handleShellCommand handles --shell completions and --shell init per PART 8
func handleShellCommand(subCmd, shell string) {
	binaryName := filepath.Base(os.Args[0])

	// Auto-detect shell from $SHELL if not specified
	if shell == "" {
		shellEnv := os.Getenv("SHELL")
		if shellEnv != "" {
			shell = filepath.Base(shellEnv)
		} else {
			shell = "bash"
		}
	}

	switch subCmd {
	case "completions":
		if err := printCompletions(shell, binaryName); err != nil {
			fmt.Fprintln(os.Stderr, err)
			requestExit(2)
		}
	case "init":
		printInit(shell, binaryName)
	case "--help", "help", "-h":
		// Per AI.md PART 8: --shell --help prints help and exits 0
		fmt.Printf(`Shell Integration Commands:
  %s --shell completions [SHELL]   Print shell completions script
  %s --shell init [SHELL]          Print shell init command for eval

Supported Shells:
  bash, zsh, fish, powershell, pwsh
  init also supports sh, dash, and ksh (no programmable completions)

Examples:
  # Add to ~/.bashrc or ~/.zshrc
  eval "$(%s --shell init)"

  # Or source completions directly
  source <(%s --shell completions bash)
`, binaryName, binaryName, binaryName, binaryName)
		requestExit(0)
	default:
		fmt.Fprintf(os.Stderr, "Unknown --shell command: %s\nUsage: --shell [completions|init|--help] [SHELL]\n", subCmd)
		requestExit(1)
	}
}

// printCompletions prints shell completion script to stdout per PART 8
func printCompletions(shell, binaryName string) error {
	switch shell {
	case "bash":
		printBashCompletions(binaryName)
	case "zsh":
		printZshCompletions(binaryName)
	case "fish":
		printFishCompletions(binaryName)
	case "powershell", "pwsh":
		printPowerShellCompletions(binaryName)
	case "sh", "dash", "ksh":
		return fmt.Errorf("shell %s has no programmable completions", shell)
	default:
		return fmt.Errorf("unsupported shell: %s", shell)
	}
	return nil
}

// printInit prints shell init command per PART 8
func printInit(shell, binaryName string) {
	switch shell {
	case "bash":
		fmt.Printf("source <(%s --shell completions bash)\n", binaryName)
	case "zsh":
		fmt.Printf("source <(%s --shell completions zsh)\n", binaryName)
	case "fish":
		fmt.Printf("%s --shell completions fish | source\n", binaryName)
	case "sh", "dash", "ksh":
		fmt.Printf("# %s: %s has no programmable completion\n", binaryName, shell)
	case "powershell", "pwsh":
		fmt.Printf("Invoke-Expression (& %s --shell completions powershell)\n", binaryName)
	default:
		fmt.Fprintf(os.Stderr, "Unsupported shell: %s\n", shell)
		requestExit(1)
	}
}

func printBashCompletions(binaryName string) {
	fmt.Printf(`_%s_completions() {
    local cur="${COMP_WORDS[COMP_CWORD]}"
    local opts="--help --version --shell --config --data --cache --log --backup --pid --address --port --baseurl --mode --status --daemon --debug --i2p --color --lang --service --maintenance backup restore update mode setup pgp security secret token data compliance scheduler email tor --help --update tor"
    COMPREPLY=($(compgen -W "$opts" -- "$cur"))
}
complete -F _%s_completions %s
`, binaryName, binaryName, binaryName)
}

func printZshCompletions(binaryName string) {
	fmt.Printf(`#compdef %s

_arguments \
    '(-h --help)'{-h,--help}'[Show help]' \
    '(-v --version)'{-v,--version}'[Show version]' \
    '--shell[Shell completions]:command:(completions init)' \
    '--config[Config directory]:directory:_files -/' \
    '--data[Data directory]:directory:_files -/' \
    '--cache[Cache directory]:directory:_files -/' \
    '--log[Log directory]:directory:_files -/' \
    '--backup[Backup directory]:directory:_files -/' \
    '--pid[PID file]:file:_files' \
    '--address[Listen address]:address:' \
    '--port[Listen port]:port:' \
    '--baseurl[URL path prefix]:path:' \
    '--mode[Application mode]:mode:(production development debug)' \
    '--status[Show status]' \
    '--daemon[Run as daemon]' \
    '--debug[Enable debug mode]' \
    '--i2p[Enable the optional I2P eepsite]' \
    '--color[Color output]:color:(auto yes no)' \
    '--lang[Output language]:code:' \
    '--service[Service command]:command:(start stop restart reload status --install --uninstall --disable)' \
    '--maintenance[Maintenance command]:command:(backup restore update mode setup pgp security secret token data compliance scheduler email tor help --help)' \
    '--update[Update command]:command:(check yes branch)' \
    '1:command:(tor)' \
    '2:tor command:(status validate restart regenerate vanity import-keys help)'
`, binaryName)
}

func printFishCompletions(binaryName string) {
	fmt.Printf(`complete -c %s -s h -l help -d 'Show help'
complete -c %s -s v -l version -d 'Show version'
complete -c %s -l shell -d 'Shell completions' -xa 'completions init'
complete -c %s -l config -d 'Config directory' -r
complete -c %s -l data -d 'Data directory' -r
complete -c %s -l cache -d 'Cache directory' -r
complete -c %s -l log -d 'Log directory' -r
complete -c %s -l backup -d 'Backup directory' -r
complete -c %s -l pid -d 'PID file' -r
complete -c %s -l address -d 'Listen address'
complete -c %s -l port -d 'Listen port'
complete -c %s -l baseurl -d 'URL path prefix'
complete -c %s -l mode -d 'Application mode' -xa 'production development debug'
complete -c %s -l status -d 'Show status'
complete -c %s -l daemon -d 'Run as daemon'
complete -c %s -l debug -d 'Enable debug mode'
complete -c %s -l color -d 'Color output' -xa 'auto yes no'
complete -c %s -l lang -d 'Output language'
complete -c %s -l service -d 'Service command' -xa 'start stop restart reload status --install --uninstall --disable'
complete -c %s -l maintenance -d 'Maintenance command' -xa 'backup restore update mode setup pgp security secret token data compliance scheduler email tor help --help'
complete -c %s -l update -d 'Update command' -xa 'check yes branch'
complete -c %s -n '__fish_use_subcommand' -a tor -d 'Tor hidden service management'
complete -c %s -n '__fish_seen_subcommand_from tor' -a 'status validate restart regenerate vanity import-keys help'
`, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName)
}

func printPowerShellCompletions(binaryName string) {
	fmt.Printf(`Register-ArgumentCompleter -Native -CommandName %s -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $completions = @(
        '--help', '--version', '--shell', '--config', '--data', '--cache',
        '--log', '--backup', '--pid', '--address', '--port', '--baseurl', '--mode',
        '--status', '--daemon', '--debug', '--i2p', '--color', '--lang', '--service', '--maintenance',
        'backup', 'restore', 'update', 'mode', 'setup', 'pgp', 'security', 'secret', 'token',
        'data', 'compliance', 'scheduler', 'email', 'tor', 'help', '--help',
        '--update', 'check', 'yes', 'branch'
    )
    $completions | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
        [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
    }
}
`, binaryName)
}

func handleServiceCommand(cmd, configDir, dataDir, language string) {
	locale := cliOutputLocale(language, configDir, dataDir)
	// Per AI.md PART 23 and PART 24: use the canonical OS service manager.
	// Get binary path
	binaryPath, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.executable_error", "{error}", err.Error()))
		requestExit(1)
	}

	appPaths := config.GetAppPaths(configDir, dataDir)

	// Derive the service name from the binary name so a renamed binary installs
	// a matching service (AI.md PART 23/24 + binary-rules: os.Args[0] determines name).
	appName := filepath.Base(os.Args[0])
	if appName == "" {
		appName = "vidveil"
	}
	if ext := filepath.Ext(appName); ext != "" {
		appName = strings.TrimSuffix(appName, ext)
	}
	if strings.Contains(appName, "-") && !strings.HasPrefix(appName, "vidveil-") {
		appName = "vidveil"
	}

	// The canonical OS service manager handles user creation per AI.md PART 23.
	svc := svcmgr.NewServiceManager(appName, binaryPath, appPaths.Config, appPaths.Data)
	if !system.IsElevated() && svc.SystemServiceInstalled() {
		switch cmd {
		case "start", "stop", "restart", "reload", "--disable":
			if err := system.HandleEscalation(serviceText(locale, "cli.service.managing_system"), locale); err != nil {
				fmt.Fprintln(os.Stderr, err)
				requestExit(1)
			}
		}
	}

	// Capture raw binary name for user-facing help text (not the service name)
	binaryName := filepath.Base(os.Args[0])

	switch cmd {
	case "start":
		fmt.Println(serviceText(locale, "cli.service.starting"))
		if err := svc.Start(); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.start_error", "{error}", err.Error()))
			requestExit(1)
		}
		fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service.started"))

	case "stop":
		fmt.Println(serviceText(locale, "cli.service.stopping"))
		if err := svc.Stop(); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.stop_error", "{error}", err.Error()))
			requestExit(1)
		}
		fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service.stopped"))

	case "restart":
		fmt.Println(serviceText(locale, "cli.service.restarting"))
		if err := svc.Restart(); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.restart_error", "{error}", err.Error()))
			requestExit(1)
		}
		fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service.restarted"))

	case "reload":
		fmt.Println(serviceText(locale, "cli.service.reloading"))
		if err := svc.Reload(); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.reload_error", "{error}", err.Error()))
			requestExit(1)
		}
		fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service.reloaded"))

	case "status":
		// Per AI.md PART 24: Show service status
		status, err := svc.GetServiceStatus()
		if err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.status_error", "{error}", err.Error()))
			requestExit(1)
		}
		switch status {
		case "running":
			fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service.status_running"))
		case "stopped":
			fmt.Println(terminal.StopButtonIcon() + serviceText(locale, "cli.service.status_stopped"))
		default:
			fmt.Println(terminal.QuestionIcon() + serviceText(locale, "cli.service.status_other", "{status}", status))
		}

	case "--install":
		// Per AI.md PART 23: Check escalation before service install
		if err := system.HandleEscalation(serviceText(locale, "cli.service.installing"), locale); err != nil {
			fmt.Fprintf(os.Stderr, "Using the current user's service scope: %v\n", err)
		}
		fmt.Println(serviceText(locale, "cli.service.installing"))
		if err := svc.Install(); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.install_error", "{error}", err.Error()))
			requestExit(1)
		}

	case "--uninstall":
		// Per AI.md PART 23: Confirmation required before destructive action
		fmt.Println(terminal.WarningIcon() + serviceText(locale, "cli.service.uninstall_warning"))
		fmt.Println("   • " + serviceText(locale, "cli.service.uninstall_stop"))
		fmt.Println("   • " + serviceText(locale, "cli.service.uninstall_remove_config"))
		fmt.Println("   • " + serviceText(locale, "cli.service.uninstall_delete_data"))
		fmt.Println("   • " + serviceText(locale, "cli.service.uninstall_remove_user"))
		fmt.Println()
		fmt.Print(serviceText(locale, "cli.service.uninstall_prompt"))

		var response string
		if _, err := fmt.Scanln(&response); err != nil {
			fmt.Fprintf(os.Stderr, "Unable to read confirmation: %v\n", err)
			requestExit(1)
		}
		response = strings.TrimSpace(strings.ToLower(response))
		if response != "y" && response != "yes" {
			fmt.Println(serviceText(locale, "cli.service.cancelled"))
			requestExit(0)
		}

		if !system.IsElevated() && svc.SystemServiceInstalled() {
			if err := system.HandleEscalation(serviceText(locale, "cli.service.managing_system"), locale); err != nil {
				fmt.Fprintln(os.Stderr, err)
				requestExit(1)
			}
		}

		fmt.Println(serviceText(locale, "cli.service.uninstalling"))
		if err := svc.UninstallConfirmed(); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.uninstall_error", "{error}", err.Error()))
			requestExit(1)
		}
		fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service.uninstalled"))

	case "--disable":
		// Per AI.md PART 8: Disable service from starting at boot
		fmt.Println(serviceText(locale, "cli.service.disabling"))
		if err := svc.Disable(); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.disable_error", "{error}", err.Error()))
			requestExit(1)
		}
		fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service.disabled"))

	case "--help":
		// Per AI.md PART 8: Service command help
		fmt.Println(serviceText(locale, "cli.service.help_title"))
		for _, item := range []struct{ key, command string }{
			{"cli.service.help_start", "start"}, {"cli.service.help_stop", "stop"},
			{"cli.service.help_restart", "restart"}, {"cli.service.help_reload", "reload"},
			{"cli.service.help_status", "status"}, {"cli.service.help_install", "--install"},
			{"cli.service.help_uninstall", "--uninstall"}, {"cli.service.help_disable", "--disable"},
		} {
			fmt.Println(serviceText(locale, item.key, "{binary}", binaryName, "{command}", item.command))
		}
		fmt.Println()
		serviceStatus, err := svc.GetServiceStatusDetails()
		if err != nil {
			serviceStatus.State = "unknown"
			serviceStatus.Autostart = "unknown"
		}
		installedText := "cli.service.value_not_installed"
		if serviceStatus.Installed {
			installedText = "cli.service.value_installed"
		}
		stateText := "cli.service.value_unknown"
		switch serviceStatus.State {
		case "running":
			stateText = "cli.service.value_running"
		case "stopped":
			stateText = "cli.service.value_stopped"
		}
		autostartText := "cli.service.value_unknown"
		switch serviceStatus.Autostart {
		case "enabled":
			autostartText = "cli.service.value_enabled"
		case "disabled":
			autostartText = "cli.service.value_disabled"
		}
		pid := serviceStatus.PID
		if pid == "" {
			pid = serviceText(locale, "cli.service.value_unknown")
		}
		fmt.Println(serviceText(locale, "cli.service.help_current_status",
			"{installed}", serviceText(locale, installedText),
			"{state}", serviceText(locale, stateText),
			"{autostart}", serviceText(locale, autostartText),
			"{pid}", pid))
		fmt.Println()
		fmt.Println(serviceText(locale, "cli.service.help_managers"))
		for _, key := range []string{
			"cli.service.manager_systemd", "cli.service.manager_openrc", "cli.service.manager_sysvinit",
			"cli.service.manager_runit", "cli.service.manager_launchd", "cli.service.manager_windows",
			"cli.service.manager_bsd",
		} {
			fmt.Println("  - " + serviceText(locale, key))
		}

	default:
		fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.unknown_command", "{command}", cmd))
		fmt.Fprintln(os.Stderr, serviceText(locale, "cli.service.help_hint", "{binary}", binaryName))
		requestExit(1)
	}
}

func cliOutputLocale(language, configDir, dataDir string) string {
	if language == "" {
		language = serviceConfigLanguage(configDir, dataDir)
	}
	if language == "" {
		language = os.Getenv("LC_ALL")
		if language == "" {
			language = os.Getenv("LANG")
		}
	}
	language = strings.ToLower(strings.TrimSpace(language))
	if index := strings.IndexAny(language, "._@"); index >= 0 {
		language = language[:index]
	}
	if index := strings.Index(language, "-"); index >= 0 {
		language = language[:index]
	}
	if i18n.GlobalTranslator().HasLocale(language) {
		return language
	}
	return i18n.DefaultLocale
}

func serviceConfigLanguage(configDir, dataDir string) string {
	configPath := filepath.Join(config.GetAppPaths(configDir, dataDir).Config, "server.yml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	var loadedConfiguration struct {
		Lang   string `yaml:"lang"`
		Server struct {
			I18N struct {
				DefaultLanguage string `yaml:"default_language"`
			} `yaml:"i18n"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(data, &loadedConfiguration); err != nil {
		return ""
	}
	if loadedConfiguration.Lang != "" && loadedConfiguration.Lang != "auto" {
		return loadedConfiguration.Lang
	}
	if strings.EqualFold(loadedConfiguration.Server.I18N.DefaultLanguage, "auto") {
		return ""
	}
	return loadedConfiguration.Server.I18N.DefaultLanguage
}

func localUpdateHealthURL(listener net.Listener, useTLS bool) (string, error) {
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || address.Port < 1 {
		return "", fmt.Errorf("update readiness requires a bound TCP listener")
	}
	host := "127.0.0.1"
	if address.IP != nil && !address.IP.IsUnspecified() {
		host = address.IP.String()
	} else if address.IP != nil && address.IP.To4() == nil {
		host = "::1"
	}
	protocol := "http"
	if useTLS {
		protocol = "https"
	}
	return protocol + "://" + net.JoinHostPort(host, strconv.Itoa(address.Port)) + "/server/healthz.json", nil
}

func probeLocalHealthEndpoint(ctx context.Context, listener net.Listener, useTLS bool, basePath string) error {
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || address.Port < 1 {
		return fmt.Errorf("self health check requires a bound TCP listener")
	}
	host := "127.0.0.1"
	if address.IP != nil && !address.IP.IsUnspecified() {
		host = address.IP.String()
	} else if address.IP != nil && address.IP.To4() == nil {
		host = "::1"
	}
	protocol := "http"
	if useTLS {
		protocol = "https"
	}
	path := strings.TrimRight(basePath, "/") + "/server/healthz"
	endpoint := protocol + "://" + net.JoinHostPort(host, strconv.Itoa(address.Port)) + path
	transport := &http.Transport{Proxy: nil}
	if useTLS {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("create local health request: %w", err)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("request local health endpoint: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return fmt.Errorf("local health endpoint returned HTTP %d", response.StatusCode)
	}
	if err := response.Body.Close(); err != nil {
		return fmt.Errorf("close local health response: %w", err)
	}
	return nil
}

func waitForLocalUpdateReadiness(listener net.Listener, useTLS bool, timeout time.Duration) error {
	url, err := localUpdateHealthURL(listener, useTLS)
	if err != nil {
		return err
	}
	transport := &http.Transport{Proxy: nil}
	if useTLS {
		// This client is only used for the loopback startup probe. The listener's
		// certificate is still verified by every external client.
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	defer transport.CloseIdleConnections()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		request, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if requestErr == nil {
			request.Header.Set("Accept", "application/json")
			response, err := client.Do(request)
			requestErr = err
			if response != nil {
				_ = response.Body.Close()
				if response.StatusCode == http.StatusOK {
					cancel()
					return nil
				}
				requestErr = fmt.Errorf("health endpoint returned HTTP %d", response.StatusCode)
			}
		}
		cancel()
		if requestErr == nil {
			requestErr = errors.New("health endpoint did not return a successful response")
		}
		lastErr = requestErr
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("local health check did not pass within %s: %w", timeout, lastErr)
}

func serviceText(locale, key string, replacements ...string) string {
	text := i18n.Translate(locale, key)
	if len(replacements) >= 2 {
		text = strings.NewReplacer(replacements...).Replace(text)
	}
	return text
}

// handleUpdateCommand implements AI.md PART 22 --update command
func handleUpdateCommand(cmd, arg string) {
	binaryName := filepath.Base(os.Args[0])
	configDir, dataDir := "", ""
	if loadedServerConfig != nil {
		configDir = loadedServerConfig.Runtime.ConfigDir
		dataDir = loadedServerConfig.Runtime.DataDir
	}
	maint := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion())
	maint.SetBuildEpoch(buildEpoch())

	switch cmd {
	case "check":
		// Check for updates without installing (no privileges required)
		fmt.Println("Checking for updates...")
		fmt.Printf("Current version: %s\n", version.GetVersion())

		info, err := maint.CheckUpdate()
		if err != nil {
			// HTTP 404 means no updates available per AI.md
			if strings.Contains(err.Error(), "404") {
				fmt.Println(terminal.StatusIcon(true) + " Already up to date (no newer release found)")
				requestExit(0)
			}
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update check failed: %v\n", err)
			requestExit(1)
		}
		if err := persistManualUpdateCheck(configDir, dataDir, maint, info); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update check failed: %v\n", err)
			requestExit(1)
		}

		fmt.Printf("Latest version:  %s\n", info.LatestVersion)

		if info.UpdateAvailable {
			fmt.Println("\n" + terminal.PackageIcon() + " Update available!")
			fmt.Printf("   Release: %s\n", info.ReleaseURL)
			fmt.Println("\n   Run 'vidveil --update' to download and install")
		} else {
			fmt.Println(terminal.StatusIcon(true) + " Already up to date")
		}
		requestExit(0)

	case "yes", "":
		// Check and perform in-place update with restart
		fmt.Println("Checking for updates...")
		fmt.Printf("Current version: %s\n", version.GetVersion())

		info, err := maint.CheckUpdate()
		if err != nil {
			if strings.Contains(err.Error(), "404") {
				fmt.Println(terminal.StatusIcon(true) + " Already up to date")
				requestExit(0)
			}
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update check failed: %v\n", err)
			requestExit(1)
		}

		fmt.Printf("Latest version:  %s\n", info.LatestVersion)

		if info.UpdateAvailable {
			fmt.Println("\n" + terminal.PackageIcon() + " Update available!")
			fmt.Printf("   Release: %s\n", info.ReleaseURL)

			if info.DownloadURL != "" {
				fmt.Println("\nStaging and verifying update...")
				if err := maint.StageUpdateContext(context.Background(), info.LatestVersion, info.DownloadURL); err != nil {
					fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update failed: %v\n", err)
					requestExit(1)
				}
				fmt.Println("Applying verified update and restarting...")
				if err := maint.ApplyStagedUpdateContext(context.Background()); err != nil {
					cleanupErr := maint.FailStagedUpdate(err)
					fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update failed: %v\n", errors.Join(err, cleanupErr))
					requestExit(1)
				}
			}
		} else {
			fmt.Println(terminal.StatusIcon(true) + " Already up to date")
		}
		requestExit(0)

	case "branch":
		// Set update branch, normalizing accepted aliases to the canonical name.
		branch, valid := config.NormalizeUpdateChannel(arg)
		if arg == "" || !valid {
			fmt.Fprintf(os.Stderr, "Error: invalid update branch %q; valid branches are stable, beta, devel (aliases: daily, rolling, dev, development)\n", arg)
			requestExit(2)
		}

		if err := maint.SetUpdateBranch(branch); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to set branch: %v\n", err)
			requestExit(1)
		}
		fmt.Printf(terminal.StatusIcon(true)+" Update branch set to: %s\n", branch)
		requestExit(0)

	case "--help", "help", "-h":
		// Per AI.md PART 8: --update --help prints help and exits 0
		fmt.Printf(`Update Commands:
  %s --update              Check and perform in-place update with restart
  %s --update yes          Same as --update (default)
  %s --update check        Check for updates without installing
  %s --update branch <name>  Set update branch (stable, beta, devel)

Update Branches:
  stable (default)  Release builds (v*, *.*.*)
  beta              Pre-release builds (*-beta)
  devel             Rolling development builds
  daily, rolling, dev, development  Aliases for devel
`, binaryName, binaryName, binaryName, binaryName)
		requestExit(0)

	default:
		fmt.Fprintf(os.Stderr, "Error: unknown update command %q\nUsage: %s --update [check|yes|branch <stable|beta|devel>|--help]\nRun '%s --update --help' for detailed help.\n", cmd, binaryName, binaryName)
		requestExit(2)
	}
}

// promptYesNo reads a y/N answer from stdin. Any answer starting with "y" or
// "Y" is treated as yes; everything else (including empty input) is no.
func promptYesNo(prompt string) bool {
	fmt.Print(prompt)
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	line = strings.TrimSpace(line)
	return strings.HasPrefix(strings.ToLower(line), "y")
}

// promptPassword reads a password from the terminal with input hidden, per
// AI.md PART 21 ("passwords on the command line leak via shell history and
// process lists" - so no --password flag, always an interactive prompt).
func promptPassword(prompt string) string {
	fmt.Print(prompt)
	bytePassword, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to read password: %v\n", err)
		requestExit(1)
	}
	return string(bytePassword)
}

// promptLine prints prompt and reads a single trimmed line of visible input from
// stdin (unlike promptPassword, the text is echoed). Used for free-text operator
// input such as the reason required for a private-key export.
func promptLine(prompt string) string {
	fmt.Print(prompt)
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	return strings.TrimSpace(line)
}

func backupTestPassword(files []string) (string, error) {
	envName := strings.ToUpper(pathpkg.ProjectName) + "_BACKUP_PASSWORD"
	needsPassword := false
	for _, file := range files {
		if strings.HasSuffix(file, ".enc") {
			needsPassword = true
			break
		}
	}
	if !needsPassword {
		return "", nil
	}
	if password, exists := os.LookupEnv(envName); exists {
		if password == "" {
			return "", fmt.Errorf("%s is set but empty", envName)
		}
		return password, nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", fmt.Errorf("backup test requires %s or an interactive terminal to enter the backup password", envName)
	}
	return promptPassword("Enter backup password: "), nil
}

type setupCompleteError struct{}

func (setupCompleteError) Error() string {
	return "Setup is complete. Edit server.yml directly and restart the server. For root-only operator-recovery guidance, run: sudo vidveil --maintenance setup"
}

func handleMaintenanceSetup(configDir, dataDir string) error {
	paths := config.GetAppPaths(configDir, dataDir)
	serverPath := filepath.Join(paths.Config, "server.yml")
	legacyPath := filepath.Join(paths.Config, "server.yaml")
	if _, err := os.Lstat(serverPath); err == nil {
		if !system.IsRunningAsRoot() {
			return setupCompleteError{}
		}
		fmt.Println(configurationRecoveryAdvice(serverPath))
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect server configuration: %w", err)
	}
	if _, err := os.Lstat(legacyPath); err == nil {
		if !system.IsRunningAsRoot() {
			return setupCompleteError{}
		}
		fmt.Println(configurationRecoveryAdvice(legacyPath))
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect legacy server configuration: %w", err)
	}
	databasePath := config.SQLiteDatabasePath("", paths.Data)
	if _, err := os.Stat(databasePath); err == nil {
		readOnly, openErr := database.OpenReadOnlySQLite(databasePath)
		if openErr != nil {
			return fmt.Errorf("check existing database without modifying it: %w", openErr)
		}
		empty, checkErr := setupDatabaseIsEmpty(readOnly)
		_ = readOnly.Close()
		if checkErr != nil {
			return fmt.Errorf("check existing database without modifying it: %w", checkErr)
		}
		if !empty && !system.IsRunningAsRoot() {
			return setupCompleteError{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect database: %w", err)
	}
	if system.IsRunningAsRoot() {
		fmt.Printf("Creating missing configuration at %s. Type SETUP to confirm: ", serverPath)
		if promptLine("") != "SETUP" {
			fmt.Println("Setup cancelled.")
			return nil
		}
	}
	if err := config.CreateInitialServerConfig(serverPath); err != nil {
		return fmt.Errorf("create initial server configuration: %w", err)
	}
	fmt.Printf("Created %s. Review it, then restart the service after configuration changes.\n", serverPath)
	return nil
}

func setupDatabaseIsEmpty(db *database.AppDatabase) (bool, error) {
	var tables []string
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		rows, err := readDB.QueryContext(readCtx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'")
		if err != nil {
			return err
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				_ = rows.Close()
				return err
			}
			tables = append(tables, name)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, table := range tables {
			quotedTable := strings.ReplaceAll(table, `"`, `""`)
			var row int
			err := readDB.QueryRowContext(readCtx, `SELECT 1 FROM "`+quotedTable+`" LIMIT 1`).Scan(&row)
			if err == nil {
				return errSetupDatabaseHasData
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		return nil
	}); err != nil {
		if errors.Is(err, errSetupDatabaseHasData) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

var errSetupDatabaseHasData = errors.New("setup database contains rows")

func configurationRecoveryAdvice(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("Cannot read existing configuration at %s: %v. Check file ownership and permissions, then inspect the service logs. No files were changed.", path, err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return fmt.Sprintf("Configuration at %s has invalid YAML: %v. Repair its syntax manually, then restart the service. Credentials, database, tokens, and runtime data were not changed.", path, err)
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return fmt.Sprintf("Configuration at %s must have a YAML mapping at its root. Repair the structure manually, then restart the service. Credentials, database, tokens, and runtime data were not changed.", path)
	}
	root := document.Content[0]
	var server *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "server" {
			server = root.Content[i+1]
			break
		}
	}
	if server != nil && server.Kind != yaml.MappingNode {
		return fmt.Sprintf("Configuration at %s has a non-mapping server section. Repair server: manually, then restart the service. Credentials, database, tokens, and runtime data were not changed.", path)
	}
	return fmt.Sprintf("Configuration at %s has valid YAML structure. If startup still fails, inspect server.mode, server.address, server.port, server.database, TLS paths, and the service logs. Check secrets.yml permissions separately. Recovery is read-only; credentials, database, tokens, and runtime data were not changed.", path)
}

func handleMaintenanceCommand(cmd, arg, configDir, dataDir string) {
	binaryName := filepath.Base(os.Args[0])
	maint := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion())
	if cmd == "backup" {
		appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "load backup configuration: %v\n", err)
			requestExit(1)
		}
		configureMaintenanceDatabaseCache(maint, appConfig, dataDir)
		dbManager, err := openAuditMirrorDatabase(appConfig, configDir, dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "open backup database: %v\n", err)
			requestExit(1)
		}
		defer func() { _ = dbManager.Close() }()
		maint.SetDatabase(dbManager.GetAppDatabase())
	}
	if loadedServerConfig != nil {
		maint.SetDiskThreshold(loadedServerConfig.Server.Maintenance.Cleanup.DiskThreshold)
	}

	switch cmd {
	case "backup":
		if strings.HasPrefix(arg, "test") && (arg == "test" || strings.HasPrefix(arg, "test ")) {
			backupFile := strings.TrimSpace(strings.TrimPrefix(arg, "test"))
			if strings.HasPrefix(backupFile, "--") {
				fmt.Fprintln(os.Stderr, "Usage: vidveil --maintenance backup test [file]")
				requestExit(2)
			}
			backupFiles := []string{backupFile}
			if backupFile == "" {
				var listErr error
				backupFiles, listErr = maint.DefaultBackupTestFiles()
				if listErr != nil {
					fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Backup test failed: %v\n", listErr)
					requestExit(1)
				}
			}
			password, passwordErr := backupTestPassword(backupFiles)
			if passwordErr != nil {
				fmt.Fprintln(os.Stderr, passwordErr)
				requestExit(1)
			}
			failed := false
			for _, file := range backupFiles {
				filePassword := password
				if !strings.HasSuffix(file, ".enc") {
					filePassword = ""
				}
				result, testErr := maint.TestBackup(file, filePassword)
				fmt.Printf("Backup: %s\n", result.Filename)
				fmt.Printf("Archive checksum: %t\n", result.ChecksumVerified)
				fmt.Printf("Manifest and content: %t\n", result.ManifestVerified)
				fmt.Printf("SQLite database present and verified: %t\n", result.DatabaseVerified)
				fmt.Printf("PGP keypair: %t\n", result.PGPKeypairVerified)
				if testErr != nil {
					fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Backup test failed: %v\n", testErr)
					failed = true
				} else {
					fmt.Println(terminal.StatusIcon(true) + " Backup test passed.")
				}
			}
			if failed {
				requestExit(1)
			}
			return
		}
		// Per AI.md PART 21, backups use only the configured secret value and
		// never prompt for or accept a password on the command line.
		appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to load configuration: %v\n", err)
			requestExit(1)
		}
		complianceMode := appConfig.Server.Compliance.IsEnabled()

		// Attach the audit logger so backup.created/verification_failed/etc. per
		// AI.md PART 21 "Audit Events" are recorded for CLI-triggered backups too.
		if cliLogger, closeLogger, err := newCLIAuditLogger(appConfig, configDir, dataDir); err == nil {
			maint.SetLogger(cliLogger)
			defer closeLogger()
		} else {
			fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Backup audit mirror unavailable: %v\n", err)
		}

		password := appConfig.Server.Backup.EncryptionPassword
		if appConfig.Server.Backup.PasswordUnreadable {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" backup.password_unreadable: configured backup password cannot be decrypted")
			requestExit(1)
		}
		if complianceMode && password == "" {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" Compliance mode requires backup encryption: set server.backup.encryption_password in secrets.yml.")
			requestExit(1)
		}
		if password != "" {
			fmt.Println("Creating encrypted backup...")
			if err := maint.BackupWithOptions(maintenance.BackupOptions{
				Filename:       arg,
				Password:       password,
				IncludeData:    true,
				MaxBackups:     1,
				ComplianceMode: complianceMode,
			}); err != nil {
				fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Backup failed: %v\n", err)
				requestExit(1)
			}
		} else {
			fmt.Println(terminal.WarningIcon() + " Creating an unencrypted backup because no backup password is configured.")
			fmt.Println("Creating backup...")
			if err := maint.Backup(arg); err != nil {
				fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Backup failed: %v\n", err)
				requestExit(1)
			}
		}

	case "restore":
		// Per AI.md PART 5 "Sensitive Operations": restore requires server.token OR
		// root OR an empty database (nothing to protect yet).
		if err := authorizeRestore(configDir, dataDir); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
			requestExit(1)
		}
		paths := config.GetAppPaths(configDir, dataDir)
		binaryName := filepath.Base(os.Args[0])
		if err := restorePreflight(paths.PIDFile, binaryName); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
			requestExit(1)
		}
		if arg == "" {
			fmt.Println("Restoring from most recent backup...")
			if promptLine("Type RESTORE to confirm: ") != "RESTORE" {
				fmt.Println("Restore cancelled.")
				return
			}
		} else {
			fmt.Printf("Restoring from %s...\n", arg)
		}
		appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to load configuration: %v\n", err)
			requestExit(1)
		}
		configureMaintenanceDatabaseCache(maint, appConfig, dataDir)
		if err := maint.ConfigureRestore(appConfig.Server.Restore); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Invalid restore limits: %v\n", err)
			requestExit(1)
		}
		restoreLogger, loggerErr := logging.NewAppLogger(appConfig)
		if loggerErr != nil {
			fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Restore audit logger unavailable: %v\n", loggerErr)
		} else {
			maint.SetLogger(restoreLogger)
			defer restoreLogger.Close()
		}
		var restoreDBManager *database.SchemaManager
		if driver := strings.ToLower(strings.TrimSpace(appConfig.Server.Database.Driver)); driver == "libsql" || driver == "turso" {
			dbManager, dbErr := openConfiguredSchemaManager(appConfig, configDir, dataDir)
			if dbErr != nil {
				fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Open remote database for restore: %v\n", dbErr)
				requestExit(1)
			}
			defer func() { _ = dbManager.Close() }()
			restoreDBManager = dbManager
			if err := dbManager.EnsureSchema(); err != nil {
				fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Initialize remote database schema for restore: %v\n", err)
				requestExit(1)
			}
			maint.SetDatabase(dbManager.GetAppDatabase())
		}

		// Per AI.md PART 21: no --password flag - only prompt interactively if the
		// backup turns out to be encrypted (avoids prompting for plaintext backups).
		err = func() error {
			err := maint.RestoreWithPassword(arg, "")
			if err != nil && strings.Contains(err.Error(), "password required") {
				password := promptPassword("Enter backup password: ")
				err = maint.RestoreWithPassword(arg, password)
			}
			if err == nil && restoreDBManager != nil {
				ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutBulk)
				if syncErr := restoreDBManager.GetAppDatabase().RebuildReadCache(ctx); syncErr != nil {
					if clearErr := restoreDBManager.GetAppDatabase().InvalidateReadCache(ctx); clearErr != nil {
						fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Restored data is remote-authoritative; cache could not be cleared: %v\n", clearErr)
					}
				}
				cancel()
			}
			return err
		}()
		if err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Restore operation failed: %v\n", err)
			requestExit(1)
		}
		controller := svcmgr.NewServiceManager(binaryName, "", paths.Config, paths.Data)
		command, detected := controller.SuggestedStartCommand()
		fmt.Println(restoreCompletionMessage(command, detected))

	case "mode":
		if arg != "production" && arg != "development" && arg != "debug" {
			fmt.Fprintf(os.Stderr, "Usage: %s --maintenance mode <production|development|debug>\n", binaryName)
			requestExit(2)
		}
		if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
			requestExit(1)
		}

		paths := config.GetAppPaths(configDir, dataDir)
		if err := config.SetServerMode(filepath.Join(paths.Config, "server.yml"), arg); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to update server mode: %v\n", err)
			requestExit(1)
		}
		fmt.Printf("Server mode set to %s. Restart the service to apply it: %s --service restart\n", arg, binaryName)

	case "setup":
		if arg != "" {
			fmt.Fprintf(os.Stderr, "Usage: %s --maintenance setup\n", binaryName)
			requestExit(2)
		}
		if err := handleMaintenanceSetup(configDir, dataDir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			requestExit(1)
		}

	case "compliance":
		// Per AI.md PART 5 "Compliance Routes": operators run
		// "--maintenance compliance report" for a compliance summary. Compliance
		// is configured entirely in server.yml; this reads the live config and
		// reports which regulatory standards are active.
		if arg != "" && arg != "report" {
			fmt.Printf(terminal.StatusIcon(false)+" Unknown compliance action: %s\n", arg)
			fmt.Printf("   Usage: %s --maintenance compliance report\n", binaryName)
			requestExit(1)
		}
		if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" "+err.Error())
			requestExit(1)
		}
		appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to load configuration: %v\n", err)
			requestExit(1)
		}
		requestID, err := newDataRequestID()
		if err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to create report ID: %v\n", err)
			requestExit(1)
		}
		if err := emitDataAudit(configDir, dataDir, "compliance.report_generated", requestID, map[string]interface{}{"report_type": "compliance"}); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to audit compliance report: %v\n", err)
			requestExit(1)
		}
		printComplianceReport(appConfig, config.GetAppPaths(configDir, dataDir).Data)

	case "pgp":
		// Per AI.md PART 12 "GPG Keypair Management": keypair actions run through
		// the --maintenance dispatcher, authorized like other sensitive operations.
		handlePGPMaintenance(arg, configDir, dataDir)

	case "secret":
		// Per AI.md PART 11 "Secret Rotation": installation_secret and
		// encryption_key rotate through the same sensitive-operation flow
		// (operator token OR root + typed confirmation).
		if err := handleMaintenanceSecret(arg, configDir, dataDir); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" "+err.Error())
			requestExit(1)
		}

	case "token":
		// Per AI.md "Operator revocation": token revoke/list are operator-only.
		if err := handleMaintenanceToken(arg, configDir, dataDir); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" "+err.Error())
			requestExit(1)
		}

	case "data":
		// Per AI.md "Compliance-Specific Behaviors": GDPR data export/delete.
		if err := handleMaintenanceData(arg, configDir, dataDir); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" "+err.Error())
			requestExit(1)
		}

	case "security":
		if err := handleMaintenanceSecurity(arg, configDir, dataDir); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" "+err.Error())
			requestExit(securityExitCode(err))
		}

	case "email":
		if err := handleMaintenanceEmail(arg, configDir, dataDir); err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" "+err.Error())
			requestExit(emailExitCode(err))
		}

	case "--help", "help", "-h":
		// Per AI.md PART 8: --maintenance --help prints help and exits 0
		fmt.Printf(`Maintenance Commands:
  %s --maintenance backup [file]      Create backup (uses configured password)
      backup test [file]               Verify archive without touching live data
  %s --maintenance restore [file]     Restore from backup (prompts if encrypted)
  %s --maintenance update             Check and apply updates
  %s --maintenance mode <production|development|debug>  Set server mode
  %s --maintenance compliance report  Show regulatory compliance summary
  %s --maintenance pgp <action>       Manage the security PGP keypair
  %s --maintenance secret rotate <n>  Rotate installation_secret or encryption_key
  %s --maintenance token list         List active API tokens (prefix + resource)
  %s --maintenance security <action>  Manage coordinated-disclosure reports
  %s --maintenance email test         Send a test email (requires working SMTP)
  %s --maintenance email test --dry-run  Validate and preview all templates
  %s --maintenance token revoke <pfx> Revoke a specific API token by prefix
  %s --maintenance data export --owner <prefix> [--output FILE]
                                      Export one owner's data (GDPR)
  %s --maintenance data delete --owner <prefix> [--yes]
                                      Delete one owner's data (GDPR erasure)
  %s --maintenance setup              Initialize or inspect configuration

PGP actions (AI.md PART 12 "GPG Keypair Management"):
  generate                            Generate the security keypair
  rotate                              Rotate the keypair (cross-signs, 30-day grace)
  publish                             Publish the public key to configured keyservers
  export public [path]                Write the public key (stdout if omitted)
  export private <path>               Write the decrypted private key (0600, audited, 1/hour)
  import <file>                       Import an existing private key (identity checked)
  delete                              Delete the keypair (irreversible, typed confirmation)

Secret actions (AI.md PART 11 "Secret Rotation"):
  rotate installation_secret          New 32-byte secret; re-encrypts PGP key (7-day grace)
  rotate encryption_key               New AES-256-GCM key; re-encrypts at-rest data (30-day grace)

Token actions (operator-only):
  list                                Show prefix, resource, and expiry for active tokens
  revoke <prefix>                     Revoke the token matching <prefix>

Data actions (AI.md GDPR/CCPA):
  export [--out <file>]               Write a JSON export of all stored data
  delete                              Erase personal data; audit log retained

Per AI.md PART 21 the backup password is never passed on the command line.
Scheduled and manual backups use the configured password; restore and backup
test prompt only when the selected archive is encrypted.

Examples:
  %s --maintenance backup             # Backup to default location
  %s --maintenance backup backup.tar      # Backup to specific file
  %s --maintenance restore            # Restore from most recent
  %s --maintenance restore backup.tar.gz.enc  # Restore an encrypted archive
  %s --maintenance mode development   # Set configured server mode
  %s --maintenance pgp generate       # Generate the security keypair
  %s --maintenance pgp rotate         # Rotate the security keypair
  %s --maintenance pgp publish        # Publish the public key to keyservers
`, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName,
			binaryName, binaryName, binaryName, binaryName, binaryName, binaryName,
			binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName,
			binaryName, binaryName, binaryName, binaryName)
		requestExit(0)

	default:
		fmt.Printf(terminal.StatusIcon(false)+" Unknown maintenance command: %s\n", cmd)
		fmt.Printf("\nUsage: %s --maintenance [backup|restore|update|mode|setup|pgp|security|secret|token|data|compliance|scheduler|email|tor|--help]\n\nRun '%s --maintenance --help' for detailed help.\n", binaryName, binaryName)
		requestExit(1)
	}
}

// handlePGPMaintenance implements "--maintenance pgp <action>" per AI.md PART 12
// "GPG Keypair Management". Keypair actions are sensitive operations, authorized
// the same way as other --maintenance sensitive operations (server.token OR root).
func handlePGPMaintenance(arg, configDir, dataDir string) {
	binaryName := filepath.Base(os.Args[0])
	fields := strings.Fields(arg)
	action := ""
	if len(fields) > 0 {
		action = fields[0]
	}

	switch action {
	case "generate":
		if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
			requestExit(1)
		}
		pgpGenerate(configDir, dataDir)

	case "rotate":
		if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
			requestExit(1)
		}
		pgpRotate(configDir, dataDir)

	case "publish":
		if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
			requestExit(1)
		}
		pgpPublish(configDir, dataDir)

	case "export":
		target := ""
		if len(fields) > 1 {
			target = fields[1]
		}
		outPath := ""
		if len(fields) > 2 {
			outPath = fields[2]
		}
		switch target {
		case "public":
			pgpExportPublic(configDir, dataDir, outPath)
		case "private":
			if outPath == "" {
				fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" A destination path is required for a private key export.")
				fmt.Printf("   Usage: %s --maintenance pgp export private <path>\n", binaryName)
				requestExit(1)
			}
			if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
				fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
				requestExit(1)
			}
			pgpExportPrivate(configDir, dataDir, outPath)
		default:
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Unsupported export target: %q\n", target)
			fmt.Printf("   Usage: %s --maintenance pgp export <public|private> [path]\n", binaryName)
			requestExit(1)
		}

	case "import":
		inPath := ""
		if len(fields) > 1 {
			inPath = fields[1]
		}
		if inPath == "" {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" A source file is required to import a private key.")
			fmt.Printf("   Usage: %s --maintenance pgp import <file>\n", binaryName)
			requestExit(1)
		}
		if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
			requestExit(1)
		}
		pgpImport(configDir, dataDir, inPath)

	case "delete":
		if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
			requestExit(1)
		}
		pgpDelete(configDir, dataDir)

	default:
		fmt.Printf(terminal.StatusIcon(false)+" Unknown pgp action: %q\n", action)
		fmt.Printf("   Usage: %s --maintenance pgp [generate|rotate|publish|export <public|private> [path]|import <file>|delete]\n", binaryName)
		requestExit(1)
	}
}

// pgpGenerate generates the project security keypair and reports the result,
// exiting non-zero on failure (AI.md PART 12 "Generate").
func pgpGenerate(configDir, dataDir string) {
	kp, identityName, securityContact, pubKeyPath, err := pgpGenerateCore(configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(1)
	}
	if _, publishErr := pgpPublishCore(configDir, dataDir); publishErr != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Keypair generated; keyserver retry is scheduled: %v\n", publishErr)
	}
	fmt.Println(terminal.StatusIcon(true) + " Security PGP keypair generated.")
	fmt.Printf("   Identity:    %s <%s>\n", identityName, securityContact)
	fmt.Printf("   Fingerprint: %s\n", kp.Fingerprint)
	fmt.Printf("   Expires:     %s\n", kp.ExpiresAt.Format("2006-01-02"))
	fmt.Printf("   Public key:  %s\n", pubKeyPath)
}

// pgpGenerateCore generates the project security keypair, writes it under
// {config_dir}/security/, records metadata in the DB, and flips the config
// flags that expose the public key (AI.md PART 12 "Generate"). It returns the
// keypair, its identity, and the public-key path, or an error.
func pgpGenerateCore(configDir, dataDir string) (kp *pgp.Keypair, identityName, securityContact, pubKeyPath string, err error) {
	appConfig, configPath, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("failed to load configuration: %w", err)
	}

	securityContact = appConfig.Server.Contact.Security.Email
	if securityContact == "" {
		return nil, "", "", "", fmt.Errorf("no security contact configured: set server.contact.security.email in server.yml before generating a keypair")
	}
	appName := appConfig.Server.Branding.Title
	if appName == "" {
		appName = "VidVeil"
	}
	identityName = appName + " Security"

	paths := config.GetAppPaths(configDir, dataDir)
	secret, err := loadInstallationSecretForConfig(appConfig, configDir, dataDir)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("failed to load installation secret: %w", err)
	}

	kp, err = pgp.GenerateKeypair(identityName, securityContact, pgp.DefaultValidity)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("failed to generate keypair: %w", err)
	}
	if err := pgp.WriteKeypair(paths.Config, kp, secret); err != nil {
		return nil, "", "", "", fmt.Errorf("failed to write keypair: %w", err)
	}

	dbMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("failed to open database: %w", err)
	}
	defer func() { _ = dbMgr.Close() }()
	if err := dbMgr.RunMigrations(); err != nil {
		return nil, "", "", "", fmt.Errorf("failed to run migrations: %w", err)
	}
	if err := pgp.SaveKeypairMeta(dbMgr.GetAppDatabase(), kp); err != nil {
		return nil, "", "", "", fmt.Errorf("failed to record keypair metadata: %w", err)
	}

	appConfig.Web.Security.PublishPGPKey = true
	setPGPKeyURLFromDetectedHost(appConfig)
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Keypair generated but failed to update config: %v\n", err)
	}

	pubKeyPath = filepath.Join(pgp.SecurityDir(paths.Config), pgp.PublicKeyFile)
	return kp, identityName, securityContact, pubKeyPath, nil
}

// pgpRotate generates a fresh security keypair, cross-signs it with the outgoing
// key, archives the old key for the grace window, and reports the result,
// exiting non-zero on failure (AI.md PART 12 "Rotate").
func pgpRotate(configDir, dataDir string) {
	res, err := pgpRotateCore(configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(1)
	}
	if publishResult, publishErr := pgpPublishCore(configDir, dataDir); publishErr != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Rotation succeeded; keyserver publication will retry: %v\n", publishErr)
	} else if len(publishResult.published) == 0 {
		fmt.Println(terminal.WarningIcon() + " No keyservers configured; rotation key was not published.")
	}
	fmt.Println(terminal.StatusIcon(true) + " Security PGP keypair rotated.")
	fmt.Printf("   Identity:        %s <%s>\n", res.identityName, res.securityContact)
	fmt.Printf("   New fingerprint: %s\n", res.newFingerprint)
	if res.oldFingerprint != "" {
		fmt.Printf("   Old fingerprint: %s\n", res.oldFingerprint)
	}
	fmt.Printf("   Expires:         %s\n", res.expiresAt.Format("2006-01-02"))
	fmt.Printf("   Public key:      %s\n", res.pubKeyPath)
	fmt.Printf("   Old key kept:    %s (valid until %s for in-flight reports)\n",
		res.archiveDir, res.graceUntil.Format("2006-01-02"))
	fmt.Printf("   Next: run '%s --maintenance pgp publish' to push the new key to keyservers.\n",
		filepath.Base(os.Args[0]))
}

// pgpRotateResult carries the outcome of a rotation for reporting.
type pgpRotateResult struct {
	identityName    string
	securityContact string
	newFingerprint  string
	oldFingerprint  string
	expiresAt       time.Time
	pubKeyPath      string
	archiveDir      string
	graceUntil      time.Time
}

// pgpRotateCore generates a new keypair, signs its public key with the outgoing
// private key, archives the previous keypair for RotationGracePeriod, installs
// the new keypair, and updates DB metadata and config (AI.md PART 12 "Rotate":
// "Generates a new keypair, signs the new pubkey with the old key ... Old key
// stays valid for 30 days for in-flight reports"). Keyserver publishing is a
// separate step (`--maintenance pgp publish`).
func pgpRotateCore(configDir, dataDir string) (*pgpRotateResult, error) {
	appConfig, configPath, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to load configuration: %w", err)
	}

	securityContact := appConfig.Server.Contact.Security.Email
	if securityContact == "" {
		return nil, fmt.Errorf("no security contact configured: set server.contact.security.email in server.yml before rotating a keypair")
	}
	appName := appConfig.Server.Branding.Title
	if appName == "" {
		appName = "VidVeil"
	}
	identityName := appName + " Security"

	paths := config.GetAppPaths(configDir, dataDir)
	secret, err := loadInstallationSecretForConfig(appConfig, configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to load installation secret: %w", err)
	}

	oldPriv, err := pgp.LoadPrivateKey(paths.Config, secret)
	if err != nil {
		return nil, fmt.Errorf("no existing keypair to rotate (run 'pgp generate' first): %w", err)
	}

	dbMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	defer func() { _ = dbMgr.Close() }()
	if err := dbMgr.RunMigrations(); err != nil {
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}
	oldMeta, err := pgp.GetKeypairMeta(dbMgr.GetAppDatabase())
	if err != nil {
		return nil, fmt.Errorf("failed to read current keypair metadata: %w", err)
	}
	oldFingerprint := ""
	if oldMeta != nil {
		oldFingerprint = oldMeta.Fingerprint
	}

	newKP, err := pgp.GenerateKeypair(identityName, securityContact, pgp.DefaultValidity)
	if err != nil {
		return nil, fmt.Errorf("failed to generate new keypair: %w", err)
	}
	crossSigned, err := pgp.CrossSignPublicKey(newKP.PublicArmored, oldPriv)
	if err != nil {
		return nil, fmt.Errorf("failed to cross-sign new public key: %w", err)
	}
	newKP.PublicArmored = crossSigned

	rotatedAt := time.Now().UTC()
	unlockSubmissions := secreport.LockKeyRotation()
	defer unlockSubmissions()
	if _, err := pgp.CleanupRetiredPrivateKey(paths.Config, rotatedAt); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(pgp.SecurityDir(paths.Config), pgp.RetiredPrivateKeyFile)); err == nil {
		return nil, fmt.Errorf("previous PGP key is still inside its 30-day retention window")
	}
	if err := pgp.WriteStagedKeypair(paths.Config, newKP, secret); err != nil {
		return nil, fmt.Errorf("failed to stage rotated keypair: %w", err)
	}
	rotationCtx, cancelRotation := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelRotation()
	err = dbMgr.GetAppDatabase().Write(rotationCtx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(rotationCtx, `UPDATE security_reports SET updated_at = updated_at WHERE tracking_id = ''`); err != nil {
			return fmt.Errorf("lock security report key rotation: %w", err)
		}
		if err := secreport.ReencryptPGPBodies(rotationCtx, tx, oldPriv, newKP.PublicArmored); err != nil {
			return err
		}
		if _, err := tx.ExecContext(rotationCtx, `DELETE FROM pgp_keypair`); err != nil {
			return fmt.Errorf("update PGP rotation marker: %w", err)
		}
		if _, err := tx.ExecContext(rotationCtx, `INSERT INTO pgp_keypair (fingerprint,created_at,expires_at,last_rotated_at,keyservers_published,revoked) VALUES (?,?,?,?,?,0)`, newKP.Fingerprint, newKP.CreatedAt.UTC(), newKP.ExpiresAt.UTC(), rotatedAt, "[]"); err != nil {
			return fmt.Errorf("write PGP rotation fingerprint marker: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("PGP rotation transaction outcome is uncertain; staged recovery will reconcile it: %w", err)
	}
	if err := pgp.InstallStagedKeypair(paths.Config); err != nil {
		return nil, fmt.Errorf("PGP rotation committed but staged key install is pending startup recovery: %w", err)
	}
	archiveDir := filepath.Join(pgp.SecurityDir(paths.Config), pgp.RetiredPrivateKeyFile)

	appConfig.Web.Security.PublishPGPKey = true
	setPGPKeyURLFromDetectedHost(appConfig)
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Keypair rotated but failed to update config: %v\n", err)
	}

	return &pgpRotateResult{
		identityName:    identityName,
		securityContact: securityContact,
		newFingerprint:  newKP.Fingerprint,
		oldFingerprint:  oldFingerprint,
		expiresAt:       newKP.ExpiresAt,
		pubKeyPath:      filepath.Join(pgp.SecurityDir(paths.Config), pgp.PublicKeyFile),
		archiveDir:      archiveDir,
		graceUntil:      rotatedAt.Add(pgp.RotationGracePeriod),
	}, nil
}

// pgpPublishResult carries the outcome of a keyserver publish for reporting.
type pgpPublishResult struct {
	published []pgp.KeyserverState
	attempted int
}

// pgpPublish submits the security public key to the configured keyservers and
// reports the result, exiting non-zero on failure (AI.md PART 12 "Publish to
// keyservers").
func pgpPublish(configDir, dataDir string) {
	res, err := pgpPublishCore(configDir, dataDir)
	if err != nil {
		if res != nil {
			for _, st := range res.published {
				fmt.Printf(terminal.StatusIcon(true)+" Published to %s\n", st.URL)
			}
		}
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(1)
	}
	if len(res.published) == 0 {
		if res.attempted == 0 {
			fmt.Println(terminal.WarningIcon() + " No keyservers configured; nothing published.")
		} else {
			fmt.Println(terminal.WarningIcon() + " No keyserver submissions are due; any pending retries remain scheduled.")
		}
		return
	}
	fmt.Printf(terminal.StatusIcon(true)+" Published the security public key to %d keyserver(s):\n", len(res.published))
	for _, st := range res.published {
		fmt.Printf("   %s (at %s)\n", st.URL, st.PublishedAt.Format(time.RFC3339))
	}
}

// pgpPublishCore loads the security public key and POSTs it to every keyserver
// in web.security.keyservers, persisting per-keyserver publish state to disk and
// the DB so a later restore does not double-submit (AI.md PART 12 "Publish to
// keyservers" and PART 21 "Backup Integration"). Partial success is possible:
// the returned result carries the servers that accepted the key even when err
// is non-nil.
func pgpPublishCore(configDir, dataDir string) (*pgpPublishResult, error) {
	return pgpPublishCoreWithPublisherContext(context.Background(), configDir, dataDir, pgp.PublishToKeyserversWithState)
}

func pgpKeyserverRetry(ctx context.Context, configDir, dataDir string) error {
	return pgpKeyserverRetryWithPublisherContext(ctx, configDir, dataDir, pgp.PublishToKeyserversWithState)
}

func pgpKeyserverRetryWithPublisherContext(ctx context.Context, configDir, dataDir string, publish func(context.Context, []byte, string, []string, []pgp.KeyserverState) ([]pgp.KeyserverState, []pgp.KeyserverState, error)) error {
	if _, err := pgp.LoadPublicKey(configDir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("load public key for keyserver retry: %w", err)
	}
	_, err := pgpPublishCoreWithPublisherContextMode(ctx, configDir, dataDir, publish, true)
	return err
}

func pgpPublishCoreWithPublisher(configDir, dataDir string, publish func(context.Context, []byte, string, []string, []pgp.KeyserverState) ([]pgp.KeyserverState, []pgp.KeyserverState, error)) (*pgpPublishResult, error) {
	return pgpPublishCoreWithPublisherContext(context.Background(), configDir, dataDir, publish)
}

func pgpPublishCoreWithPublisherContext(ctx context.Context, configDir, dataDir string, publish func(context.Context, []byte, string, []string, []pgp.KeyserverState) ([]pgp.KeyserverState, []pgp.KeyserverState, error)) (*pgpPublishResult, error) {
	return pgpPublishCoreWithPublisherContextMode(ctx, configDir, dataDir, publish, false)
}

func pgpPublishCoreWithPublisherContextMode(ctx context.Context, configDir, dataDir string, publish func(context.Context, []byte, string, []string, []pgp.KeyserverState) ([]pgp.KeyserverState, []pgp.KeyserverState, error), retryOnly bool) (*pgpPublishResult, error) {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to load configuration: %w", err)
	}

	paths := config.GetAppPaths(configDir, dataDir)
	pub, err := pgp.LoadPublicKey(paths.Config)
	if err != nil {
		return nil, fmt.Errorf("no public key found (run 'pgp generate' first): %w", err)
	}

	keyservers := appConfig.Web.Security.Keyservers
	if len(keyservers) == 0 {
		return &pgpPublishResult{}, nil
	}
	previous, err := pgp.LoadKeyserverState(paths.Config)
	if err != nil {
		return nil, err
	}
	if retryOnly && !hasDueKeyserverRetry(previous, "", keyservers, time.Now()) {
		return &pgpPublishResult{}, nil
	}

	dbMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	defer func() { _ = dbMgr.Close() }()
	if err := dbMgr.RunMigrations(); err != nil {
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}
	meta, err := pgp.GetKeypairMeta(dbMgr.GetAppDatabase())
	if err != nil {
		return nil, fmt.Errorf("failed to read keypair metadata: %w", err)
	}
	if meta == nil {
		return nil, fmt.Errorf("keypair metadata is unavailable")
	}
	legacyPublished := make(map[string]struct{}, len(meta.KeyserversPublished))
	for _, state := range meta.KeyserversPublished {
		legacyPublished[state.URL] = struct{}{}
	}
	currentState := make([]pgp.KeyserverState, 0, len(previous))
	for _, state := range previous {
		if state.Fingerprint == "" {
			if _, wasPublished := legacyPublished[state.URL]; !wasPublished {
				continue
			}
			state.Fingerprint = meta.Fingerprint
		}
		currentState = append(currentState, state)
	}
	if retryOnly && !hasDueKeyserverRetry(currentState, meta.Fingerprint, keyservers, time.Now()) {
		return &pgpPublishResult{}, nil
	}
	states, published, pubErr := publish(ctx, pub, meta.Fingerprint, keyservers, currentState)
	res := &pgpPublishResult{published: published, attempted: len(keyservers)}

	if err := pgp.WriteKeyserverState(paths.Config, states); err != nil {
		return res, fmt.Errorf("failed to write keyserver state: %w", err)
	}
	if len(published) > 0 {
		var allPublished []pgp.KeyserverState
		for _, state := range states {
			if state.Fingerprint == meta.Fingerprint && !state.PublishedAt.IsZero() {
				allPublished = append(allPublished, state)
			}
		}
		if err := pgp.UpdateKeyserversPublished(dbMgr.GetAppDatabase(), allPublished); err != nil {
			return res, fmt.Errorf("published but failed to record keyserver state: %w", err)
		}
	}

	if pubErr != nil {
		return res, pubErr
	}
	return res, nil
}

func hasDueKeyserverRetry(states []pgp.KeyserverState, fingerprint string, keyservers []string, now time.Time) bool {
	configured := make(map[string]struct{}, len(keyservers))
	for _, keyserver := range keyservers {
		if keyserver = strings.TrimSpace(keyserver); keyserver != "" {
			configured[keyserver] = struct{}{}
		}
	}
	for _, state := range states {
		if (fingerprint != "" && state.Fingerprint != fingerprint) || !state.PublishedAt.IsZero() || state.Permanent || state.NextAttempt == nil || now.Before(*state.NextAttempt) {
			continue
		}
		if _, ok := configured[strings.TrimSpace(state.URL)]; ok {
			return true
		}
	}
	return false
}

// pgpExportPublic writes the armored public key to outPath, or stdout if empty,
// exiting non-zero on failure (AI.md PART 12 "Export public key").
func pgpExportPublic(configDir, dataDir, outPath string) {
	pub, err := pgpExportPublicCore(configDir, dataDir, outPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(1)
	}
	if outPath == "" {
		_, _ = os.Stdout.Write(pub)
		return
	}
	fmt.Printf(terminal.StatusIcon(true)+" Public key written to %s\n", outPath)
}

// pgpExportPublicCore loads the armored public key and, when outPath is set,
// writes it there (0644). Reading the public key is not sensitive. When outPath
// is empty it returns the key bytes for the caller to emit.
func pgpExportPublicCore(configDir, dataDir, outPath string) ([]byte, error) {
	paths := config.GetAppPaths(configDir, dataDir)
	pub, err := pgp.LoadPublicKey(paths.Config)
	if err != nil {
		return nil, fmt.Errorf("no public key found (run 'pgp generate' first): %w", err)
	}
	if outPath == "" {
		return pub, nil
	}
	if err := os.WriteFile(outPath, pub, 0o644); err != nil {
		return nil, fmt.Errorf("failed to write public key: %w", err)
	}
	return pub, nil
}

// privateExportWindow is the minimum interval between private-key exports for a
// single operator, per AI.md PART 12 ("rate-limited to 1 per hour per operator").
const privateExportWindow = time.Hour

// privateExportStateName is the on-disk record of the last private-key export per
// operator, kept in the security dir alongside the keypair so the rate limit
// survives across CLI invocations.
const privateExportStateName = "private_export.state"

// pgpExportPrivate exports the decrypted private key to outPath after the caller
// has already run the sensitive-operation gate. It prompts the operator for the
// mandatory reason text, enforces the per-operator rate limit, writes the key at
// mode 0600, and emits a security.private_key_exported audit event (AI.md PART 12
// "Export private key"). It exits non-zero on any failure.
func pgpExportPrivate(configDir, dataDir, outPath string) {
	operator := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		operator = u.Username
	}

	reason := promptLine("Reason for exporting the private key (required): ")
	if reason == "" {
		fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" A reason is required to export the private key.")
		requestExit(1)
	}

	if err := pgpExportPrivateCore(configDir, dataDir, outPath, operator, localOperatorIP(), reason, time.Now().UTC()); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(1)
	}
	fmt.Printf(terminal.StatusIcon(true)+" Private key exported to %s (mode 0600).\n", outPath)
	fmt.Println(terminal.WarningIcon() + " This file contains the decrypted private key. Store it securely and delete it when no longer needed.")
}

// pgpExportPrivateCore enforces the per-operator rate limit, decrypts and writes
// the private key at mode 0600, records the export timestamp, and audits the
// event. now is passed in so the rate limit is deterministically testable.
func pgpExportPrivateCore(configDir, dataDir, outPath, operator, operatorIP, reason string, now time.Time) error {
	paths := config.GetAppPaths(configDir, dataDir)
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	if err := checkPrivateExportRateLimit(paths.Config, operator, now); err != nil {
		return err
	}

	secret, err := loadInstallationSecretForConfig(appConfig, configDir, dataDir)
	if err != nil {
		return fmt.Errorf("failed to load installation secret: %w", err)
	}
	priv, err := pgp.LoadPrivateKey(paths.Config, secret)
	if err != nil {
		return fmt.Errorf("no private key found (run 'pgp generate' first): %w", err)
	}

	if dir := filepath.Dir(outPath); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("failed to create destination directory: %w", err)
		}
	}
	if err := os.WriteFile(outPath, priv, 0o600); err != nil {
		return fmt.Errorf("failed to write private key: %w", err)
	}

	if err := recordPrivateExport(paths.Config, operator, now); err != nil {
		return fmt.Errorf("private key written but failed to record export state: %w", err)
	}

	emitPrivateExportAudit(configDir, dataDir, operator, operatorIP, reason, outPath)
	return nil
}

// checkPrivateExportRateLimit rejects a private-key export when this operator
// exported within privateExportWindow of now (AI.md PART 12 "1 per hour per
// operator"). A missing or unreadable state file means no prior export.
func checkPrivateExportRateLimit(configDir, operator string, now time.Time) error {
	state, err := loadPrivateExportState(configDir)
	if err != nil {
		return err
	}
	last, ok := state[operator]
	if !ok {
		return nil
	}
	lastAt, err := time.Parse(time.RFC3339, last)
	if err != nil {
		return nil
	}
	if elapsed := now.Sub(lastAt); elapsed < privateExportWindow {
		wait := (privateExportWindow - elapsed).Round(time.Minute)
		return fmt.Errorf("rate limited: this operator exported the private key less than an hour ago; try again in %s", wait)
	}
	return nil
}

// recordPrivateExport stamps now as this operator's most recent private-key
// export in the state file (mode 0600).
func recordPrivateExport(configDir, operator string, now time.Time) error {
	state, err := loadPrivateExportState(configDir)
	if err != nil {
		return err
	}
	state[operator] = now.Format(time.RFC3339)

	dir := pgp.SecurityDir(configDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create security dir: %w", err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("marshal export state: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, privateExportStateName), data, 0o600); err != nil {
		return fmt.Errorf("write export state: %w", err)
	}
	return nil
}

// loadPrivateExportState reads the per-operator private-key export timestamps. A
// missing file yields an empty map; a malformed file is a hard error so a
// corrupt state cannot silently defeat the rate limit.
func loadPrivateExportState(configDir string) (map[string]string, error) {
	path := filepath.Join(pgp.SecurityDir(configDir), privateExportStateName)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("read export state: %w", err)
	}
	state := map[string]string{}
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("parse export state: %w", err)
	}
	return state, nil
}

// emitPrivateExportAudit writes the security.private_key_exported audit event,
// including the operator IP and typed reason (AI.md PART 12). Audit failures are
// non-fatal: the key was already exported, so we warn rather than error.
func emitPrivateExportAudit(configDir, dataDir, operator, operatorIP, reason, outPath string) {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" private key exported but audit log unavailable: %v\n", err)
		return
	}
	logger, closeLogger, err := newCLIAuditLogger(appConfig, configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" private key exported but audit log unavailable: %v\n", err)
		return
	}
	defer closeLogger()
	logger.Audit("security.private_key_exported", operator, "operator", operatorIP, "success",
		map[string]interface{}{"reason": reason, "path": outPath})
}

// localOperatorIP identifies local CLI audit events without inventing a remote
// address for an operation that has no network peer.
func localOperatorIP() string {
	return "local"
}

// pgpImportResult carries the outcome of a private-key import for reporting.
type pgpImportResult struct {
	identityName  string
	identityEmail string
	fingerprint   string
	expiresAt     time.Time
	pubKeyPath    string
}

// pgpImport imports an existing armored private key from a local file and
// reports the result, exiting non-zero on failure or an unconfirmed identity
// mismatch (AI.md PART 12 "Import private key").
func pgpImport(configDir, dataDir, inPath string) {
	res, err := pgpImportCore(configDir, dataDir, inPath, promptImportOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(1)
	}
	if res == nil {
		fmt.Println(terminal.WarningIcon() + " Import aborted: identity mismatch was not confirmed.")
		requestExit(1)
	}
	fmt.Println(terminal.StatusIcon(true) + " Security PGP private key imported.")
	fmt.Printf("   Identity:    %s <%s>\n", res.identityName, res.identityEmail)
	fmt.Printf("   Fingerprint: %s\n", res.fingerprint)
	fmt.Printf("   Expires:     %s\n", res.expiresAt.Format("2006-01-02"))
	fmt.Printf("   Public key:  %s\n", res.pubKeyPath)
}

// pgpImportCore reads and parses the armored private key at inPath, validates its
// identity against the project's expected identity (calling confirmMismatch on a
// mismatch so the operator can override), then installs the keypair, records its
// metadata, and re-enables publishing (AI.md PART 12 "Import private key"). It
// returns nil result with nil error when a mismatch is declined. confirmMismatch
// is injected so the identity-gate is testable without a terminal.
func pgpImportCore(configDir, dataDir, inPath string, confirmMismatch func(expected, got string) bool) (*pgpImportResult, error) {
	armored, err := os.ReadFile(inPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read private key file: %w", err)
	}
	kp, name, email, err := pgp.ParsePrivateKey(armored)
	if err != nil {
		return nil, fmt.Errorf("failed to parse private key: %w", err)
	}

	appConfig, configPath, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to load configuration: %w", err)
	}
	appName := appConfig.Server.Branding.Title
	if appName == "" {
		appName = "VidVeil"
	}
	expectedName := appName + " Security"
	expectedEmail := appConfig.Server.Contact.Security.Email
	if name != expectedName || (expectedEmail != "" && email != expectedEmail) {
		expected := fmt.Sprintf("%s <%s>", expectedName, expectedEmail)
		got := fmt.Sprintf("%s <%s>", name, email)
		if confirmMismatch == nil || !confirmMismatch(expected, got) {
			return nil, nil
		}
	}

	paths := config.GetAppPaths(configDir, dataDir)
	secret, err := loadInstallationSecretForConfig(appConfig, configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to load installation secret: %w", err)
	}
	if err := pgp.WriteKeypair(paths.Config, kp, secret); err != nil {
		return nil, fmt.Errorf("failed to write keypair: %w", err)
	}

	dbMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	defer func() { _ = dbMgr.Close() }()
	if err := dbMgr.RunMigrations(); err != nil {
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}
	if err := pgp.SaveKeypairMeta(dbMgr.GetAppDatabase(), kp); err != nil {
		return nil, fmt.Errorf("failed to record keypair metadata: %w", err)
	}

	appConfig.Web.Security.PublishPGPKey = true
	setPGPKeyURLFromDetectedHost(appConfig)
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Key imported but failed to update config: %v\n", err)
	}

	operator := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		operator = u.Username
	}
	emitPrivateImportAudit(configDir, dataDir, operator, localOperatorIP(), inPath, kp.Fingerprint)

	return &pgpImportResult{
		identityName:  name,
		identityEmail: email,
		fingerprint:   kp.Fingerprint,
		expiresAt:     kp.ExpiresAt,
		pubKeyPath:    filepath.Join(pgp.SecurityDir(paths.Config), pgp.PublicKeyFile),
	}, nil
}

// promptImportOverride warns about an identity mismatch and asks the operator to
// confirm the import (AI.md PART 12 "warns on mismatch — operator can override").
func promptImportOverride(expected, got string) bool {
	fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Imported key identity %q does not match the expected identity %q.\n", got, expected)
	ans := strings.ToLower(promptLine("Import anyway? [y/N]: "))
	return ans == "y" || ans == "yes"
}

// emitPrivateImportAudit writes the security.private_key_imported audit event for
// the sensitive-operation import flow (AI.md PART 5 sensitive operations). Audit
// failures are non-fatal: the key was already imported, so we warn rather than error.
func emitPrivateImportAudit(configDir, dataDir, operator, operatorIP, inPath, fingerprint string) {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" private key imported but audit log unavailable: %v\n", err)
		return
	}
	logger, closeLogger, err := newCLIAuditLogger(appConfig, configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" private key imported but audit log unavailable: %v\n", err)
		return
	}
	defer closeLogger()
	logger.Audit("security.private_key_imported", operator, "operator", operatorIP, "success",
		map[string]interface{}{"source": inPath, "fingerprint": fingerprint})
}

// pgpDelete permanently deletes the security keypair after the caller has run the
// sensitive-operation gate. It warns that in-flight encrypted reports become
// un-decryptable, requires a typed confirmation, and reports the result (AI.md
// PART 12 "Delete"). It exits non-zero on failure or an unconfirmed deletion.
func pgpDelete(configDir, dataDir string) {
	done, err := pgpDeleteCore(configDir, dataDir, promptDeleteConfirm)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(1)
	}
	if !done {
		fmt.Println(terminal.WarningIcon() + " Deletion aborted: confirmation not provided.")
		requestExit(1)
	}
	fmt.Println(terminal.StatusIcon(true) + " Security PGP keypair deleted.")
	fmt.Println("   Publishing disabled and the Encryption: line removed from security.txt.")
}

// pgpDeleteCore deletes both key files, marks the keypair revoked in the DB (the
// fingerprint stays for audit history), and clears the publishing config so the
// Encryption: line drops out of the dynamically generated security.txt (AI.md
// PART 12 "Delete"). confirm is injected so the typed-confirmation gate is
// testable without a terminal; it returns nil,false with no error when declined.
func pgpDeleteCore(configDir, dataDir string, confirm func() bool) (bool, error) {
	appConfig, configPath, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return false, fmt.Errorf("failed to load configuration: %w", err)
	}
	paths := config.GetAppPaths(configDir, dataDir)

	dbMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return false, fmt.Errorf("failed to open database: %w", err)
	}
	defer func() { _ = dbMgr.Close() }()
	if err := dbMgr.RunMigrations(); err != nil {
		return false, fmt.Errorf("failed to run migrations: %w", err)
	}
	meta, err := pgp.GetKeypairMeta(dbMgr.GetAppDatabase())
	if err != nil {
		return false, fmt.Errorf("failed to read keypair metadata: %w", err)
	}

	if confirm == nil || !confirm() {
		return false, nil
	}

	if err := pgp.DeleteKeypair(paths.Config); err != nil {
		return false, fmt.Errorf("failed to delete key files: %w", err)
	}
	fingerprint := ""
	if meta != nil {
		fingerprint = meta.Fingerprint
		if err := pgp.MarkRevoked(dbMgr.GetAppDatabase()); err != nil {
			return false, fmt.Errorf("key files deleted but failed to mark revoked: %w", err)
		}
	}

	appConfig.Web.Security.PublishPGPKey = false
	appConfig.Web.Security.PGPKeyURL = ""
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Keys deleted but failed to update config: %v\n", err)
	}

	operator := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		operator = u.Username
	}
	emitPrivateDeleteAudit(configDir, dataDir, operator, localOperatorIP(), fingerprint)

	return true, nil
}

// promptDeleteConfirm warns that deletion is irreversible and that in-flight
// encrypted reports become un-decryptable, then requires the operator to type
// DELETE exactly (AI.md PART 12 "operator warned and must type confirmation").
func promptDeleteConfirm() bool {
	fmt.Fprintln(os.Stderr, terminal.WarningIcon()+" Deleting the security keypair is irreversible.")
	fmt.Fprintln(os.Stderr, "   In-flight encrypted security reports will become permanently un-decryptable.")
	return promptLine("Type DELETE to confirm: ") == "DELETE"
}

// emitPrivateDeleteAudit writes the security.private_key_deleted audit event for
// the sensitive-operation delete flow (AI.md PART 12 — the fingerprint stays in
// audit history). Audit failures are non-fatal: the keys are already gone, so we
// warn rather than error.
func emitPrivateDeleteAudit(configDir, dataDir, operator, operatorIP, fingerprint string) {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" keypair deleted but audit log unavailable: %v\n", err)
		return
	}
	logger, closeLogger, err := newCLIAuditLogger(appConfig, configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" keypair deleted but audit log unavailable: %v\n", err)
		return
	}
	defer closeLogger()
	logger.Audit("security.private_key_deleted", operator, "operator", operatorIP, "success",
		map[string]interface{}{"fingerprint": fingerprint})
}

// loadInstallationSecret opens the server database and returns the
// installation_secret used to derive the PGP private-key encryption key.
func loadInstallationSecret(dataDir string) ([]byte, error) {
	appConfig := config.DefaultAppConfig()
	appConfig.Runtime.DataDir = dataDir
	return loadInstallationSecretForConfig(appConfig, "", dataDir)
}

func loadInstallationSecretForConfig(appConfig *config.AppConfig, configDir, dataDir string) ([]byte, error) {
	dbMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = dbMgr.Close() }()
	if err := dbMgr.RunMigrations(); err != nil {
		return nil, fmt.Errorf("run migrations: %w", err)
	}
	secretsMgr := secret.NewManager(dbMgr.GetAppDatabase())
	if err := secretsMgr.EnsureSecrets(context.Background()); err != nil {
		return nil, fmt.Errorf("ensure secrets: %w", err)
	}
	return secretsMgr.GetInstallationSecret(context.Background())
}

// printComplianceReport writes a human-readable regulatory compliance summary to
// stdout per AI.md PART 5 ("Operators run ... --maintenance compliance report for
// a compliance summary"). Compliance is configured entirely in server.yml, so the
// report reflects the live config: which standards are enabled and the operational
// controls those toggles activate.
func printComplianceReport(appConfig *config.AppConfig, dataDirs ...string) {
	c := appConfig.Server.Compliance
	enabled := c.EnabledStandards()
	dataDir := ""
	if len(dataDirs) > 0 {
		dataDir = dataDirs[0]
	}

	fmt.Println("Compliance Report")
	fmt.Println("=================")
	fmt.Printf("Application: %s\n", appConfig.Server.Branding.Title)
	fmt.Printf("Generated:   %s\n", time.Now().Format("January 02, 2006 at 15:04:05 MST"))

	if dataDir != "" {
		printComplianceDataSummary(dataDir, appConfig)
	}
	fmt.Println("\nStandards:")
	for _, standard := range c.Standards() {
		state := "disabled"
		if standard.Enabled {
			state = "enabled"
		}
		fmt.Printf("  %s: %s\n", strings.ToUpper(standard.Key), state)
	}

	if len(enabled) == 0 {
		fmt.Println("Compliance mode: DISABLED")
		fmt.Println("No regulatory standards are enabled. Backups are optional and")
		fmt.Println("encryption is not mandatory. Enable standards under")
		fmt.Println("server.compliance in server.yml.")
		return
	}

	fmt.Println("Compliance mode: ENABLED")
	fmt.Println("\nActive controls (derived from enabled standards):")
	fmt.Println("  - Backup encryption is MANDATORY (--maintenance backup requires a password)")
	if c.GDPR || c.CCPA || c.LGPD {
		fmt.Println("  - Data-subject requests: --maintenance data export / data delete")
	}
	fmt.Println("  - Audit logging active for compliance.* events")
	fmt.Println("\nCompliance is configured in server.yml under server.compliance.")
}

func printComplianceDataSummary(dataDir string, appConfig *config.AppConfig) {
	paths := config.GetAppPaths("", dataDir)
	counts := map[string]string{"owners": "unavailable", "resources": "unavailable", "active tokens": "unavailable", "open security reports": "unavailable", "compliance events (30 days)": "unavailable"}
	driver := strings.ToLower(strings.TrimSpace(appConfig.Server.Database.Driver))
	remote := driver == "libsql" || driver == "turso"
	dbPath := config.SQLiteDatabasePath(appConfig.Server.Database.URL, paths.Data)
	var db *database.AppDatabase
	var closeDB func()
	if remote {
		if manager, err := openAuditMirrorDatabase(appConfig, "", dataDir); err == nil {
			db = manager.GetAppDatabase()
			closeDB = func() { _ = manager.Close() }
		}
	} else if _, err := os.Stat(dbPath); err == nil {
		if manager, err := database.NewSchemaManager(dbPath); err == nil {
			db = manager.GetAppDatabase()
			closeDB = func() { _ = manager.Close() }
		}
	}
	if db != nil {
		tablePrefix := ""
		if remote {
			tablePrefix = "srv_"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		queries := map[string]string{
			"owners":                      "SELECT COUNT(*) FROM " + tablePrefix + "owners",
			"resources":                   "SELECT COUNT(*) FROM " + tablePrefix + "favorites",
			"active tokens":               "SELECT COUNT(*) FROM " + tablePrefix + "api_tokens WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > CAST(strftime('%s','now') AS INTEGER))",
			"open security reports":       "SELECT COUNT(*) FROM " + tablePrefix + "security_reports WHERE status NOT IN ('closed','resolved','disclosed')",
			"compliance events (30 days)": "SELECT COUNT(*) FROM " + tablePrefix + "audit_log WHERE action LIKE 'compliance.%' AND timestamp >= CAST(strftime('%s','now','-30 days') AS INTEGER)",
		}
		_ = db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
			for label, query := range queries {
				var count int64
				if err := readDB.QueryRowContext(readCtx, query).Scan(&count); err == nil {
					counts[label] = strconv.FormatInt(count, 10)
				}
			}
			return nil
		})
		cancel()
		closeDB()
	}
	fmt.Println("\nData summary:")
	for _, label := range []string{"owners", "resources", "active tokens", "open security reports", "compliance events (30 days)"} {
		fmt.Printf("  %s: %s\n", label, counts[label])
	}
	retention := appConfig.Server.Privacy.Retention.Period
	if retention == "" {
		retention = "not configured"
	}
	fmt.Printf("Retention period: %s\n", retention)
	backupRetention := appConfig.Server.Backup.Retention
	fmt.Printf("Backup retention: daily=%d, weekly=%d, monthly=%d, yearly=%d, max_total_size=%s\n",
		backupRetention.MaxBackups, backupRetention.KeepWeekly, backupRetention.KeepMonthly,
		backupRetention.KeepYearly, backupRetention.MaxTotalSize)
	backupDir := paths.Backup
	lastBackup := "never"
	if entries, err := os.ReadDir(backupDir); err == nil {
		var newest time.Time
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), "vidveil_backup_") {
				continue
			}
			info, err := entry.Info()
			if err == nil && info.ModTime().After(newest) {
				newest = info.ModTime()
			}
		}
		if !newest.IsZero() {
			lastBackup = newest.Format("January 02, 2006 at 15:04:05 MST")
		}
	}
	fmt.Printf("Last backup: %s\n", lastBackup)
	auditPath := appConfig.Server.Logs.Audit.Filename
	if auditPath == "" {
		auditPath = "audit.log"
	}
	if !filepath.IsAbs(auditPath) {
		auditPath = filepath.Join(paths.Log, auditPath)
	}
	fmt.Printf("Audit log integrity: %s\n", logging.AuditLogIntegrity(auditPath, logging.AuditAnchorPath(auditPath)))
}

// isDBFirstRun returns true if the settings table has no rows, indicating first run.
// A missing or inaccessible table also counts as first run.
// Per AI.md PART 10
// all queries MUST have timeouts (5s for reads), so the query runs under an
// explicit context rather than the bare *sql.DB, which would block startup
// indefinitely if the database is unreachable or blocked.
func isDBFirstRun(db *database.AppDatabase) bool {
	firstRun, err := databaseHasNoSettings(db)
	return err != nil || firstRun
}

func databaseHasNoSettings(db *database.AppDatabase) (bool, error) {
	var count int
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		return readDB.QueryRowContext(readCtx, "SELECT COUNT(*) FROM settings").Scan(&count)
	})
	if err != nil {
		return false, err
	}
	return count == 0, nil
}

// authorizeRestore enforces AI.md PART 5 "Sensitive Operations" restore
// authorization flow:
//   - Empty database (first run) -> allowed, nothing to protect
//   - Root -> allowed (with a warning; caller proceeds)
//   - Service user ({project_name}) -> requires the operator token (server.token)
//   - Any other user -> rejected
func authorizeRestore(configDir, dataDir string) error {
	if isDatabaseEmpty(configDir, dataDir) {
		return nil
	}
	if system.IsRunningAsRoot() {
		fmt.Println(terminal.WarningIcon() + " Running as root: this will OVERWRITE all data.")
		return nil
	}
	return authorizeViaOperatorToken(configDir, dataDir,
		"This will OVERWRITE all data. Enter operator token to confirm: ")
}

// authorizeSensitiveOperation enforces AI.md PART 5 "Sensitive Operations" for
// operations with no empty-database exception (e.g. --maintenance mode):
//   - Root -> allowed (with a warning; caller proceeds)
//   - Service user ({project_name}) -> requires the operator token (server.token)
//   - Any other user -> rejected
func authorizeSensitiveOperation(configDir, dataDir string) error {
	if system.IsRunningAsRoot() {
		fmt.Println(terminal.WarningIcon() + " Running as root: this will change server behavior.")
		return nil
	}
	return authorizeViaOperatorToken(configDir, dataDir,
		"This will change server behavior. Enter operator token to confirm: ")
}

// authorizeViaOperatorToken is the shared service-user/operator-token tail of the
// PART 5 authorization flows: only the service user may be prompted for the
// operator token; any other non-root user is rejected outright.
func authorizeViaOperatorToken(configDir, dataDir, prompt string) error {
	// Fail closed: without a config directory the operator token cannot be
	// read, so the check below would have nothing to compare against. Treat it
	// as unauthorized rather than silently falling through to a default path.
	if configDir == "" {
		return fmt.Errorf("requires administrator authorization: no config directory to verify the operator token")
	}

	currentUser, err := user.Current()
	if err != nil || currentUser.Username != "vidveil" {
		return fmt.Errorf("requires administrator authorization\n   Run as root or provide the operator token")
	}

	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}
	if appConfig.Server.Token == "" {
		return fmt.Errorf("requires administrator authorization: no operator token configured")
	}

	token := promptPassword(prompt)
	sum := sha256.Sum256([]byte(token))
	expected := sha256.Sum256([]byte(appConfig.Server.Token))
	if subtle.ConstantTimeCompare(sum[:], expected[:]) != 1 {
		return fmt.Errorf("invalid operator token")
	}
	return nil
}

// isDatabaseEmpty reports whether the server database has no settings rows yet
// (fresh install / first run per AI.md PART 5). Configuration, connection, or
// query errors fail closed so restore authorization continues through its
// normal elevated-user or operator-token checks.
func isDatabaseEmpty(configDir, dataDir string) bool {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return false
	}
	migrationMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return false
	}
	defer func() { _ = migrationMgr.Close() }()
	if err := migrationMgr.RunMigrations(); err != nil {
		return false
	}
	firstRun, err := databaseHasNoSettings(migrationMgr.GetAppDatabase())
	return err == nil && firstRun
}

func initializeRecoveredDatabase(ctx context.Context, manager *database.SchemaManager, appConfig *config.AppConfig, configPath, configDir, dataDir string) error {
	if manager == nil || manager.GetAppDatabase() == nil {
		return fmt.Errorf("database manager is unavailable")
	}
	if err := manager.RefreshHandles(ctx); err != nil {
		return err
	}
	store := manager.GetAppDatabase()
	manager.RegisterDefaultMigrations()
	if err := manager.RunMigrations(); err != nil {
		return err
	}
	if err := config.ImportLegacyAppSecrets(store, configPath, appConfig); err != nil {
		return err
	}
	secrets := secret.NewManager(store)
	if err := secrets.EnsureSecrets(ctx); err != nil {
		return err
	}
	installationSecret, err := secrets.GetInstallationSecret(ctx)
	if err != nil {
		return err
	}
	paths := config.GetAppPaths(configDir, dataDir)
	if err := secreport.MigrateLegacySchema(ctx, store, paths.Config, appConfig.Server.Security.EncryptionKey, installationSecret); err != nil {
		return err
	}
	if err := pgp.RecoverStagedRotation(paths.Config, store); err != nil {
		return err
	}
	keyCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := secret.ImportLegacyPreviousEncryptionKey(keyCtx, store, appConfig.Server.Security.EncryptionKey); err != nil {
		return err
	}
	stagedKey, stagedVersion, stagedRotation, err := recoverStagedEncryptionKey(keyCtx, store, paths.Config, appConfig.Server.Security.EncryptionKey)
	if err != nil {
		return err
	}
	if stagedRotation {
		appConfig.Server.Security.EncryptionKey = stagedKey
		appConfig.Server.Security.EncryptionKeyVersion = stagedVersion
	}
	pendingKey, pending, err := secret.LoadPendingEncryptionKey(keyCtx, store, appConfig.Server.Security.EncryptionKey, time.Now().UTC())
	if err != nil {
		return err
	}
	pending = pending || stagedRotation
	if pending && pendingKey != appConfig.Server.Security.EncryptionKey {
		appConfig.Server.Security.EncryptionKey = pendingKey
		if err := config.SaveAppConfig(appConfig, configPath); err != nil {
			return err
		}
	}
	previousKey, hasPrevious, err := secret.LoadPreviousEncryptionKey(keyCtx, store, appConfig.Server.Security.EncryptionKey, time.Now().UTC())
	if err != nil {
		return err
	}
	if !hasPrevious {
		previousKey = ""
	}
	if err := secret.EnsureCurrentEncryptionKeyMarker(keyCtx, store, appConfig.Server.Security.EncryptionKey); err != nil {
		return err
	}
	if err := completeEncryptionKeyRotation(keyCtx, store, appConfig.Server.Security.EncryptionKey, previousKey); err != nil {
		return err
	}
	if pending {
		if err := emitSecretRotationAudit(paths.Config, paths.Data, "security.encryption_key_rotated"); err != nil {
			return err
		}
		if err := store.Write(keyCtx, func(tx *sql.Tx) error {
			return secret.DeletePendingEncryptionKey(keyCtx, tx)
		}); err != nil {
			return err
		}
	}
	tokenCtx, cancelToken := context.WithTimeout(ctx, 30*time.Second)
	defer cancelToken()
	return apitoken.NormalizeLegacyHashes(tokenCtx, store, appConfig.Server.Security.EncryptionKey)
}

func getDisplayAddress(serverConfig *config.AppConfig, listenPort string) string {
	// Per AI.md PART 8, omit the URL when no public host resolves.
	host := config.GetDisplayHost(serverConfig)
	if host == "" {
		return ""
	}
	return net.JoinHostPort(host, listenPort)
}
