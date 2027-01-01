// SPDX-License-Identifier: MIT
// Vidveil - Privacy-respecting adult video meta search engine

package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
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

	"github.com/gofrs/flock"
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
	searchcache "github.com/apimgr/vidveil/src/server/service/cache"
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

func startupRunningAs() string {
	account, err := user.Current()
	if err != nil {
		return "unknown"
	}
	name := account.Username
	if name == "" {
		name = account.Uid
	}
	if runtime.GOOS == "windows" {
		return name
	}
	group := account.Gid
	if resolved, err := user.LookupGroupId(account.Gid); err == nil && resolved.Name != "" {
		group = resolved.Name
	}
	return name + " " + group
}

func startupListeningAddress(listener net.Listener, publicIP string) string {
	if listener == nil || publicIP == "" {
		return ""
	}
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil || port == "" {
		return ""
	}
	return net.JoinHostPort(publicIP, port)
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

func applySchedulerConfig(sched *scheduler.Scheduler, appConfig *config.AppConfig, logger *logging.AppLogger) error {
	applySchedulerTimezone(sched, appConfig.Server.Schedule.Timezone, logger)
	applySchedulerCatchUpWindow(sched, appConfig.Server.Schedule.CatchUpWindow, logger)
	if appConfig.Server.Schedule.Tasks == nil {
		appConfig.Server.Schedule.Tasks = make(map[string]config.ScheduleTaskConfig)
	}
	updatedRandomSchedules, err := randomizeDefaultSchedulerTasks(appConfig)
	if err != nil {
		return err
	}
	if updatedRandomSchedules {
		persistRandomizedSchedulerTasks(appConfig, logger)
	}
	for id, taskConfig := range appConfig.Server.Schedule.Tasks {
		applySchedulerTaskConfig(sched, appConfig, logger, id, taskConfig)
	}
	return nil
}

func applySchedulerTimezone(sched *scheduler.Scheduler, zone string, logger *logging.AppLogger) {
	if zone == "" {
		return
	}
	if err := sched.SetTimezone(zone); err == nil {
		return
	} else {
		logger.Warn("invalid scheduler.timezone; using America/New_York", map[string]interface{}{"key": "scheduler.timezone", "value": zone, "default": "America/New_York", "error": err.Error()})
	}
	if fallbackErr := sched.SetTimezone("America/New_York"); fallbackErr != nil {
		logger.Warn("America/New_York scheduler timezone unavailable; using UTC", map[string]interface{}{"key": "scheduler.timezone", "default": "UTC", "error": fallbackErr.Error()})
		_ = sched.SetTimezone("UTC")
	}
}

func applySchedulerCatchUpWindow(sched *scheduler.Scheduler, window string, logger *logging.AppLogger) {
	if window == "" {
		return
	}
	duration, err := time.ParseDuration(window)
	if err != nil {
		logger.Warn("invalid scheduler.catch_up_window; retaining current value", map[string]interface{}{"key": "scheduler.catch_up_window", "value": window, "error": err.Error()})
		return
	}
	sched.SetCatchUpWindow(duration)
}

func randomizeDefaultSchedulerTasks(appConfig *config.AppConfig) (bool, error) {
	updatedRandomSchedules := false
	randomDefaults := map[string]string{
		"geoip_update":     "0 3 * * 0",
		"blocklist_update": "0 4 * * *",
		"cve_update":       "0 5 * * *",
		"update_check":     "0 6 * * *",
	}
	for id, oldDefault := range randomDefaults {
		taskConfig, exists := appConfig.Server.Schedule.Tasks[id]
		if exists && taskConfig.Schedule != "" && taskConfig.Schedule != oldDefault {
			continue
		}
		minute, err := rand.Int(rand.Reader, big.NewInt(180))
		if err != nil {
			return false, fmt.Errorf("generate randomized schedule for %s: %w", id, err)
		}
		totalMinutes := int(minute.Int64())
		hour := 3 + totalMinutes/60
		minuteOfHour := totalMinutes % 60
		weekday := "*"
		if id == "geoip_update" {
			weekday = "0"
		}
		taskConfig.Schedule = fmt.Sprintf("%d %d * * %s", minuteOfHour, hour, weekday)
		appConfig.Server.Schedule.Tasks[id] = taskConfig
		updatedRandomSchedules = true
	}
	return updatedRandomSchedules, nil
}

func persistRandomizedSchedulerTasks(appConfig *config.AppConfig, logger *logging.AppLogger) {
	if appConfig.Runtime.ConfigPath == "" {
		if logger != nil {
			logger.Warn("cannot persist randomized scheduler schedules without a configuration path; using them for this run", map[string]interface{}{})
		}
		return
	}
	if err := config.SaveAppConfig(appConfig, appConfig.Runtime.ConfigPath); err != nil && logger != nil {
		logger.Warn("cannot persist randomized scheduler schedules; using them for this run", map[string]interface{}{"error": err.Error()})
	}
}

func applySchedulerTaskConfig(sched *scheduler.Scheduler, appConfig *config.AppConfig, logger *logging.AppLogger, id string, taskConfig config.ScheduleTaskConfig) {
	schedule := taskConfig.Schedule
	if schedule == "" {
		return
	}
	if err := sched.SetSchedule(id, schedule); err != nil {
		if !strings.Contains(err.Error(), "task not found:") {
			logger.Warn("invalid configured scheduler task schedule", map[string]interface{}{"task_id": id, "schedule": schedule, "error": err.Error()})
		}
		return
	}
	if err := sched.SetRetryPolicy(id, taskConfig.RetryOnFail, taskConfig.RetryDelay); err != nil {
		if !strings.Contains(err.Error(), "task not found:") {
			logger.Warn("invalid configured scheduler retry policy", map[string]interface{}{"task_id": id, "error": err.Error()})
		}
		return
	}
	if err := sched.SetTaskTimeout(id, taskConfig.Timeout); err != nil && !strings.Contains(err.Error(), "task not found:") {
		logger.Warn("invalid configured scheduler task timeout", map[string]interface{}{"task_id": id, "timeout": taskConfig.Timeout, "error": err.Error()})
	}
	enabled := configuredSchedulerTaskEnabled(id, taskConfig.Enabled, appConfig, logger)
	if err := setConfiguredSchedulerTask(sched, id, enabled); err != nil && !strings.Contains(err.Error(), "task not found:") {
		logger.Warn("failed to apply configured scheduler task state", map[string]interface{}{"task_id": id, "enabled": enabled, "error": err.Error()})
	}
}

func configuredSchedulerTaskEnabled(id string, enabled bool, appConfig *config.AppConfig, logger *logging.AppLogger) bool {
	if scheduler.IsRequiredTask(id) {
		if !enabled && logger != nil {
			logger.Warn("required scheduler task cannot be disabled; enabling it", map[string]interface{}{"task_id": id, "key": "scheduler." + id + ".enabled"})
		}
		enabled = true
	}
	switch id {
	case "database_check":
		return enabled && appConfig.Server.Notifications.DatabaseError.Enabled
	case "disk_check":
		return enabled && appConfig.Server.Notifications.DiskLow.Enabled
	default:
		return enabled
	}
}

func setConfiguredSchedulerTask(sched *scheduler.Scheduler, id string, enabled bool) error {
	if enabled {
		return sched.EnableTask(id)
	}
	return sched.DisableTask(id)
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
		printSchedulerTaskList(sched)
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
	return dispatchSchedulerTaskCommand(sched, command, taskID, task, appConfig, configPath, logger)
}

func printSchedulerTaskList(sched *scheduler.Scheduler) {
	fmt.Printf("%-24s %-24s %-10s %-24s %-24s\n", "TASK", "SCHEDULE", "STATUS", "LAST RUN", "NEXT RUN")
	for _, task := range sched.ListTasks() {
		status := task.LastResult
		if task.Enabled && status == "" {
			status = "pending"
		} else if !task.Enabled {
			status = "disabled"
		}
		lastRun, nextRun := formatSchedulerTaskTimes(task.LastRun, task.NextRun)
		fmt.Printf("%-24s %-24s %-10s %-24s %-24s\n", task.ID, task.Schedule, status, lastRun, nextRun)
	}
}

func formatSchedulerTaskTimes(lastRun, nextRun time.Time) (string, string) {
	lastText, nextText := "-", "-"
	if !lastRun.IsZero() {
		lastText = lastRun.Local().Format("2006-01-02 15:04:05")
	}
	if !nextRun.IsZero() {
		nextText = nextRun.Local().Format("2006-01-02 15:04:05")
	}
	return lastText, nextText
}

func dispatchSchedulerTaskCommand(sched *scheduler.Scheduler, command, taskID string, task *scheduler.ScheduledTask, appConfig *config.AppConfig, configPath string, logger *logging.AppLogger) int {
	switch command {
	case "show":
		printSchedulerTaskDetails(task, appConfig)
		return 0
	case "history":
		printSchedulerTaskHistory(sched, taskID)
		return 0
	case "run":
		return runSchedulerTaskNow(sched, taskID)
	case "enable", "disable":
		return setSchedulerTaskCommand(sched, command, taskID, task, appConfig, configPath, logger)
	default:
		fmt.Fprintf(os.Stderr, "unknown scheduler command %q\n", command)
		return 2
	}
}

func printSchedulerTaskDetails(task *scheduler.ScheduledTask, appConfig *config.AppConfig) {
	fmt.Printf("Task: %s (%s)\nDescription: %s\nEnabled: %t\nSchedule: %s\nLast status: %s\nLast run: %s\nNext run: %s\nRuns: %d successful, %d failed\n",
		task.Name, task.ID, task.Description, task.Enabled, task.Schedule, task.LastResult,
		formatSchedulerTime(task.LastRun), formatSchedulerTime(task.NextRun), task.RunCount, task.FailCount)
	if !strings.HasPrefix(task.ID, "backup_") {
		return
	}
	retention := appConfig.Server.Backup.Retention
	fmt.Printf("Retention: max %d backups, weekly %d, monthly %d, yearly %d\nEncryption: %t\n",
		retention.MaxBackups, retention.KeepWeekly, retention.KeepMonthly, retention.KeepYearly,
		appConfig.Server.Backup.EncryptionPassword != "")
}

func printSchedulerTaskHistory(sched *scheduler.Scheduler, taskID string) {
	fmt.Printf("%-24s %-20s %-10s %-12s %s\n", "STARTED", "DURATION", "STATUS", "FINISHED", "ERROR")
	for _, item := range sched.GetHistory(taskID, 100) {
		fmt.Printf("%-24s %-20s %-10s %-12s %s\n", item.StartTime.Local().Format("2006-01-02 15:04:05"),
			item.Duration.String(), item.Result, item.EndTime.Local().Format("15:04:05"), item.Error)
	}
}

func runSchedulerTaskNow(sched *scheduler.Scheduler, taskID string) int {
	if err := sched.RunTaskNowAndWait(taskID); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("Task %s completed successfully.\n", taskID)
	return 0
}

func setSchedulerTaskCommand(sched *scheduler.Scheduler, command, taskID string, task *scheduler.ScheduledTask, appConfig *config.AppConfig, configPath string, logger *logging.AppLogger) int {
	enabled := command == "enable"
	oldEnabled := task.Enabled
	oldConfig, hadConfig := setSchedulerTaskConfig(appConfig, taskID, task.Schedule, enabled)
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		restoreSchedulerTaskConfig(appConfig, taskID, oldConfig, hadConfig)
		fmt.Fprintf(os.Stderr, "save scheduler configuration: %v\n", err)
		return 1
	}
	if err := setConfiguredSchedulerTask(sched, taskID, enabled); err != nil {
		restoreSchedulerTaskConfig(appConfig, taskID, oldConfig, hadConfig)
		if saveErr := config.SaveAppConfig(appConfig, configPath); saveErr != nil {
			err = errors.Join(err, fmt.Errorf("restore scheduler configuration: %w", saveErr))
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	logSchedulerTaskState(logger, taskID, oldEnabled, enabled)
	fmt.Printf("Task %s %s.\n", taskID, command+"d")
	return 0
}

func setSchedulerTaskConfig(appConfig *config.AppConfig, taskID, schedule string, enabled bool) (config.ScheduleTaskConfig, bool) {
	if appConfig.Server.Schedule.Tasks == nil {
		appConfig.Server.Schedule.Tasks = make(map[string]config.ScheduleTaskConfig)
	}
	oldConfig, hadConfig := appConfig.Server.Schedule.Tasks[taskID]
	if !hadConfig {
		oldConfig = config.ScheduleTaskConfig{Schedule: schedule}
	}
	newConfig := oldConfig
	newConfig.Enabled, newConfig.Schedule = enabled, schedule
	appConfig.Server.Schedule.Tasks[taskID] = newConfig
	return oldConfig, hadConfig
}

func restoreSchedulerTaskConfig(appConfig *config.AppConfig, taskID string, oldConfig config.ScheduleTaskConfig, hadConfig bool) {
	if hadConfig {
		appConfig.Server.Schedule.Tasks[taskID] = oldConfig
		return
	}
	delete(appConfig.Server.Schedule.Tasks, taskID)
}

func logSchedulerTaskState(logger *logging.AppLogger, taskID string, oldEnabled, enabled bool) {
	if logger == nil {
		return
	}
	event := "scheduler.task_enabled"
	if !enabled {
		event = "scheduler.task_disabled"
	}
	logger.Audit(event, taskID, "cli", "", "success", map[string]interface{}{"task_id": taskID, "source": "cli", "old_enabled": oldEnabled, "new_enabled": enabled})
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
		key   string
		value **bool
	}{
		{name: "VIDVEIL_OUTPUT_COLOR", key: "output.color", value: &appConfig.Output.Color},
		{name: "VIDVEIL_OUTPUT_EMOJI", key: "output.emoji", value: &appConfig.Output.Emoji},
	} {
		if setting.key == "output.color" && hasValidColorFlag(appConfig.Runtime.Color) {
			continue
		}
		raw, exists := os.LookupEnv(setting.name)
		if !exists || strings.TrimSpace(raw) == "" {
			continue
		}
		if setting.key == "output.color" && strings.EqualFold(strings.TrimSpace(raw), "auto") {
			*setting.value = nil
			continue
		}
		parsed, err := config.ParseBool(raw, false)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: %s: %s: invalid boolean; ignoring this override\n", setting.name, setting.key)
			continue
		}
		value := parsed
		*setting.value = &value
	}
}

func hasValidColorFlag(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if strings.EqualFold(value, "auto") {
		return true
	}
	_, err := config.ParseBool(value, false)
	return err == nil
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
		return dispatchMaintenanceCommand(rest, configDir, dataDir, serviceLanguage)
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
	if arguments[0] == "complete" {
		printServerCompletionCandidates(arguments[1:])
		requestExit(0)
		return
	}
	handleShellCommand(arguments[0], shell)
	requestExit(0)
}

func dispatchMaintenanceCommand(arguments []string, configDir, dataDir, serviceLanguage string) bool {
	if len(arguments) == 0 {
		return false
	}
	if arguments[0] == "tor" {
		requestExit(handleTorCommand(arguments[1:], configDir, dataDir, serviceLanguage))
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
	groupID := resolveAuditLogGroup(audit.Group, systemMode)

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
	if err := applyExistingAuditLogPermissions(auditPath, groupID, fileMode); err != nil {
		return 0600, err
	}
	return fileMode, nil
}

func resolveAuditLogGroup(groupName string, systemMode bool) int {
	if groupName == "" {
		return -1
	}
	if !systemMode {
		fmt.Fprintln(os.Stderr, "Warning: logging.audit_log.group is ignored in user mode")
		return -1
	}
	group, err := user.LookupGroup(groupName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: audit log group %q does not exist; using private permissions\n", groupName)
		return -1
	}
	id, err := strconv.Atoi(group.Gid)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: audit log group %q has an invalid id; using private permissions\n", groupName)
		return -1
	}
	return id
}

func applyExistingAuditLogPermissions(auditPath string, groupID int, fileMode os.FileMode) error {
	if _, err := os.Stat(auditPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect audit log %q: %w", auditPath, err)
	}
	if groupID >= 0 {
		if err := os.Chown(auditPath, -1, groupID); err != nil {
			return fmt.Errorf("set audit reader group on %q: %w", auditPath, err)
		}
	}
	if err := os.Chmod(auditPath, fileMode); err != nil {
		return fmt.Errorf("set audit log permissions on %q: %w", auditPath, err)
	}
	return nil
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

type startupRuntimeOptions struct {
	runtimeConfig config.RuntimeConfig
	sub           []string
	configDir     string
	dataDir       string
	cacheDir      string
	logDir        string
	backupDir     string
	pidFile       string
	address       string
	port          string
	baseURL       string
	mode          string
	color         string
	language      string
	serviceLang   string
	debug         bool
	daemon        bool
}

func setStartupPathEnvironment(name, value string) {
	if value == "" {
		return
	}
	if err := os.Setenv(name, value); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to set %s: %v\n", name, err)
		requestExit(1)
	}
}

func initializeStartupOutput(serverConfig *config.AppConfig, colorFlag string) {
	terminal.SetColorMode(terminal.ColorModeAuto)
	terminal.SetEmojiMode(terminal.ColorModeAuto)
	if serverConfig.Output.Color != nil {
		if *serverConfig.Output.Color {
			terminal.SetColorMode(terminal.ColorModeAlways)
		} else {
			terminal.SetColorMode(terminal.ColorModeNever)
		}
	}
	if hasValidColorFlag(colorFlag) {
		if strings.EqualFold(strings.TrimSpace(colorFlag), "auto") {
			terminal.SetColorFlag(terminal.ColorModeAuto)
		} else if enabled, err := config.ParseBool(colorFlag, false); err == nil {
			terminal.SetColorFlag(terminal.ColorModeFromBool(enabled))
		}
	}
	if serverConfig.Output.Emoji != nil {
		if *serverConfig.Output.Emoji {
			terminal.SetEmojiMode(terminal.ColorModeAlways)
		} else {
			terminal.SetEmojiMode(terminal.ColorModeNever)
		}
	}
}

func startupEnvironmentValue(current, name string) string {
	if current != "" {
		return current
	}
	return os.Getenv(name)
}

func resolveStartupRuntimeOptions(serverConfig *config.AppConfig) startupRuntimeOptions {
	runtimeConfig := serverConfig.Runtime
	options := startupRuntimeOptions{
		runtimeConfig: runtimeConfig,
		sub:           runtimeConfig.Command,
		configDir:     runtimeConfig.ConfigDir,
		dataDir:       runtimeConfig.DataDir,
		cacheDir:      runtimeConfig.CacheDir,
		logDir:        runtimeConfig.LogDir,
		backupDir:     runtimeConfig.BackupDir,
		pidFile:       runtimeConfig.PIDFile,
		address:       runtimeConfig.Address,
		port:          runtimeConfig.Port,
		baseURL:       runtimeConfig.BaseURL,
		mode:          runtimeConfig.Mode,
		color:         runtimeConfig.Color,
		language:      runtimeConfig.Language,
		serviceLang:   runtimeConfig.Language,
		debug:         runtimeConfig.Debug,
		daemon:        runtimeConfig.Daemon,
	}
	options.configDir = startupEnvironmentValue(options.configDir, "CONFIG_DIR")
	options.dataDir = startupEnvironmentValue(options.dataDir, "DATA_DIR")
	options.cacheDir = startupEnvironmentValue(options.cacheDir, "CACHE_DIR")
	options.logDir = startupEnvironmentValue(options.logDir, "LOG_DIR")
	options.backupDir = startupEnvironmentValue(options.backupDir, "BACKUP_DIR")
	options.pidFile = startupEnvironmentValue(options.pidFile, "PID_FILE")
	options.port = startupEnvironmentValue(options.port, "PORT")
	options.address = startupEnvironmentValue(options.address, "LISTEN")
	if options.language == "" {
		options.language = startupEnvironmentValue("", "LC_ALL")
		options.language = startupEnvironmentValue(options.language, "LANG")
	}
	options.mode = startupEnvironmentValue(options.mode, "MODE")
	return options
}

func propagateStartupEnvironment(options startupRuntimeOptions) {
	setStartupPathEnvironment("CONFIG_DIR", options.configDir)
	setStartupPathEnvironment("DATA_DIR", options.dataDir)
	setStartupPathEnvironment("CACHE_DIR", options.cacheDir)
	setStartupPathEnvironment("LOG_DIR", options.logDir)
	setStartupPathEnvironment("BACKUP_DIR", options.backupDir)
	setStartupPathEnvironment("LANG", options.language)
}

func prepareStartupPaths(configDir, dataDir, logDir string, testMode bool, resolved ...*config.AppPaths) (*config.AppPaths, string, error) {
	var paths *config.AppPaths
	if len(resolved) > 0 && resolved[0] != nil {
		paths = resolved[0]
	} else {
		paths = config.GetAppPaths(configDir, dataDir)
		if logDir != "" {
			paths.Log = logDir
		}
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
		if err := refreshInstalledStartupService(appName, paths); err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to refresh installed service definition: %v\n", err)
			requestExit(1)
		}
	}
	if testMode || !system.IsRunningAsRoot() {
		for _, directory := range dirsToOwn {
			if err := os.MkdirAll(directory, 0700); err != nil {
				return nil, "", fmt.Errorf("create user startup directory %q: %w", directory, err)
			}
			if err := os.Chmod(directory, 0700); err != nil {
				return nil, "", fmt.Errorf("secure user startup directory %q: %w", directory, err)
			}
		}
	}
	return paths, appName, nil
}

func refreshInstalledStartupService(appName string, paths *config.AppPaths) error {
	binaryPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve server binary path: %w", err)
	}
	manager := system.NewServiceManager(appName, binaryPath, paths.Config, paths.Data)
	if err := manager.RefreshInstalledServiceDefinition(); err != nil {
		return fmt.Errorf("refresh service manager definition: %w", err)
	}
	return nil
}

func startUpdateReadiness(paths *config.AppPaths, attempt string) (*maintenance.MaintenanceManager, string, *maintenance.UpdateReadinessWatchdog, func(), error) {
	manager := maintenance.NewMaintenanceManager(paths.Config, paths.Data, version.GetVersion())
	manager.SetBuildEpoch(buildEpoch())
	readiness, err := manager.BeginUpdateReadiness(attempt)
	if err != nil {
		return nil, "", nil, nil, fmt.Errorf("start update readiness watchdog: %w", err)
	}
	if attempt == "" && readiness != nil {
		attempt = readiness.AttemptVersion()
	}
	stop := func() {
		if readiness != nil {
			readiness.Stop()
		}
	}
	return manager, attempt, readiness, stop, nil
}

func prepareStartupAudit(paths *config.AppPaths, serverConfig *config.AppConfig, startupPeek config.ServerStartupPeek, elevated bool) (config.AuditLogConfig, os.FileMode, error) {
	logDirMode := os.FileMode(0755)
	if !elevated {
		logDirMode = 0700
	}
	if err := os.MkdirAll(paths.Log, logDirMode); err != nil {
		return config.AuditLogConfig{}, 0, fmt.Errorf("create log directory %q: %w", paths.Log, err)
	}
	if err := os.Chmod(paths.Log, logDirMode); err != nil {
		return config.AuditLogConfig{}, 0, fmt.Errorf("secure log directory %q: %w", paths.Log, err)
	}
	auditConfig := serverConfig.Server.Logs.Audit
	if elevated {
		auditConfig.Group = startupPeek.AuditGroup
		auditConfig.Filename = startupPeek.AuditFilename
	} else if auditConfig.Group != "" {
		fmt.Fprintf(os.Stderr, "Warning: audit log group %q is ignored in user mode\n", auditConfig.Group)
		auditConfig.Group = ""
	}
	auditFileMode, err := prepareAuditLogPermissions(paths.Log, auditConfig, elevated)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Audit log permission setup failed: %v\n", err)
	}
	return auditConfig, auditFileMode, nil
}

func daemonizeStartup(testMode, daemon, daemonSet bool, startupPeek config.ServerStartupPeek) {
	if testMode || system.IsRunningInContainer() || !system.ShouldDaemonize(false, daemon, daemonSet, startupPeek.Daemonize) {
		return
	}
	if err := daemonpkg.Daemonize(); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to daemonize: %v\n", err)
		requestExit(1)
	}
}

func prebindStartupListeners(port, address string, sslEnabled bool, configured net.Listener) map[string]net.Listener {
	listeners := make(map[string]net.Listener)
	if configured != nil {
		listeners[port] = configured
		return listeners
	}
	httpPort, httpsPort := config.ParsePorts(port, sslEnabled)
	for _, bindPort := range []string{httpPort, httpsPort} {
		portNumber, err := strconv.Atoi(bindPort)
		if err != nil || portNumber >= 1024 {
			continue
		}
		addr := net.JoinHostPort(strings.Trim(address, "[]"), bindPort)
		listener, err := netutil.ListenTCP(addr)
		if err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to bind privileged listener %s: %v\n", addr, err)
			requestExit(1)
		}
		listeners[bindPort] = listener
	}
	return listeners
}

func dropStartupPrivileges(testMode bool, appName string, paths *config.AppPaths) {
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
}

type schedulerStartupDeps struct {
	appConfig         *config.AppConfig
	paths             *config.AppPaths
	logger            *logging.AppLogger
	store             *database.AppDatabase
	backupDirExplicit bool
	backupManager     *maintenance.MaintenanceManager
	sched             *scheduler.Scheduler
	sslSvc            *ssl.SSLManager
	geoipSvc          *geoip.GeoIPService
	blocklistSvc      *blocklist.BlocklistService
	cveSvc            *cve.CVEService
	ipBlockCleanup    scheduler.TaskFunc
	healthRegistry    *health.Registry
	torSvc            *tor.TorService
	i2pSvc            *i2p.Service
	serviceManager    *svcmgr.ServiceManager
	cacheWarmServer   **server.Server
	httpListener      *net.Listener
	httpsListener     *net.Listener
}

func i2pHealthTask(service *i2p.Service, appConfig *config.AppConfig) scheduler.TaskFunc {
	if !appConfig.Server.I2P.Enabled {
		return nil
	}
	return func(ctx context.Context) error {
		if err := service.CheckHealth(ctx); err == nil {
			return nil
		}
		if err := service.Restart(ctx); err != nil {
			return fmt.Errorf("I2P provider health check and restart: %w", err)
		}
		appConfig.Server.I2P.Address = service.Address()
		return nil
	}
}

func torHealthTask(service *tor.TorService) scheduler.TaskFunc {
	if !service.IsAvailable() {
		return nil
	}
	return func(ctx context.Context) error {
		running := service.IsRunning()
		if !running {
			if err := service.Restart(ctx); err != nil {
				svcmetrics.SetTorState(service.IsEnabled(), service.IsRunning(), service.GetStatus() == tor.TorServiceStatusConnected)
				return fmt.Errorf("restart unhealthy Tor service: %w", err)
			}
		}
		running = service.IsRunning()
		circuit := service.GetStatus() == tor.TorServiceStatusConnected
		svcmetrics.SetTorState(service.IsEnabled(), running, circuit)
		if !running || !circuit {
			return fmt.Errorf("tor service is not connected after health check")
		}
		return nil
	}
}

func datasetUpdateTask(label string, update scheduler.TaskFunc, healthRegistry *health.Registry, warmServer **server.Server, logger *logging.AppLogger) scheduler.TaskFunc {
	return func(ctx context.Context) error {
		err := update(ctx)
		healthRegistry.Refresh()
		if err == nil && *warmServer != nil {
			if warmErr := (*warmServer).WarmDatasetCache(ctx); warmErr != nil {
				logger.Warn("dataset cache warming failed after "+label+" update", map[string]interface{}{"error": warmErr.Error()})
			}
		}
		return err
	}
}

func cleanupExpiredRows(ctx context.Context, store *database.AppDatabase, query, label string, cutoff any) (int64, error) {
	const batchSize = 500
	var total int64
	for {
		var batchCount int64
		err := store.Write(ctx, func(tx *sql.Tx) error {
			batchCount = 0
			result, err := tx.ExecContext(ctx, query, cutoff, batchSize)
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
		case <-ctx.Done():
			timer.Stop()
			return 0, ctx.Err()
		case <-timer.C:
		}
	}
}

func tokenCleanupTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return func(ctx context.Context) error {
		cleanupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		removed, err := cleanupExpiredRows(cleanupCtx, deps.store, `DELETE FROM api_tokens WHERE id IN (SELECT id FROM api_tokens WHERE expires_at IS NOT NULL AND expires_at <= ? LIMIT ?)`, "API tokens", time.Now().Unix())
		if err != nil {
			return err
		}
		challenges, err := cleanupExpiredRows(cleanupCtx, deps.store, `DELETE FROM captcha_challenges WHERE id IN (SELECT id FROM captcha_challenges WHERE expires_at <= ? LIMIT ?)`, "CAPTCHA challenges", time.Now())
		if err != nil {
			return err
		}
		nonces, err := cleanupExpiredRows(cleanupCtx, deps.store, `DELETE FROM token_view_nonces WHERE nonce IN (SELECT nonce FROM token_view_nonces WHERE expires_at <= ? LIMIT ?)`, "token view nonces", time.Now().Unix())
		if err != nil {
			return err
		}
		logTokenCleanup(deps.logger, removed, challenges, nonces)
		return purgeIdleOwners(cleanupCtx, deps)
	}
}

func logTokenCleanup(logger *logging.AppLogger, tokens, challenges, nonces int64) {
	if tokens > 0 {
		logger.Info("expired API tokens removed", map[string]interface{}{"count": tokens})
	}
	if nonces > 0 {
		logger.Debug("expired token view nonces removed", map[string]interface{}{"count": nonces})
	}
	if challenges > 0 {
		logger.Info("expired CAPTCHA challenges removed", map[string]interface{}{"count": challenges})
	}
}

func purgeIdleOwners(ctx context.Context, deps schedulerStartupDeps) error {
	idleDays := deps.appConfig.Server.Tokens.IdlePurgeDays
	if idleDays <= 0 {
		return nil
	}
	manager, err := apitoken.NewManager(deps.store, deps.appConfig.Server.Security.EncryptionKey)
	if err != nil {
		return fmt.Errorf("initialize idle owner purge: %w", err)
	}
	purged, err := manager.PurgeIdleOwners(ctx, idleDays)
	if err != nil {
		return fmt.Errorf("purge idle owners: %w", err)
	}
	if purged > 0 {
		deps.logger.Info("idle owner identities purged", map[string]interface{}{"count": purged})
	}
	return nil
}

func backupDailyTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return func(context.Context) error {
		if deps.appConfig.Server.Backup.PasswordUnreadable {
			return errors.New("backup.password_unreadable")
		}
		manager := deps.backupManager
		if manager == nil {
			manager = maintenance.NewMaintenanceManager(deps.paths.Config, deps.paths.Data, version.GetVersion())
			configureBackupManager(manager, deps)
		}
		retention := deps.appConfig.Server.Backup.Retention
		if err := manager.BackupDailyFull(maintenance.BackupOptions{
			Password: deps.appConfig.Server.Backup.EncryptionPassword, IncludeData: true,
			MaxBackups: retention.MaxBackups, KeepWeekly: retention.KeepWeekly,
			KeepMonthly: retention.KeepMonthly, KeepYearly: retention.KeepYearly,
			MaxTotalSize: retention.MaxTotalSize, ComplianceMode: deps.appConfig.Server.Compliance.IsEnabled(),
		}); err != nil {
			return err
		}
		return notifyBackupComplete(manager, *deps.cacheWarmServer, deps.logger)
	}
}

func backupHourlyTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return func(context.Context) error {
		if deps.appConfig.Server.Backup.PasswordUnreadable {
			return errors.New("backup.password_unreadable")
		}
		manager := deps.backupManager
		if manager == nil {
			manager = maintenance.NewMaintenanceManager(deps.paths.Config, deps.paths.Data, version.GetVersion())
			configureBackupManager(manager, deps)
		}
		if err := manager.BackupIncrementalWithPassword("", deps.appConfig.Server.Backup.EncryptionPassword); err != nil {
			return err
		}
		return notifyBackupComplete(manager, *deps.cacheWarmServer, deps.logger)
	}
}

func configureBackupManager(manager *maintenance.MaintenanceManager, deps schedulerStartupDeps) {
	configureMaintenanceDatabaseCache(manager, deps.appConfig, deps.paths.Data)
	manager.SetDatabase(deps.store)
	manager.SetDiskThreshold(deps.appConfig.Server.Maintenance.Cleanup.DiskThreshold)
	manager.SetBackupDirectoryExplicit(deps.backupDirExplicit)
	manager.SetLogger(deps.logger)
}

func notifyBackupComplete(manager *maintenance.MaintenanceManager, appServer *server.Server, logger *logging.AppLogger) error {
	backups, err := manager.ListBackups()
	if err != nil {
		logger.Warn("could not read completed backup metadata", map[string]interface{}{"error": err.Error()})
		return nil
	}
	if len(backups) > 0 && appServer != nil {
		appServer.NotifyBackupComplete(backups[0].Filename, backups[0].SizeHuman)
	}
	return nil
}

func healthcheckSelfTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return func(ctx context.Context) error {
		if err := deps.store.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error { return db.PingContext(readCtx) }); err != nil {
			return fmt.Errorf("database health check failed: %w", err)
		}
		if !deps.sched.IsRunning() {
			return fmt.Errorf("scheduler health check failed: scheduler is stopped")
		}
		listener, useTLS := *deps.httpListener, false
		if *deps.httpsListener != nil {
			listener, useTLS = *deps.httpsListener, true
		}
		if listener == nil {
			return fmt.Errorf("self health check has no bound HTTP listener")
		}
		return probeLocalHealthEndpoint(ctx, listener, useTLS, deps.appConfig.Server.BaseURL)
	}
}

func updateCheckTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return func(ctx context.Context) error {
		manager := maintenance.NewMaintenanceManager(deps.paths.Config, deps.paths.Data, version.GetVersion())
		manager.SetBuildEpoch(buildEpoch())
		manager.SetDatabase(deps.store)
		info, err := manager.CheckUpdateContextWithDefer(ctx, deps.appConfig.Server.Update.DeferDays)
		if err != nil {
			return fmt.Errorf("update check: %w", err)
		}
		if err := manager.RecordUpdateCheck(ctx, info, time.Now().UTC()); err != nil {
			return fmt.Errorf("persist update check: %w", err)
		}
		if !info.UpdateAvailable {
			return nil
		}
		claimed, err := manager.ClaimUpdateAvailableNotification(ctx, info.LatestVersion)
		if err != nil {
			return fmt.Errorf("claim update notification: %w", err)
		}
		manualCommand := updateManualCommand(deps.serviceManager)
		if claimed {
			notifyUpdateAvailable(info, manager, manualCommand, *deps.cacheWarmServer, deps.logger)
		}
		return autoInstallUpdate(ctx, info, manager, manualCommand, deps)
	}
}

func updateManualCommand(serviceManager *svcmgr.ServiceManager) string {
	command := "vidveil --update yes"
	if runtime.GOOS == "windows" {
		return command + " from an elevated prompt"
	}
	if !startedElevated && serviceManager.SystemServiceInstalled() {
		return "sudo " + command
	}
	return command
}

func notifyUpdateAvailable(info *maintenance.UpdateInfo, manager *maintenance.MaintenanceManager, command string, appServer *server.Server, logger *logging.AppLogger) {
	if appServer != nil {
		appServer.NotifyUpdateAvailable(info.CurrentVersion, info.LatestVersion, manager.GetUpdateBranch(), command)
	}
	logger.Warn("update available", map[string]interface{}{"current": info.CurrentVersion, "latest": info.LatestVersion, "url": info.ReleaseURL})
}

func autoInstallUpdate(ctx context.Context, info *maintenance.UpdateInfo, manager *maintenance.MaintenanceManager, command string, deps schedulerStartupDeps) error {
	if !deps.appConfig.Server.Update.AutoInstall {
		return nil
	}
	if !startedElevated || runtime.GOOS == "windows" {
		manager.RecordUpdateSkipped(info.LatestVersion, "not_elevated")
		deps.logger.Info("update install skipped; use the manual update command", map[string]interface{}{"version": info.LatestVersion, "command": command})
		return nil
	}
	if err := manager.StageUpdateContext(ctx, info.LatestVersion, info.DownloadURL); err != nil {
		return err
	}
	if !deps.serviceManager.SupportsUpdateRestart() {
		if *deps.cacheWarmServer != nil {
			(*deps.cacheWarmServer).NotifyUpdateStaged(info.LatestVersion)
		}
		deps.logger.Info("update staged; manual service restart required", map[string]interface{}{"version": info.LatestVersion})
		return nil
	}
	deps.logger.Info("update staged; requesting supervised restart", map[string]interface{}{"version": info.LatestVersion})
	signalpkg.RequestUpdateRestart()
	return nil
}

func builtinTaskFuncs(deps schedulerStartupDeps) scheduler.BuiltinTaskFuncs {
	return scheduler.BuiltinTaskFuncs{
		SSLRenewal:        sslRenewalTask(deps),
		GeoIPUpdate:       geoIPUpdateTask(deps),
		BlocklistUpdate:   blocklistUpdateTask(deps),
		CVEUpdate:         cveUpdateTask(deps),
		HealthProbe:       healthProbeTask(deps),
		TokenCleanup:      tokenCleanupTask(deps),
		CookieKeyRotation: cookieKeyRotationTask(deps),
		IPBlockCleanup:    deps.ipBlockCleanup,
		LogRotation:       logRotationTask(deps.logger),
		BackupDaily:       backupDailyTask(deps),
		BackupHourly:      backupHourlyTask(deps),
		HealthcheckSelf:   healthcheckSelfTask(deps),
		TorHealth:         torHealthTask(deps.torSvc),
		I2PHealth:         i2pHealthTask(deps.i2pSvc, deps.appConfig),
		UpdateCheck:       updateCheckTask(deps),
		KeyserverRetry:    keyserverRetryTask(deps.paths),
		PublicIPRefresh:   publicIPRefreshTask(),
	}
}

func cookieKeyRotationTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	secrets := secret.NewManager(deps.store)
	return func(ctx context.Context) error {
		if deps.store == nil {
			return fmt.Errorf("cookie signing key rotation database is unavailable")
		}
		if deps.store.RemoteDegraded() {
			return nil
		}
		rotated, err := secrets.RotateIfDueWithGrace(ctx, secret.CookieSigningKey, 90*24*time.Hour, 7*24*time.Hour)
		if err != nil {
			return err
		}
		pending, err := secrets.RotationAuditPending(ctx, secret.CookieSigningKey)
		if err != nil || !pending {
			return err
		}
		if deps.logger == nil {
			return fmt.Errorf("cookie signing key rotation audit logger is unavailable")
		}
		if err := deps.logger.AuditWithError("security.cookie_signing_key_rotated", "", "system", "", "success", map[string]interface{}{
			"source":    "scheduler",
			"reason":    "scheduled 90-day rotation",
			"recovered": !rotated,
		}); err != nil {
			return err
		}
		return secrets.ClearRotationAuditPending(ctx, secret.CookieSigningKey)
	}
}

func sslRenewalTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return func(ctx context.Context) error {
		if !config.HasHTTPSListener(deps.appConfig) {
			return nil
		}
		certInfo, err := deps.sslSvc.GetCertInfo()
		if err == nil && *deps.cacheWarmServer != nil {
			(*deps.cacheWarmServer).NotifySSLExpiring(certInfo.Domain, certInfo.DaysLeft, certInfo.NotAfter)
		}
		if !deps.sslSvc.NeedsRenewal() {
			return nil
		}
		if err := deps.sslSvc.RenewCertificate(ctx); err != nil {
			return err
		}
		return notifySSLRenewed(deps.sslSvc, *deps.cacheWarmServer)
	}
}

func notifySSLRenewed(service *ssl.SSLManager, appServer *server.Server) error {
	info, err := service.GetCertInfo()
	if err != nil {
		return fmt.Errorf("read renewed TLS certificate information: %w", err)
	}
	if appServer != nil {
		appServer.NotifySSLRenewed(info.Domain, info.NotAfter)
	}
	return nil
}

func geoIPUpdateTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return func(ctx context.Context) error {
		if deps.appConfig.Runtime.TestMode {
			return nil
		}
		return datasetUpdateTask("GeoIP", func(ctx context.Context) error { return deps.geoipSvc.Update(ctx) }, deps.healthRegistry, deps.cacheWarmServer, deps.logger)(ctx)
	}
}

func blocklistUpdateTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return datasetUpdateTask("blocklist", func(ctx context.Context) error { return deps.blocklistSvc.Update(ctx) }, deps.healthRegistry, deps.cacheWarmServer, deps.logger)
}

func cveUpdateTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return func(ctx context.Context) error {
		err := deps.cveSvc.Update(ctx)
		deps.healthRegistry.Refresh()
		return err
	}
}

func healthProbeTask(deps schedulerStartupDeps) scheduler.TaskFunc {
	return func(context.Context) error {
		deps.healthRegistry.Refresh()
		return svcmetrics.RefreshOwnerTokenMetrics(deps.store)
	}
}

func logRotationTask(logger *logging.AppLogger) scheduler.TaskFunc {
	return func(context.Context) error {
		logger.Reopen()
		return nil
	}
}

func keyserverRetryTask(paths *config.AppPaths) scheduler.TaskFunc {
	return func(ctx context.Context) error { return pgpKeyserverRetry(ctx, paths.Config, paths.Data) }
}

func publicIPRefreshTask() scheduler.TaskFunc {
	return func(context.Context) error {
		urlvar.RefreshPublicIP()
		return nil
	}
}

func serveTorProxy(serverInstance *server.Server, logger *logging.AppLogger, listener net.Listener) {
	if listener == nil {
		return
	}
	go func() {
		if err := serverInstance.ServeOn(listener); err != nil && err != http.ErrServerClosed && !errors.Is(err, net.ErrClosed) {
			logger.Warn("Tor proxy listener failed", map[string]interface{}{"error": err.Error()})
		}
	}()
}

type configReloadState struct {
	appConfig          *config.AppConfig
	appServer          *server.Server
	logger             *logging.AppLogger
	sched              *scheduler.Scheduler
	ipBlockSvc         *ipblock.Service
	blocklistSvc       *blocklist.BlocklistService
	healthRegistry     *health.Registry
	torSvc             *tor.TorService
	i2pSvc             *i2p.Service
	serveTorProxy      func(net.Listener)
	torStartupComplete <-chan struct{}
	i2pStartupComplete <-chan struct{}
	torStartAttempted  *bool
	torConfigMu        sync.Mutex
	torRestartMu       sync.Mutex
	i2pConfigMu        sync.Mutex
	smtpConfigMu       sync.Mutex
	lastSMTPHost       string
	lastSMTPPort       int
	lastSMTPMode       string
	lastBlockedIPs     map[string]string
	lastTorConfig      config.TorConfig
	lastI2PConfig      config.I2PConfig
	lastOperatorToken  string
}

func newConfigReloadState(appConfig *config.AppConfig, appServer *server.Server, logger *logging.AppLogger, sched *scheduler.Scheduler, ipBlockSvc *ipblock.Service, blocklistSvc *blocklist.BlocklistService, healthRegistry *health.Registry, torSvc *tor.TorService, i2pSvc *i2p.Service, serveTorProxy func(net.Listener), torStartupComplete, i2pStartupComplete <-chan struct{}, torStartAttempted *bool) *configReloadState {
	host, port, mode, _ := email.ResolveSMTPSettings(appConfig.Server.Notifications.Email.SMTP.Host, appConfig.Server.Notifications.Email.SMTP.Port, appConfig.Server.Notifications.Email.SMTP.TLS)
	return &configReloadState{
		appConfig: appConfig, appServer: appServer, logger: logger, sched: sched, ipBlockSvc: ipBlockSvc,
		blocklistSvc: blocklistSvc, healthRegistry: healthRegistry, torSvc: torSvc, i2pSvc: i2pSvc,
		serveTorProxy: serveTorProxy, torStartupComplete: torStartupComplete, i2pStartupComplete: i2pStartupComplete,
		torStartAttempted: torStartAttempted, lastSMTPHost: host, lastSMTPPort: port, lastSMTPMode: mode,
		lastBlockedIPs: effectiveConfiguredIPBlocks(appConfig.Server.Security.BlockedIPs, appConfig.Server.Security.Allowlist),
		lastTorConfig:  appConfig.Server.Tor, lastI2PConfig: appConfig.Server.I2P, lastOperatorToken: appConfig.Server.Token,
	}
}

func startLiveConfigWatcher(configPath string, state *configReloadState) *config.ConfigWatcher {
	watcher := config.NewWatcher(configPath, state.appConfig)
	watcher.OnReload(func(newConfig *config.AppConfig) { applyConfigReload(state, newConfig) })
	watcher.Start()
	return watcher
}

func applyConfigReload(state *configReloadState, newConfig *config.AppConfig) {
	defer state.appServer.RefreshHealthSnapshot()
	applyReloadedLocaleConfig(newConfig)
	blockedIPChanges := configuredIPBlockChanges(state.lastBlockedIPs, newConfig.Server.Security.BlockedIPs, newConfig.Server.Security.Allowlist)
	state.lastBlockedIPs = effectiveConfiguredIPBlocks(newConfig.Server.Security.BlockedIPs, newConfig.Server.Security.Allowlist)
	state.appServer.RefreshActiveRequestLimit()
	state.appServer.RefreshRequestTimeouts()
	state.appServer.ApplyDebugSettings()
	if newConfig.Server.URLDetection.LiveReload {
		urlvar.GlobalResolver().SetConfig(urlvar.URLVarsConfigFromAppConfig(newConfig))
	}
	if err := state.logger.ReloadRemoteSinks(newConfig); err != nil {
		state.logger.Warn("remote log sink reload failed", map[string]interface{}{"error": err.Error()})
	}
	if err := applySchedulerConfig(state.sched, newConfig, state.logger); err != nil {
		state.logger.Error("scheduler configuration reload failed", map[string]interface{}{"error": err.Error()})
	}
	if err := state.ipBlockSvc.SetConfig(newConfig.Server.Security.Allowlist, newConfig.Server.Security.BlockedIPs); err != nil {
		state.logger.Warn("IP block config reload could not release allowlisted blocks", map[string]interface{}{"error": err.Error()})
	}
	if err := state.blocklistSvc.ReloadConfig(newConfig, state.healthRegistry); err != nil {
		state.logger.Warn("blocklist config reload failed", map[string]interface{}{"error": err.Error()})
	}
	reloadSMTPConfig(state, newConfig)
	for _, change := range blockedIPChanges.added {
		state.appServer.NotifyIPBlocked(change.cidr, change.description)
	}
	for _, change := range blockedIPChanges.removed {
		state.appServer.NotifyIPUnblocked(change.cidr, change.description)
	}
	operatorTokenChanged, torChanged, i2pChanged := changedReloadSettings(state, newConfig)
	if torChanged {
		restartTorAfterReload(state)
	}
	if i2pChanged {
		restartI2PAfterReload(state, newConfig.Server.I2P)
	}
	if operatorTokenChanged {
		if err := state.appServer.RotateCSRFSecretAfterOperatorTokenChange(context.Background()); err != nil {
			state.logger.Warn("CSRF secret rotation after operator token regeneration failed", map[string]interface{}{"error": err.Error()})
		}
	}
	state.appServer.RefreshOperatorTokenHash()
	state.appServer.RefreshEncryptionKey(newConfig.Server.Security.EncryptionKey)
	go func() {
		if err := state.appServer.RefreshBrandingImages(context.Background()); err != nil {
			state.logger.Warn("branding image refresh after config reload failed", nil)
		}
	}()
}

func applyReloadedLocaleConfig(appConfig *config.AppConfig) {
	if appConfig == nil {
		return
	}
	i18n.GlobalTranslator().SetLocaleConfig(appConfig.Server.I18N.AvailableLanguages, appConfig.Server.I18N.DefaultLanguage)
}

type configuredIPBlockChange struct {
	cidr        string
	description string
}

type configuredIPBlockChangeSet struct {
	added   []configuredIPBlockChange
	removed []configuredIPBlockChange
}

func configuredIPBlockChanges(previous map[string]string, blocked []config.BlockedIPEntry, allowlist []config.AllowlistEntry) configuredIPBlockChangeSet {
	current := effectiveConfiguredIPBlocks(blocked, allowlist)
	changes := configuredIPBlockChangeSet{}
	for cidr, description := range current {
		if _, exists := previous[cidr]; !exists {
			changes.added = append(changes.added, configuredIPBlockChange{cidr: cidr, description: description})
		}
	}
	for cidr, description := range previous {
		if _, exists := current[cidr]; !exists {
			changes.removed = append(changes.removed, configuredIPBlockChange{cidr: cidr, description: description})
		}
	}
	sort.Slice(changes.added, func(i, j int) bool { return changes.added[i].cidr < changes.added[j].cidr })
	sort.Slice(changes.removed, func(i, j int) bool { return changes.removed[i].cidr < changes.removed[j].cidr })
	return changes
}

func effectiveConfiguredIPBlocks(blocked []config.BlockedIPEntry, allowlist []config.AllowlistEntry) map[string]string {
	result := make(map[string]string, len(blocked))
	for _, entry := range blocked {
		if entry.CIDR == "" || configuredIPBlockFullyAllowlisted(entry.CIDR, allowlist) {
			continue
		}
		if _, exists := result[entry.CIDR]; !exists {
			result[entry.CIDR] = entry.Description
		}
	}
	return result
}

func configuredIPBlockFullyAllowlisted(blockedCIDR string, allowlist []config.AllowlistEntry) bool {
	blocked, err := netip.ParsePrefix(blockedCIDR)
	if err != nil {
		return false
	}
	allowedPrefixes := make([]netip.Prefix, 0, len(allowlist))
	for _, entry := range allowlist {
		allowed, parseErr := netip.ParsePrefix(entry.CIDR)
		if parseErr == nil {
			allowedPrefixes = append(allowedPrefixes, allowed.Masked())
		}
	}
	return ipPrefixFullyCovered(blocked.Masked(), allowedPrefixes)
}

func ipPrefixFullyCovered(blocked netip.Prefix, allowlist []netip.Prefix) bool {
	hasOverlap := false
	for _, allowed := range allowlist {
		if allowed.Addr().BitLen() != blocked.Addr().BitLen() || !allowed.Overlaps(blocked) {
			continue
		}
		if allowed.Bits() <= blocked.Bits() {
			return true
		}
		hasOverlap = true
	}
	if !hasOverlap || blocked.Bits() == blocked.Addr().BitLen() {
		return false
	}
	first, second := splitIPPrefix(blocked)
	return ipPrefixFullyCovered(first, allowlist) && ipPrefixFullyCovered(second, allowlist)
}

func splitIPPrefix(prefix netip.Prefix) (netip.Prefix, netip.Prefix) {
	bits := prefix.Bits()
	first := netip.PrefixFrom(prefix.Addr(), bits+1).Masked()
	if prefix.Addr().Is4() {
		address := prefix.Addr().As4()
		address[bits/8] |= 1 << (7 - uint(bits%8))
		second := netip.PrefixFrom(netip.AddrFrom4(address), bits+1).Masked()
		return first, second
	}
	address := prefix.Addr().As16()
	address[bits/8] |= 1 << (7 - uint(bits%8))
	second := netip.PrefixFrom(netip.AddrFrom16(address), bits+1).Masked()
	return first, second
}

func reloadSMTPConfig(state *configReloadState, newConfig *config.AppConfig) {
	state.smtpConfigMu.Lock()
	defer state.smtpConfigMu.Unlock()
	host, port, mode, warnings := email.ResolveSMTPSettings(newConfig.Server.Notifications.Email.SMTP.Host, newConfig.Server.Notifications.Email.SMTP.Port, newConfig.Server.Notifications.Email.SMTP.TLS)
	for _, warning := range warnings {
		state.logger.Warn(warning, nil)
	}
	if host == "" {
		host, port = email.AutodetectSMTP(email.SMTPAutodetectHosts(config.GetFQDN()), nil)
	}
	state.appServer.SetRuntimeSMTP(host, port)
	changed := host != state.lastSMTPHost || port != state.lastSMTPPort || mode != state.lastSMTPMode
	state.lastSMTPHost, state.lastSMTPPort, state.lastSMTPMode = host, port, mode
	if host == "" {
		state.appServer.SetEmailTransportAvailable(false)
		state.logger.Warn("email.configured=false; no SMTP server is available", nil)
	} else if err := email.TestSMTPConfigMode(host, port, mode); err != nil {
		state.appServer.SetEmailTransportAvailable(false)
		state.logger.Warn("smtp connection test failed after configuration reload; email features disabled", map[string]interface{}{"host": host, "port": port, "error": err.Error()})
	} else {
		state.appServer.SetEmailTransportAvailable(true)
	}
	if changed && email.SMTPTLSVerificationSkipped(host) && mode != "none" {
		state.logger.Info("SMTP host "+host+" is a private address: TLS certificate verification skipped", nil)
	}
}

func changedReloadSettings(state *configReloadState, newConfig *config.AppConfig) (bool, bool, bool) {
	state.torConfigMu.Lock()
	operatorTokenChanged := state.lastOperatorToken != newConfig.Server.Token
	state.lastOperatorToken = newConfig.Server.Token
	torChanged := !reflect.DeepEqual(state.lastTorConfig, newConfig.Server.Tor)
	state.lastTorConfig = newConfig.Server.Tor
	state.torConfigMu.Unlock()
	state.i2pConfigMu.Lock()
	i2pChanged := !reflect.DeepEqual(state.lastI2PConfig, newConfig.Server.I2P)
	state.lastI2PConfig = newConfig.Server.I2P
	state.i2pConfigMu.Unlock()
	return operatorTokenChanged, torChanged, i2pChanged
}

func restartTorAfterReload(state *configReloadState) {
	go func() {
		<-state.torStartupComplete
		if !*state.torStartAttempted {
			return
		}
		state.torRestartMu.Lock()
		defer state.torRestartMu.Unlock()
		if err := state.torSvc.Restart(context.Background()); err != nil {
			state.logger.Warn("Tor restart after configuration reload failed", map[string]interface{}{"error": err.Error()})
			return
		}
		svcmetrics.SetTorState(state.torSvc.IsEnabled(), state.torSvc.IsRunning(), state.torSvc.GetStatus() == tor.TorServiceStatusConnected)
		state.serveTorProxy(state.torSvc.GetProxyListener())
	}()
}

func restartI2PAfterReload(state *configReloadState, newConfig config.I2PConfig) {
	go func() {
		<-state.i2pStartupComplete
		oldListener := state.i2pSvc.Listener()
		if err := state.i2pSvc.UpdateConfig(context.Background(), newConfig); err != nil {
			state.logger.Warn("I2P restart after configuration reload failed", map[string]interface{}{"error": err.Error()})
			return
		}
		state.appConfig.Server.I2P.Address = state.i2pSvc.Address()
		newListener := state.i2pSvc.Listener()
		if oldListener == nil && newListener != nil {
			if err := state.appServer.ServeOn(newListener); err != nil && err != http.ErrServerClosed {
				state.logger.Warn("I2P backend listener failed after configuration reload", map[string]interface{}{"error": err.Error()})
			}
		}
	}()
}

func createStartupServer(appConfig *config.AppConfig, configDir, dataDir string, engineMgr *engine.EngineManager, schemaMgr *database.SchemaManager, sched *scheduler.Scheduler, logger *logging.AppLogger, databaseReady bool) (*server.Server, error) {
	appServer := server.NewServer(appConfig, configDir, dataDir, engineMgr, schemaMgr, sched, logger)
	fallbackActive := schemaMgr.GetAppDatabase().RemoteFallbackActive(context.Background())
	if databaseRequiresMaintenance(databaseReady, fallbackActive) {
		setInitialDatabaseMaintenance(appServer, appConfig, configDir, dataDir, logger)
	} else if fallbackActive {
		clearInitialDatabaseMaintenance(appServer, configDir, dataDir, logger)
	}
	if err := applySchedulerConfig(sched, appConfig, logger); err != nil {
		return nil, err
	}
	if err := sched.RecoverInterruptedTasks(); err != nil {
		logger.Warn("scheduler startup recovery failed", map[string]interface{}{"error": err.Error()})
	}
	return appServer, nil
}

func databaseRequiresMaintenance(databaseReady, fallbackActive bool) bool {
	return !databaseReady && !fallbackActive
}

func databaseProbeRequiresMaintenance(dbErr error, fallbackActive bool) bool {
	return dbErr != nil && !fallbackActive
}

func clearInitialDatabaseMaintenance(appServer *server.Server, configDir, dataDir string, logger *logging.AppLogger) {
	persisted, active := maintenance.ReadMaintenanceStatus(dataDir)
	if !isDatabaseRecoveryMaintenance(active, persisted) {
		return
	}
	if err := maintenance.ClearMaintenanceStatus(dataDir); err != nil {
		logger.Warn("could not clear stale database maintenance status", map[string]interface{}{"error": err.Error()})
	}
	if err := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion()).SetMaintenanceMode(false); err != nil {
		logger.Warn("could not clear stale database maintenance mode", map[string]interface{}{"error": err.Error()})
		return
	}
	completeDatabaseMaintenanceExit(appServer, logger, "operator_restart", persisted.Since)
}

func isDatabaseRecoveryMaintenance(active bool, status *maintenance.MaintenanceStatus) bool {
	return active && status != nil && (status.Reason == "database_connection" || status.Reason == "file_write")
}

func setInitialDatabaseMaintenance(appServer *server.Server, appConfig *config.AppConfig, configDir, dataDir string, logger *logging.AppLogger) {
	now := time.Now().UTC()
	retryInterval, err := time.ParseDuration(appConfig.Server.Maintenance.SelfHealing.RetryInterval)
	if err != nil || retryInterval <= 0 {
		retryInterval = maintenance.MaintenanceRetryInterval
	}
	status := maintenance.MaintenanceStatus{
		Reason: "database_connection", Message: "The server cannot connect to its database. It is read-only while recovery is attempted.",
		Since: now, SelfHealing: maintenance.SelfHealingAttemptStatus(0, appConfig.Server.Maintenance.SelfHealing.MaxAttempts, now, now.Add(retryInterval)),
	}
	appServer.SetMaintenanceStatus(&status)
	if err := maintenance.WriteMaintenanceStatus(dataDir, status); err != nil {
		logger.Warn("could not persist initial database maintenance status", map[string]interface{}{"error": err.Error()})
	}
	if err := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion()).SetMaintenanceMode(true); err != nil {
		logger.Warn("could not persist initial maintenance mode", map[string]interface{}{"error": err.Error()})
	}
	if logger != nil {
		logger.Audit("server.maintenance_entered", "system", "system", "", "success", map[string]interface{}{"reason": status.Reason})
	}
}

func wireStartupServer(appServer *server.Server, logger *logging.AppLogger, torSvc *tor.TorService, i2pSvc *i2p.Service, healthRegistry *health.Registry, geoipSvc *geoip.GeoIPService, blocklistSvc *blocklist.BlocklistService, ipBlockSvc *ipblock.Service, sslSvc *ssl.SSLManager, updateManager *maintenance.MaintenanceManager) {
	appServer.SetTorService(torSvc)
	appServer.SetI2PService(i2pSvc)
	appServer.SetHealthRegistry(healthRegistry)
	appServer.SetTorControl(torSvc)
	appServer.SetGeoIPService(geoipSvc)
	appServer.SetBlocklistService(blocklistSvc)
	if err := appServer.WarmDatasetCache(context.Background()); err != nil {
		logger.Warn("initial dataset cache warming failed", map[string]interface{}{"error": err.Error()})
	}
	appServer.SetIPBlockService(ipBlockSvc)
	updateManager.SetLogger(logger)
	updateManager.SetUpdateFailureNotifier(appServer.NotifyUpdateFailure)
}

func recoverStartupUpdate(ctx context.Context, paths *config.AppPaths, updateManager *maintenance.MaintenanceManager, appServer *server.Server, logger *logging.AppLogger, attempt string, updatePhase startupUpdatePhase) error {
	if err := notifyWindowsRollback(paths.Data, appServer); err != nil {
		return err
	}
	if updatePhase.recovery != nil && updatePhase.recovery.Installed {
		result := updatePhase.recovery
		appServer.NotifyUpdateInstalled(result.PreviousVersion, result.AttemptedVersion)
	}
	if updatePhase.applyError != nil {
		if err := reportStartupUpdateFailure(updateManager, appServer, logger, updatePhase.applyError); err != nil {
			return err
		}
	}
	if updatePhase.applyAttempted {
		return nil
	}
	if !startupMayRecoverUpdate() {
		return nil
	}
	recovery, err := updateManager.RecoverPendingUpdate(attempt)
	if err != nil {
		appServer.NotifyUpdateFailure("unknown", "unknown", "recovery", "pending update recovery failed; the backup was retained for manual recovery")
		return fmt.Errorf("recover pending update: %w", err)
	}
	if recovery == nil {
		return applyStartupUpdate(ctx, updateManager, appServer, logger)
	}
	if recovery.Installed {
		appServer.NotifyUpdateInstalled(recovery.PreviousVersion, recovery.AttemptedVersion)
	}
	if recovery.RolledBack {
		appServer.NotifyUpdateFailure(recovery.PreviousVersion, recovery.AttemptedVersion, recovery.FailureStage, recovery.Reason)
		if err := updateManager.RestartAfterUpdate(); err != nil {
			return fmt.Errorf("restart restored update binary: %w", err)
		}
		return fmt.Errorf("restored previous update binary; restart did not replace this process")
	}
	return applyStartupUpdate(ctx, updateManager, appServer, logger)
}

func notifyWindowsRollback(dataDir string, appServer *server.Server) error {
	notice, err := maintenance.ReadWindowsRollbackNotice(dataDir)
	if err != nil {
		return fmt.Errorf("read startup update rollback notification: %w", err)
	}
	if notice == nil {
		return nil
	}
	appServer.NotifyUpdateFailure(notice.PreviousVersion, notice.AttemptedVersion, notice.FailureStage, notice.Reason)
	if err := maintenance.RemoveWindowsRollbackNotice(dataDir, notice.AttemptedVersion); err != nil {
		return fmt.Errorf("remove startup update rollback notification: %w", err)
	}
	return nil
}

func startupMayRecoverUpdate() bool {
	if runtime.GOOS == "windows" {
		return !startedElevated && !system.IsWindowsService()
	}
	return startedElevated || !system.IsRunningAsRoot()
}

func applyStartupUpdate(ctx context.Context, updateManager *maintenance.MaintenanceManager, appServer *server.Server, logger *logging.AppLogger) error {
	if !startedElevated {
		return nil
	}
	if err := updateManager.ApplyStagedUpdateAtStartupContext(ctx); err != nil {
		return reportStartupUpdateFailure(updateManager, appServer, logger, err)
	}
	return nil
}

func reportStartupUpdateFailure(updateManager *maintenance.MaintenanceManager, appServer *server.Server, logger *logging.AppLogger, err error) error {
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
		appServer.NotifyUpdateFailure("unknown", "unknown", "replacement", "the verified replacement is pending recovery; the service will stop and recover on its next start")
		return errors.Join(updateErr, pendingErr)
	}
	appServer.NotifyUpdateFailure(version.GetVersion(), "unknown", "verification", "the update could not be verified or installed; the current version remains active")
	logger.Error("staged update could not be installed; continuing with current binary", map[string]interface{}{"error": updateErr.Error()})
	return nil
}

func createStartupLogger(runtimeConfig config.RuntimeConfig) (*logging.AppLogger, error) {
	startupConfig := config.DefaultAppConfig()
	startupConfig.Runtime = runtimeConfig
	startupConfig.Server.Logs.Level = "info"
	startupConfig.Server.Logs.Debug.Enabled = false
	startupConfig.Server.Logs.Access.Enabled = false
	startupConfig.Server.Logs.Error.Enabled = false
	startupConfig.Server.Logs.Audit.Enabled = false
	startupConfig.Server.Logs.Security.Enabled = false
	startupConfig.Server.Logs.Auth.Enabled = false
	startupConfig.Server.Logs.App.Enabled = false
	startupConfig.Server.Logs.Server.Enabled = true
	startupConfig.Server.Logs.Server.Filename = "server.log"
	logger, err := logging.NewAppLogger(startupConfig)
	if err != nil {
		return nil, err
	}
	return logger, nil
}

func setupStartupPIDFile(serverConfig *config.AppConfig, runtimeConfig config.RuntimeConfig, startupPeek config.ServerStartupPeek, paths *config.AppPaths, appName string, testMode bool, pidFile string, instanceLock *startupInstanceLock) (string, func()) {
	explicit := runtimeConfig.PIDFileSet || os.Getenv("PID_FILE") != ""
	enabled := serverConfig.Server.PIDFile
	if startupPeek.PIDFileSet {
		enabled = startupPeek.PIDFile
	}
	if pidFile == "" {
		pidFile = paths.PIDFile
	}
	if testMode || (!explicit && !enabled) || pidFile == "" || runtime.GOOS == "windows" || system.IsRunningInContainer() {
		return pidFile, func() {}
	}
	if err := signalpkg.WritePIDFile(pidFile, appName, startedElevated); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(1)
	} else {
		instanceLock.releaseStartupGate()
	}
	return pidFile, func() { _ = signalpkg.RemovePIDFile(pidFile) }
}

func clearResetSearchCache(appConfig *config.AppConfig) (resultErr error) {
	if appConfig == nil || appConfig.Server.Cache.Type == "none" {
		return nil
	}
	settings := appConfig.Server.Cache
	ca, certificate, key, err := resetCacheTLSPaths(appConfig.Runtime.ConfigDir, settings)
	if err != nil {
		return err
	}
	ttl, timeout := resetCacheDurations(settings)
	backend, err := searchcache.NewSearchResultCache(searchcache.CacheConfig{
		Type: searchcache.CacheType(settings.Type), TTL: ttl, Timeout: timeout, URL: settings.URL,
		Addr: cacheBackendAddress(settings), Username: settings.Username, Password: settings.Password,
		DB: settings.DB, Prefix: settings.Prefix, TLS: settings.TLS,
		TLSSkipVerify: settings.TLSSkipVerify, TLSCA: ca, TLSCert: certificate, TLSKey: key,
		PoolSize: settings.PoolSize, MinIdle: settings.MinIdle,
	})
	if err != nil {
		return err
	}
	defer func() {
		resultErr = errors.Join(resultErr, backend.Close())
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := backend.Check(ctx); err != nil {
		return err
	}
	backend.Clear()
	return nil
}

func resetCacheTLSPaths(configDir string, settings config.CacheConfig) (string, string, string, error) {
	if configDir == "" {
		configDir = config.GetAppPaths("", "").Config
	}
	sslDir := filepath.Join(configDir, "ssl")
	resolveTLSFile := func(name string) (string, error) {
		if name == "" {
			return "", nil
		}
		return pathpkg.SafeFilePath(sslDir, name)
	}
	ca, err := resolveTLSFile(settings.TLSCA)
	if err != nil {
		return "", "", "", err
	}
	certificate, err := resolveTLSFile(settings.TLSCert)
	if err != nil {
		return "", "", "", err
	}
	key, err := resolveTLSFile(settings.TLSKey)
	if err != nil {
		return "", "", "", err
	}
	return ca, certificate, key, nil
}

func resetCacheDurations(settings config.CacheConfig) (time.Duration, time.Duration) {
	ttl, err := time.ParseDuration(settings.TTL)
	if err != nil || ttl <= 0 {
		ttl = time.Hour
	}
	timeout, err := time.ParseDuration(settings.Timeout)
	if err != nil || timeout <= 0 {
		timeout = 5 * time.Second
	}
	return ttl, timeout
}

func cacheBackendAddress(settings config.CacheConfig) string {
	if settings.URL != "" || settings.Host == "" || strings.HasPrefix(strings.ToLower(settings.Host), "unix://") {
		return ""
	}
	return net.JoinHostPort(settings.Host, strconv.Itoa(settings.Port))
}

func resetDatabaseAfterClearingCache(appConfig *config.AppConfig, clearCache func(*config.AppConfig) error, resetDatabase func() error) error {
	if cacheErr := clearCache(appConfig); cacheErr != nil {
		fmt.Fprintln(os.Stderr, "[WARN] Application cache was unavailable during reset; cached entries may remain")
	}
	return resetDatabase()
}

func loadConfiguredServer(configDir, dataDir string, runtimeConfig config.RuntimeConfig, address, port, baseURL, modeStr string, debug bool) (*config.AppConfig, string, string, error) {
	appConfig, configPath, err := config.LoadAppConfig(configDir, dataDir, runtimeConfig)
	if err != nil {
		return nil, "", "", fmt.Errorf("failed to load configuration: %w", err)
	}
	modeStr = applyLoadedRuntimeConfig(appConfig, runtimeConfig, configPath, modeStr)
	loadedServerConfig = appConfig
	mode.InitializeAppModeWithDebugOverride(modeStr, debug, runtimeConfig.DebugSet)
	svcmetrics.InitMetricsAppInfo(version.GetVersion(), version.CommitID, version.BuildTime, runtime.Version())
	if err := svcmetrics.ConfigureHTTPBuckets(appConfig.Server.Metrics.DurationBuckets, appConfig.Server.Metrics.SizeBuckets); err != nil {
		return nil, "", "", fmt.Errorf("configure Prometheus histogram buckets: %w", err)
	}
	svcmetrics.ConfigureSystemMetrics(appConfig.Server.Metrics.IncludeSystem, config.GetAppPaths(configDir, dataDir).Data)
	svcmetrics.ConfigureRuntimeMetrics(appConfig.Server.Metrics.IncludeRuntime)
	if err := applyServerOverrides(appConfig, address, port, baseURL, modeStr, configPath); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Failed to persist port to config: %v\n", err)
	}
	return appConfig, configPath, modeStr, nil
}

func configureServerLogger(logger **logging.AppLogger, appConfig *config.AppConfig, auditFileMode os.FileMode) error {
	(*logger).Close()
	configured, err := logging.NewAppLogger(appConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Logger initialization failed: %v\n", err)
		return fmt.Errorf("initialize configured logging: %w", err)
	}
	*logger = configured
	if err := configured.SetAuditFileMode(auditFileMode); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Audit log file mode update failed: %v\n", err)
	}
	return nil
}

type startupListeners struct {
	http           net.Listener
	https          net.Listener
	httpPort       string
	httpsPort      string
	primaryPort    string
	primaryIsHTTPS bool
}

func configureStartupListeners(appConfig *config.AppConfig, prebound map[string]net.Listener) startupListeners {
	httpPort, httpsPort := config.ParsePorts(appConfig.Server.Port, appConfig.Server.SSL.Enabled)
	var httpListener, httpsListener net.Listener
	if listener := loadedServerConfig.Runtime.Listener; listener != nil {
		httpListener = listener
		httpPort = strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
		httpsPort = ""
	} else {
		httpListener = prebound[httpPort]
		httpsListener = prebound[httpsPort]
	}
	primaryPort, primaryIsHTTPS := httpsPort, true
	if primaryPort == "" {
		primaryPort, primaryIsHTTPS = httpPort, false
	}
	return startupListeners{http: httpListener, https: httpsListener, httpPort: httpPort, httpsPort: httpsPort,
		primaryPort: primaryPort, primaryIsHTTPS: primaryIsHTTPS}
}

type startupBannerOptions struct {
	appConfig          *config.AppConfig
	appServer          *server.Server
	logger             *logging.AppLogger
	torSvc             *tor.TorService
	i2pSvc             *i2p.Service
	torStartupComplete <-chan struct{}
	i2pStartupComplete <-chan struct{}
	language           string
	httpListener       net.Listener
	httpsListener      net.Listener
	updateReadiness    *maintenance.UpdateReadinessWatchdog
}

func startupSMTPInfo(appConfig *config.AppConfig, appServer *server.Server, logger *logging.AppLogger) string {
	info := ""
	host, port, tlsMode, warnings := email.ResolveSMTPSettings(appConfig.Server.Notifications.Email.SMTP.Host,
		appConfig.Server.Notifications.Email.SMTP.Port, appConfig.Server.Notifications.Email.SMTP.TLS)
	for _, warning := range warnings {
		logger.Warn(warning, nil)
	}
	if host != "" && port > 0 {
		if err := email.TestSMTPConfigMode(host, port, tlsMode); err == nil {
			info = startupSMTPAddress(host, port)
			appServer.SetEmailTransportAvailable(true)
		} else {
			appServer.SetEmailTransportAvailable(false)
			logger.Warn("smtp connection test failed, email features disabled until next startup", map[string]interface{}{"host": host, "port": port, "error": err.Error()})
		}
	} else {
		detectedHost, detectedPort := email.AutodetectSMTP(email.SMTPAutodetectHosts(config.GetFQDN()), nil)
		if detectedHost != "" && detectedPort > 0 {
			host = detectedHost
			info = startupSMTPAddress(detectedHost, detectedPort)
			appServer.SetRuntimeSMTP(detectedHost, detectedPort)
			appServer.SetEmailTransportAvailable(true)
		}
	}
	if host == "" {
		appServer.SetEmailTransportAvailable(false)
		logger.Warn("email.configured=false; no SMTP server is available", nil)
	}
	if host != "" && email.SMTPTLSVerificationSkipped(host) && tlsMode != "none" {
		logger.Info("SMTP host "+host+" is a private address: TLS certificate verification skipped", nil)
	}
	return info
}

func startupDisplayURL(appConfig *config.AppConfig, primaryPort string, isHTTPS bool, logger *logging.AppLogger) string {
	address := getDisplayAddress(appConfig, primaryPort)
	if address == "" {
		if logger != nil {
			logger.Warn("public host unresolved; omitting startup URL", nil)
		}
		return ""
	}
	protocol := "http"
	if isHTTPS {
		protocol = "https"
	}
	if primaryPort == "80" || primaryPort == "443" {
		address = config.GetDisplayHost(appConfig)
	}
	return appendConfiguredBaseURL(protocol+"://"+address, appConfig.Server.BaseURL)
}

func startupListenerURLs(appConfig *config.AppConfig, httpListener, httpsListener net.Listener, logger *logging.AppLogger) []string {
	urls := make([]string, 0, 2)
	for _, listener := range []struct {
		listener net.Listener
		https    bool
	}{{httpListener, false}, {httpsListener, true}} {
		if listener.listener == nil {
			continue
		}
		_, port, err := net.SplitHostPort(listener.listener.Addr().String())
		if err != nil || port == "" {
			continue
		}
		if displayURL := startupDisplayURL(appConfig, port, listener.https, logger); displayURL != "" {
			urls = append(urls, displayURL)
		}
	}
	return urls
}

func printServerStartupBanner(options startupBannerOptions) error {
	displayURLs := startupListenerURLs(options.appConfig, options.httpListener, options.httpsListener, options.logger)
	smtpInfo := startupSMTPInfo(options.appConfig, options.appServer, options.logger)
	onionAddress, i2pAddress := waitForOverlayAddresses(options.torSvc, options.i2pSvc, options.torStartupComplete, options.i2pStartupComplete)
	setupToken := ""
	if options.appConfig.GeneratedServerToken {
		setupToken = options.appConfig.Server.Token
	}
	serverbanner.PrintServerStartupBanner(serverbanner.ServerBannerInfo{
		AppName: "VidVeil", Version: version.GetVersion(), AppMode: mode.AppModeString(),
		StartupDatetime: formatServerStartupTime(time.Now()), URLs: displayURLs,
		RunningAs: startupRunningAs(), ListeningOn: startupListeningAddress(options.httpListener, urlvar.GetPublicIP()),
		OnionURL: startupOverlayURL(onionAddress), I2PURL: startupOverlayURL(i2pAddress),
		SMTPAddress: smtpInfo, AdminToken: setupToken, Lang: options.language,
	})
	return checkStartupReadiness(options)
}

func checkStartupReadiness(options startupBannerOptions) error {
	if options.updateReadiness == nil {
		return nil
	}
	listener, useTLS := options.httpListener, false
	if options.httpsListener != nil {
		listener, useTLS = options.httpsListener, true
	}
	if err := waitForLocalUpdateReadiness(listener, useTLS, maintenance.UpdateReadinessTimeout); err != nil {
		return fmt.Errorf("update candidate readiness: %w", err)
	}
	if err := options.updateReadiness.MarkReady(); err != nil {
		return fmt.Errorf("mark update candidate ready: %w", err)
	}
	return nil
}

func startServerServing(ctx context.Context, appServer *server.Server, httpListener, httpsListener net.Listener, httpsPort string) (chan struct{}, chan error, chan struct{}) {
	signalReady := make(chan struct{})
	serverErrors := make(chan error, 1)
	listenerReady := make(chan struct{})
	go func() {
		readyChannels := make([]<-chan struct{}, 0, 2)
		if httpListener != nil && httpsListener != nil {
			startServerListener(appServer, httpListener, func(listener net.Listener) error { return appServer.ServeHTTPRedirectOn(listener, httpsPort) }, "HTTP redirect server", &readyChannels, serverErrors)
		} else {
			startServerListener(appServer, httpListener, appServer.ServeOn, "HTTP server", &readyChannels, serverErrors)
		}
		startServerListener(appServer, httpsListener, appServer.ServeTLSOn, "HTTPS server", &readyChannels, serverErrors)
		if !waitForServerListeners(readyChannels, serverErrors) {
			return
		}
		markRuntimeListenerReady()
		close(listenerReady)
		select {
		case <-signalReady:
		case <-ctx.Done():
		}
	}()
	return signalReady, serverErrors, listenerReady
}

func announceServerStartup(ctx context.Context, listenerReady, signalReady <-chan struct{}, serverErrors chan error, options startupBannerOptions) {
	select {
	case <-listenerReady:
	case err := <-serverErrors:
		serverErrors <- err
		return
	case <-ctx.Done():
		return
	}
	select {
	case <-signalReady:
	case <-ctx.Done():
		return
	}
	if err := printServerStartupBanner(options); err != nil {
		serverErrors <- err
		return
	}
	options.appServer.NotifyLifecycle(false, "")
}

func startServerListener(appServer *server.Server, listener net.Listener, serve func(net.Listener) error, label string, readyChannels *[]<-chan struct{}, serverErrors chan error) {
	if listener == nil {
		return
	}
	ready := make(chan struct{})
	*readyChannels = append(*readyChannels, ready)
	notifyingListener := &acceptNotifyingListener{Listener: listener, ready: ready}
	go func() {
		if err := serve(notifyingListener); err != nil && err != http.ErrServerClosed && !errors.Is(err, net.ErrClosed) {
			serverErrors <- fmt.Errorf("%s: %w", label, err)
		}
	}()
}

func waitForServerListeners(readyChannels []<-chan struct{}, serverErrors chan error) bool {
	for _, ready := range readyChannels {
		select {
		case <-ready:
		case err := <-serverErrors:
			serverErrors <- err
			return false
		case <-time.After(5 * time.Second):
			serverErrors <- errors.New("HTTP listener did not begin accepting connections within 5 seconds")
			return false
		}
	}
	return true
}

func markRuntimeListenerReady() {
	if loadedServerConfig == nil || loadedServerConfig.Runtime.Ready == nil {
		return
	}
	select {
	case <-loadedServerConfig.Runtime.Ready:
	default:
		close(loadedServerConfig.Runtime.Ready)
	}
}

func launchI2PStartup(enabled bool, startupComplete chan struct{}, startContext context.Context, service *i2p.Service, appConfig *config.AppConfig, appServer *server.Server, logger *logging.AppLogger) {
	if !enabled {
		close(startupComplete)
		return
	}
	go func() {
		defer close(startupComplete)
		runI2PStartup(startContext, service, appConfig, appServer, logger)
	}()
}

func runI2PStartup(ctx context.Context, service *i2p.Service, appConfig *config.AppConfig, appServer *server.Server, logger *logging.AppLogger) {
	var startErr error
	for attempt, delay := range [...]time.Duration{0, 30 * time.Second, 60 * time.Second, 120 * time.Second} {
		if attempt > 0 {
			if startErr == nil || service.State() != "error" || !strings.Contains(startErr.Error(), "i2pd SAM startup timed out") {
				break
			}
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					<-timer.C
				}
				return
			case <-timer.C:
			}
		}
		startErr = service.Start(ctx)
		if startErr == nil {
			break
		}
		logger.Warn("I2P eepsite startup attempt failed", map[string]interface{}{"attempt": attempt + 1, "error": startErr.Error()})
	}
	if startErr != nil {
		if ctx.Err() == nil {
			logger.Warn("I2P eepsite unavailable", map[string]interface{}{"error": startErr.Error()})
		}
		return
	}
	appConfig.Server.I2P.Address = service.Address()
	logger.Info("I2P eepsite started", map[string]interface{}{"address": service.Address(), "provider": service.Provider()})
	if listener := service.Listener(); listener != nil {
		if err := appServer.ServeOn(listener); err != nil && err != http.ErrServerClosed {
			logger.Warn("I2P backend listener stopped", map[string]interface{}{"error": err.Error()})
		}
	}
}

func launchTorStartup(enabled bool, startupComplete chan struct{}, service *tor.TorService, appConfig *config.AppConfig, serveProxy func(net.Listener), attempted *bool) {
	if !enabled {
		close(startupComplete)
		return
	}
	go func() {
		defer close(startupComplete)
		runTorStartup(service, appConfig, serveProxy, attempted)
	}()
}

func runTorStartup(service *tor.TorService, appConfig *config.AppConfig, serveProxy func(net.Listener), attempted *bool) {
	targetPort, err := torTargetPort(appConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Tor hidden service: invalid target port: %v\n", err)
		return
	}
	*attempted = true
	if err := service.Start(context.Background(), targetPort); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Tor hidden service: %v\n", err)
		svcmetrics.SetTorState(false, false, false)
		return
	}
	svcmetrics.SetTorState(service.IsEnabled(), service.IsRunning(), service.GetStatus() == tor.TorServiceStatusConnected)
	if address := service.GetOnionAddress(); address != "" {
		appConfig.Server.Tor.OnionAddress = address
	}
	if service.UseNetworkEnabled() && service.OutboundEnabled() {
		fmt.Println("[INFO] Tor outbound network enabled - engine queries are anonymized")
	}
	serveProxy(service.GetProxyListener())
}

func torTargetPort(appConfig *config.AppConfig) (int, error) {
	httpPort, httpsPort := config.ParsePorts(appConfig.Server.Port, appConfig.Server.SSL.Enabled)
	if httpPort == "" {
		httpPort = httpsPort
	}
	port, err := strconv.Atoi(httpPort)
	if err != nil {
		return 0, fmt.Errorf("invalid target port %q: %w", httpPort, err)
	}
	return port, nil
}

type databaseHealthMonitorDeps struct {
	appConfig     *config.AppConfig
	configPath    string
	configDir     string
	dataDir       string
	paths         *config.AppPaths
	store         *database.AppDatabase
	schemaMgr     *database.SchemaManager
	ipBlockSvc    *ipblock.Service
	appServer     *server.Server
	logger        *logging.AppLogger
	manager       *maintenance.MaintenanceManager
	databaseReady bool
}

type databaseHealthMonitorState struct {
	inMaintenance         bool
	recoveredAfterRestart bool
	maintenanceSince      time.Time
	healingAttempts       uint64
	databaseInitialized   bool
}

func startDatabaseHealthMonitor(testMode bool, ctx context.Context, appConfig *config.AppConfig, configPath, configDir, dataDir string, paths *config.AppPaths, store *database.AppDatabase, schemaMgr *database.SchemaManager, ipBlockSvc *ipblock.Service, appServer *server.Server, logger *logging.AppLogger, databaseReady bool) {
	manager := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion())
	manager.SetDatabase(store)
	manager.SetLogger(logger)
	manager.SetBackupDirectoryExplicit(strings.TrimSpace(appConfig.Server.Backup.Dir) != "" || strings.TrimSpace(os.Getenv("BACKUP_DIR")) != "")
	configureMaintenanceDatabaseCache(manager, appConfig, dataDir)
	if testMode {
		return
	}
	deps := databaseHealthMonitorDeps{
		appConfig: appConfig, configPath: configPath, configDir: configDir, dataDir: dataDir,
		paths: paths, store: store, schemaMgr: schemaMgr, ipBlockSvc: ipBlockSvc,
		appServer: appServer, logger: logger, manager: manager, databaseReady: databaseReady,
	}
	go runDatabaseHealthMonitor(ctx, deps)
}

func runDatabaseHealthMonitor(ctx context.Context, deps databaseHealthMonitorDeps) {
	interval := maintenanceRetryInterval(deps.appConfig.Server.Maintenance.SelfHealing.RetryInterval)
	state := initialDatabaseHealthState(deps.dataDir, deps.databaseReady)
	for ctx.Err() == nil {
		dbErr := probeDatabaseHealth(ctx, &state, deps)
		fallbackActive := deps.store.RemoteFallbackActive(ctx)
		if dbErr != nil && fallbackActive {
			if state.inMaintenance {
				if err := deps.manager.SetMaintenanceMode(false); err == nil {
					recoveryCause := "self_healing"
					if state.recoveredAfterRestart {
						recoveryCause = "operator_restart"
					}
					state.inMaintenance = false
					if err := maintenance.ClearMaintenanceStatus(deps.dataDir); err != nil {
						deps.logger.Warn("could not clear stale database maintenance status", map[string]interface{}{"error": err.Error()})
					}
					completeDatabaseMaintenanceExit(deps.appServer, deps.logger, recoveryCause, state.maintenanceSince)
					state.recoveredAfterRestart = false
					state.maintenanceSince = time.Time{}
				}
			}
		}
		writeErr := probeDataDirectoryWrite(deps.paths.Data)
		if databaseProbeRequiresMaintenance(dbErr, fallbackActive) || writeErr != nil {
			if !state.inMaintenance {
				enterDatabaseMaintenance(&state, deps, dbErr, writeErr, interval)
			}
			if updateDatabaseMaintenance(&state, deps, dbErr, writeErr, interval) {
				return
			}
		} else if state.inMaintenance {
			exitDatabaseMaintenance(&state, deps)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func maintenanceRetryInterval(value string) time.Duration {
	interval, err := time.ParseDuration(value)
	if err != nil || interval <= 0 {
		return maintenance.MaintenanceRetryInterval
	}
	return interval
}

func initialDatabaseHealthState(dataDir string, databaseReady bool) databaseHealthMonitorState {
	state := databaseHealthMonitorState{databaseInitialized: databaseReady}
	if persisted, active := maintenance.ReadMaintenanceStatus(dataDir); active && persisted != nil && (persisted.Reason == "database_connection" || persisted.Reason == "file_write") {
		state.inMaintenance = true
		state.recoveredAfterRestart = databaseReady
		state.maintenanceSince = persisted.Since
	}
	return state
}

func probeDatabaseHealth(ctx context.Context, state *databaseHealthMonitorState, deps databaseHealthMonitorDeps) error {
	dbErr := pingDatabaseForRecovery(deps.store)
	if dbErr != nil || state.databaseInitialized {
		return dbErr
	}
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	recordFirstRun, err := resetRecoveredDatabaseIfStale(initCtx, deps.schemaMgr, deps.appConfig)
	if err != nil {
		return err
	}
	if err := initializeRecoveredDatabase(initCtx, deps.schemaMgr, deps.appConfig, deps.configPath, deps.configDir, deps.dataDir, recordFirstRun); err != nil {
		return err
	}
	if err := initCtx.Err(); err != nil {
		return err
	}
	if err := deps.ipBlockSvc.SetDatabase(initCtx, deps.store); err != nil {
		return err
	}
	if err := deps.appServer.RefreshDatabaseDependencies(); err != nil {
		return err
	}
	state.databaseInitialized = true
	return nil
}

func resetRecoveredDatabaseIfStale(ctx context.Context, manager *database.SchemaManager, appConfig *config.AppConfig) (bool, error) {
	version, hasSchema, err := manager.SpecVersionState(ctx)
	if err != nil {
		return false, err
	}
	if !hasSchema || !config.SpecVersionRequiresReset(version) {
		return false, nil
	}
	if !config.SpecResetEnabled() {
		fmt.Fprintf(os.Stderr, "[WARN] Connected database spec version %s is older than required version %s; app_reset is not set\n", version, config.SpecVersionRequiredAt(time.Now()))
		return false, nil
	}
	if err := resetDatabaseAfterClearingCache(appConfig, clearResetSearchCache, func() error {
		return manager.ResetSchema(ctx)
	}); err != nil {
		return false, fmt.Errorf("reset stale connected database: %w", err)
	}
	fmt.Fprintf(os.Stderr, "[WARN] Reset stale connected database spec version %s; required version is %s\n", version, config.SpecVersionRequiredAt(time.Now()))
	return true, nil
}

func enterDatabaseMaintenance(state *databaseHealthMonitorState, deps databaseHealthMonitorDeps, dbErr, writeErr error, interval time.Duration) {
	if err := deps.manager.SetMaintenanceMode(true); err != nil {
		fmt.Fprintf(os.Stderr, "[WARN] Unable to persist maintenance mode: %v\n", err)
	}
	state.inMaintenance = true
	state.maintenanceSince = time.Now().UTC()
	state.healingAttempts = 0
	if deps.logger != nil {
		deps.logger.Audit("server.maintenance_entered", "system", "system", "", "success", map[string]interface{}{
			"reason": "database_connection or file_write",
		})
	}
	if deps.appServer != nil {
		deps.appServer.NotifyMaintenance(true, "database_connection or file_write", 0)
	}
	if dbErr != nil {
		fmt.Fprintf(os.Stderr, "[WARN] DB unavailable (%v) — entering maintenance mode; retrying every %s\n", dbErr, interval)
		return
	}
	fmt.Fprintf(os.Stderr, "[WARN] File-write failure (%v) — entering maintenance mode; retrying every %s\n", writeErr, interval)
}

func updateDatabaseMaintenance(state *databaseHealthMonitorState, deps databaseHealthMonitorDeps, dbErr, writeErr error, interval time.Duration) bool {
	state.healingAttempts++
	lastAttempt := time.Now().UTC()
	nextAttempt := lastAttempt.Add(interval)
	cleanupMaintenanceDiskPressure(deps)
	reason, message := databaseMaintenanceReason(dbErr)
	selfHealing := maintenance.SelfHealingAttemptStatus(state.healingAttempts, deps.appConfig.Server.Maintenance.SelfHealing.MaxAttempts, lastAttempt, nextAttempt)
	status := maintenance.MaintenanceStatus{
		Reason: reason, Message: message, Diagnostic: maintenanceDiagnostic(dbErr, writeErr), Since: state.maintenanceSince,
		SelfHealing: selfHealing,
	}
	if err := maintenance.WriteMaintenanceStatus(deps.dataDir, status); err != nil {
		fmt.Fprintf(os.Stderr, "[WARN] Unable to persist maintenance recovery status: %v\n", err)
	}
	deps.appServer.SetMaintenanceStatus(&status)
	if !selfHealing.Exhausted {
		return false
	}
	deps.logger.Audit("server.self_healing_exhausted", "system", "system", "", "failure", map[string]interface{}{"reason": reason, "attempts": state.healingAttempts})
	deps.appServer.NotifySelfHealingExhausted(reason, state.healingAttempts)
	return true
}

func cleanupMaintenanceDiskPressure(deps databaseHealthMonitorDeps) {
	total, free, err := maintenance.DiskSpace(deps.paths.Data)
	if err != nil || total <= 0 {
		return
	}
	usedPercent := int((total - free) * 100 / total)
	if usedPercent < deps.appConfig.Server.Maintenance.Cleanup.DiskThreshold {
		return
	}
	if err := deps.manager.SyncFallbackBackups(); err != nil {
		deps.logger.Warn("backup fallback disk-check sync failed", map[string]interface{}{"error": err.Error()})
	}
	freed, err := deps.manager.CleanupDiskPressure(deps.appConfig.Server.Backup.Retention, deps.paths.Log, deps.appConfig.Server.Maintenance.Cleanup.LogRetentionDays)
	if err != nil {
		deps.logger.Warn("maintenance disk cleanup failed", map[string]interface{}{"error": err.Error(), "used_percent": usedPercent})
		return
	}
	deps.logger.Info("maintenance disk cleanup completed", map[string]interface{}{"bytes_freed": freed, "used_percent": usedPercent})
}

func databaseMaintenanceReason(dbErr error) (string, string) {
	if dbErr != nil {
		return "database_connection", "The server cannot connect to its database. It is read-only while recovery is attempted."
	}
	return "file_write", "The server cannot write to its data directory. It is read-only while recovery is attempted."
}

func exitDatabaseMaintenance(state *databaseHealthMonitorState, deps databaseHealthMonitorDeps) {
	if err := deps.manager.SetMaintenanceMode(false); err != nil {
		return
	}
	recoveryCause := "self_healing"
	if state.recoveredAfterRestart {
		recoveryCause = "operator_restart"
	}
	state.inMaintenance = false
	completeDatabaseMaintenanceExit(deps.appServer, deps.logger, recoveryCause, state.maintenanceSince)
	fmt.Println("[INFO] Health restored — exiting maintenance mode")
}

func completeDatabaseMaintenanceExit(appServer *server.Server, logger *logging.AppLogger, cause string, since time.Time) {
	duration := time.Since(since)
	if since.IsZero() || duration < 0 {
		duration = 0
	}
	if logger != nil {
		logger.Audit("server.maintenance_exited", "system", "system", "", "success", map[string]interface{}{
			"duration": duration.Round(time.Second).String(),
		})
	}
	if appServer != nil {
		appServer.SetMaintenanceStatus(nil)
		appServer.NotifyMaintenance(false, cause, duration)
	}
}

type resolvedStartupConfiguration struct {
	options startupRuntimeOptions
	peek    config.ServerStartupPeek
	address string
	port    string
}

func resolveRunConfiguration(serverConfig *config.AppConfig) (resolvedStartupConfiguration, bool, *startupInstanceLock, error) {
	if serverConfig == nil {
		return resolvedStartupConfiguration{}, false, nil, errors.New("app.Run requires parsed runtime configuration")
	}
	options := resolveStartupRuntimeOptions(serverConfig)
	initializeStartupOutput(serverConfig, options.color)
	propagateStartupEnvironment(options)
	if dispatchRuntimeCommand(options.sub, options.configDir, options.dataDir, options.serviceLang) {
		return resolvedStartupConfiguration{}, true, nil, nil
	}
	paths := pathpkg.GetAppPaths(options.configDir, options.dataDir)
	instanceLock, err := acquireStartupInstanceLock(paths.Config)
	if err != nil {
		return resolvedStartupConfiguration{}, false, nil, err
	}
	if !options.runtimeConfig.TestMode && runtime.GOOS != "windows" && !system.IsRunningInContainer() {
		pidPath := options.pidFile
		if pidPath == "" {
			pidPath = paths.PIDFile
		}
		running, _, err := signalpkg.CheckPIDFile(pidPath, pathpkg.ProjectName)
		if err != nil {
			releaseStartupInstanceLock(instanceLock)
			return resolvedStartupConfiguration{}, false, nil, fmt.Errorf("inspect existing server process: %w", err)
		}
		if running {
			releaseStartupInstanceLock(instanceLock)
			return resolvedStartupConfiguration{}, false, nil, errors.New("already running")
		}
	}
	peek := config.PeekServerStartupSettings(filepath.Join(paths.Config, "server.yml"), startedElevated)
	address := options.address
	if address == "" {
		address = peek.Address
	}
	if address == "" {
		address = serverConfig.Server.Address
	}
	port := options.port
	if port == "" {
		port = peek.Port
	}
	if port == "" {
		port = serverConfig.Server.Port
	}
	options.runtimeConfig.PeekDaemonize = peek.Daemonize
	return resolvedStartupConfiguration{options: options, peek: peek, address: address, port: port}, false, instanceLock, nil
}

type startupInstanceLock struct {
	lifetime    *flock.Flock
	releaseGate func() error
}

func (lock *startupInstanceLock) releaseStartupGate() {
	if lock == nil || lock.releaseGate == nil {
		return
	}
	if err := lock.releaseGate(); err != nil {
		fmt.Fprintf(os.Stderr, "[WARN] Unable to release server startup gate: %v\n", err)
	}
	lock.releaseGate = nil
}

func acquireStartupInstanceLock(configDir string) (*startupInstanceLock, error) {
	if err := pathpkg.EnsureParents(configDir, 0755); err != nil {
		return nil, fmt.Errorf("prepare parent for configuration directory lock: %w", err)
	}
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return nil, fmt.Errorf("create configuration directory for instance lock: %w", err)
	}
	lockPath := filepath.Join(configDir, "instance.lock")
	lifetime := flock.New(lockPath, flock.SetPermissions(0600))
	acquired, err := lifetime.TryRLock()
	if err != nil {
		return nil, fmt.Errorf("lock server instance: %w", err)
	}
	if !acquired {
		return nil, errors.New("already running")
	}
	gateFile, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		_ = lifetime.Unlock()
		return nil, fmt.Errorf("open server startup gate: %w", err)
	}
	releaseGate, acquired, err := acquireStartupGate(gateFile, lockPath)
	if err != nil {
		_ = lifetime.Unlock()
		return nil, fmt.Errorf("lock server startup gate: %w", err)
	}
	if !acquired {
		_ = lifetime.Unlock()
		return nil, errors.New("already running")
	}
	return &startupInstanceLock{lifetime: lifetime, releaseGate: releaseGate}, nil
}

func releaseStartupInstanceLock(lock *startupInstanceLock) {
	if lock == nil || lock.lifetime == nil {
		return
	}
	lock.releaseStartupGate()
	if err := lock.lifetime.Unlock(); err != nil {
		fmt.Fprintf(os.Stderr, "[WARN] Unable to release server instance lock: %v\n", err)
	}
}

func upgradeStartupInstanceLock(lock *startupInstanceLock) error {
	if lock == nil || lock.lifetime == nil {
		return errors.New("instance lock is unavailable for reset")
	}
	acquired, err := lock.lifetime.TryLock()
	if err != nil {
		return fmt.Errorf("lock stale server instance for reset: %w", err)
	}
	if !acquired {
		return errors.New("already running")
	}
	return nil
}

func downgradeStartupInstanceLock(lock *startupInstanceLock) error {
	if lock == nil || lock.lifetime == nil {
		return errors.New("instance lock is unavailable after reset")
	}
	if err := lock.lifetime.Unlock(); err != nil {
		return fmt.Errorf("release exclusive instance lock after reset: %w", err)
	}
	if err := lock.lifetime.RLock(); err != nil {
		return fmt.Errorf("reacquire shared instance lock after reset: %w", err)
	}
	return nil
}

type startupResetAssessment struct {
	options       startupRuntimeOptions
	appConfig     *config.AppConfig
	configPath    string
	configStale   bool
	databaseStale bool
	recorded      string
}

func preflightStartupReset(ctx context.Context, resolved resolvedStartupConfiguration, lock *startupInstanceLock) (bool, error) {
	assessment, stale, err := assessStartupReset(ctx, resolved.options)
	if err != nil || !stale {
		return false, err
	}
	if !config.SpecResetEnabled() {
		fmt.Fprintf(os.Stderr, "[WARN] Installation spec version %s is older than required version %s; app_reset is not set\n", assessment.recorded, config.SpecVersionRequiredAt(time.Now()))
		return false, nil
	}
	if err := upgradeStartupInstanceLock(lock); err != nil {
		return false, err
	}
	resetCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := performStartupReset(resetCtx, assessment); err != nil {
		return false, err
	}
	if err := downgradeStartupInstanceLock(lock); err != nil {
		return false, err
	}
	fmt.Fprintf(os.Stderr, "[WARN] Reset installation recorded spec version %s; required version is %s\n", assessment.recorded, config.SpecVersionRequiredAt(time.Now()))
	return true, nil
}

func assessStartupReset(ctx context.Context, options startupRuntimeOptions) (startupResetAssessment, bool, error) {
	appConfig, configPath, err := config.LoadAppConfigReadOnly(options.configDir, options.dataDir, options.runtimeConfig)
	if err != nil {
		return startupResetAssessment{}, false, err
	}
	priorApplicationData, err := startupHasPriorApplicationData(appConfig, options.configDir, options.dataDir)
	if err != nil {
		return startupResetAssessment{}, false, err
	}
	databaseVersion, databaseHasSchema, unavailable, err := inspectStartupDatabaseVersion(ctx, appConfig, options)
	if err != nil {
		return startupResetAssessment{}, false, err
	}
	if unavailable {
		return startupResetAssessment{}, false, nil
	}
	configVersion := strings.TrimSpace(appConfig.Server.SpecVersion)
	assessment := startupResetAssessment{
		options:       options,
		appConfig:     appConfig,
		configPath:    configPath,
		configStale:   (configVersion != "" && config.SpecVersionRequiresReset(configVersion)) || (configVersion == "" && (priorApplicationData || databaseHasSchema)),
		databaseStale: databaseHasSchema && config.SpecVersionRequiresReset(databaseVersion),
		recorded:      configVersion,
	}
	if assessment.databaseStale && (assessment.recorded == "" || databaseVersion < assessment.recorded) {
		assessment.recorded = databaseVersion
	}
	if assessment.recorded == "" {
		assessment.recorded = "missing"
	}
	return assessment, assessment.configStale || assessment.databaseStale, nil
}

func inspectStartupDatabaseVersion(ctx context.Context, appConfig *config.AppConfig, options startupRuntimeOptions) (string, bool, bool, error) {
	databaseConfig, err := configuredDatabaseConfig(appConfig, options.configDir, options.dataDir)
	if err != nil {
		return "", false, false, err
	}
	driver := database.Driver(strings.ToLower(strings.TrimSpace(appConfig.Server.Database.Driver)))
	remote := driver == database.DriverLibSQL || driver == database.DriverPostgres || driver == database.DriverMySQL || driver == database.DriverMSSQL
	var schemaMgr *database.SchemaManager
	if remote || databaseConfig.Path == ":memory:" {
		schemaMgr, err = database.NewReadOnlySchemaManagerWithConfig(databaseConfig)
	} else if _, statErr := os.Stat(databaseConfig.Path); statErr == nil {
		schemaMgr, err = database.NewReadOnlySchemaManagerWithConfig(databaseConfig)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", false, false, fmt.Errorf("inspect configured database before reset: %w", statErr)
	}
	if err != nil {
		if remote {
			fmt.Fprintf(os.Stderr, "[WARN] Remote database unavailable during reset check: %v; no data was deleted\n", err)
			return "", false, true, nil
		}
		return "", false, false, fmt.Errorf("open configured database read-only for reset check: %w", err)
	}
	if schemaMgr == nil {
		return "", false, false, nil
	}
	version, hasSchema, err := schemaMgr.SpecVersionState(ctx)
	closeErr := schemaMgr.Close()
	if err != nil || closeErr != nil {
		if remote {
			fmt.Fprintf(os.Stderr, "[WARN] Remote database unavailable during reset check: %v; no data was deleted\n", errors.Join(err, closeErr))
			return "", false, true, nil
		}
		return "", false, false, errors.Join(err, closeErr)
	}
	return version, hasSchema, false, nil
}

func performStartupReset(ctx context.Context, assessment startupResetAssessment) error {
	options := assessment.options
	appConfig := assessment.appConfig
	if assessment.databaseStale {
		writable, err := openStartupSchemaManager(appConfig, options.configDir, options.dataDir)
		if err != nil {
			return fmt.Errorf("open stale database for reset: %w", err)
		}
		resetErr := resetDatabaseAfterClearingCache(appConfig, clearResetSearchCache, func() error {
			return writable.ResetSchema(ctx)
		})
		closeErr := writable.Close()
		if resetErr != nil || closeErr != nil {
			return errors.Join(resetErr, closeErr)
		}
	}
	if !assessment.configStale {
		return nil
	}
	preservedDatabaseFiles, err := resetDatabaseFilesToPreserve(appConfig, options.configDir, options.dataDir, assessment.databaseStale)
	if err != nil {
		return err
	}
	resetPaths := &config.AppPaths{
		Config: appConfig.Runtime.ConfigDir,
		Data:   appConfig.Runtime.DataDir,
		Cache:  appConfig.Runtime.CacheDir,
		Log:    appConfig.Runtime.LogDir,
		Backup: appConfig.Runtime.BackupDir,
	}
	externalDatabasePaths, err := externalDatabaseResetPaths(appConfig, options.configDir, options.dataDir)
	if err != nil {
		return err
	}
	resetLinkedFiles, err := resetLinkedDatabaseFiles(appConfig, options.configDir, options.dataDir, assessment.databaseStale)
	if err != nil {
		return err
	}
	resetPaths = restrictResetPathsToOwnedDirectories(resetPaths, externalDatabasePaths...)
	if err := config.WriteResetConnectionConfig(assessment.configPath, appConfig); err != nil {
		return err
	}
	return config.ResetInstallationDirectoriesWithVersion(resetPaths, preservedDatabaseFiles, config.SpecVersionToRecord(time.Now()), resetLinkedFiles...)
}

func bindServingListeners(appConfig *config.AppConfig, httpPort, httpsPort string, httpListener, httpsListener net.Listener, logger *logging.AppLogger) (net.Listener, net.Listener, string, bool, error) {
	for _, listener := range []struct {
		port   string
		target *net.Listener
	}{{httpPort, &httpListener}, {httpsPort, &httpsListener}} {
		if listener.port == "" || *listener.target != nil {
			continue
		}
		addr := net.JoinHostPort(strings.Trim(appConfig.Server.Address, "[]"), listener.port)
		*listener.target, _ = bindServingListener(addr, logger)
	}
	if httpListener == nil && httpsListener == nil {
		return nil, nil, "", false, errors.New("no configured HTTP listener could be bound")
	}
	if httpsListener != nil {
		return httpListener, httpsListener, httpsPort, true, nil
	}
	return httpListener, httpsListener, httpPort, false, nil
}

func bindServingListener(addr string, logger *logging.AppLogger) (net.Listener, error) {
	listener, err := netutil.ListenTCP(addr)
	if err != nil {
		logger.Error("listener bind failed", map[string]interface{}{"address": addr, "error": err.Error()})
	}
	return listener, err
}

func registerStartupSignals(ctx context.Context, logger *logging.AppLogger, appConfig *config.AppConfig, startTime time.Time, signalReady chan<- struct{}) (<-chan os.Signal, context.CancelFunc) {
	signalpkg.SetLogReopenFunc(func() { logger.Reopen() })
	signalpkg.SetStatusDumpFunc(func() {
		fmt.Fprintf(os.Stderr, "[STATUS] Server running on %s\n", net.JoinHostPort(strings.Trim(appConfig.Server.Address, "[]"), appConfig.Server.Port))
		fmt.Fprintf(os.Stderr, "[STATUS] Mode: %s, Debug: %v\n", appConfig.Server.Mode, mode.IsDebugEnabled())
		fmt.Fprintf(os.Stderr, "[STATUS] Uptime: %v\n", time.Since(startTime))
	})
	signalContext, cancelSignalWait := context.WithCancel(ctx)
	shutdownSignal := make(chan os.Signal, 1)
	go func() { shutdownSignal <- signalpkg.WaitForShutdown(signalContext) }()
	close(signalReady)
	return shutdownSignal, cancelSignalWait
}

func waitForServerShutdown(shutdownSignal <-chan os.Signal, serverErrors <-chan error, appServer *server.Server, cancelI2P context.CancelFunc) error {
	select {
	case serverErr := <-serverErrors:
		cancelI2P()
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelShutdown()
		if shutdownErr := appServer.Shutdown(shutdownCtx); shutdownErr != nil {
			return errors.Join(serverErr, fmt.Errorf("server shutdown: %w", shutdownErr))
		}
		return serverErr
	case sig := <-shutdownSignal:
		return finishSignalShutdown(sig, appServer, cancelI2P)
	}
}

func finishSignalShutdown(sig os.Signal, appServer *server.Server, cancelI2P context.CancelFunc) error {
	fmt.Printf("\n%s Received %v, shutting down gracefully...\n", terminal.StopIcon(), sig)
	signalpkg.BeginShutdown()
	cancelI2P()
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelShutdown()
	if err := appServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("server shutdown: %w", err)
	}
	appServer.NotifyLifecycle(true, shutdownLifecycleReason(sig))
	if signalpkg.IsUpdateRestart(sig) {
		return errStagedUpdateRestart
	}
	fmt.Printf("%s Server stopped\n", terminal.StatusIcon(true))
	return nil
}

func shutdownLifecycleReason(sig os.Signal) string {
	if signalpkg.IsUpdateRestart(sig) {
		return "update restart"
	}
	return "signal"
}

type startupServingOptions struct {
	ctx                context.Context
	appConfig          *config.AppConfig
	paths              *config.AppPaths
	appName            string
	testMode           bool
	logger             *logging.AppLogger
	appServer          *server.Server
	torSvc             *tor.TorService
	i2pSvc             *i2p.Service
	i2pCtx             context.Context
	cancelI2P          context.CancelFunc
	updateReadiness    *maintenance.UpdateReadinessWatchdog
	language           string
	httpListener       net.Listener
	httpsListener      net.Listener
	httpPort           string
	httpsPort          string
	torStartupComplete chan struct{}
	i2pStartupComplete chan struct{}
	torStartAttempted  *bool
}

type startupServingRuntime struct {
	signalReady  chan struct{}
	serverErrors chan error
}

func startStartupServing(options startupServingOptions) (startupServingRuntime, error) {
	reapplyStartupOwnership(options.testMode, options.appName, options.paths)
	httpListener, httpsListener, _, _, err := bindServingListeners(
		options.appConfig, options.httpPort, options.httpsPort, options.httpListener, options.httpsListener, options.logger)
	if err != nil {
		return startupServingRuntime{}, err
	}
	serveProxy := func(listener net.Listener) { serveTorProxy(options.appServer, options.logger, listener) }
	launchI2PStartup(options.appConfig.Server.I2P.Enabled, options.i2pStartupComplete, options.i2pCtx,
		options.i2pSvc, options.appConfig, options.appServer, options.logger)
	launchTorStartup(!options.testMode && options.appConfig.Server.Tor.Enabled, options.torStartupComplete,
		options.torSvc, options.appConfig, serveProxy, options.torStartAttempted)
	signalReady, serverErrors, listenerReady := startServerServing(options.ctx, options.appServer, httpListener, httpsListener, options.httpsPort)
	go announceServerStartup(options.ctx, listenerReady, signalReady, serverErrors, startupBannerOptions{
		appConfig: options.appConfig, appServer: options.appServer, logger: options.logger,
		torSvc: options.torSvc, i2pSvc: options.i2pSvc, torStartupComplete: options.torStartupComplete,
		i2pStartupComplete: options.i2pStartupComplete,
		language:           options.language, httpListener: httpListener, httpsListener: httpsListener,
		updateReadiness: options.updateReadiness,
	})
	return startupServingRuntime{signalReady: signalReady, serverErrors: serverErrors}, nil
}

func reapplyStartupOwnership(testMode bool, appName string, paths *config.AppPaths) {
	if testMode || !system.IsRunningAsRoot() {
		return
	}
	if _, _, err := system.EnsureSystemUserWithBackupDir(appName, startupDirectoriesToOwn(paths, true), paths.Backup); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to re-apply ownership before privilege drop: %v\n", err)
		requestExit(1)
	}
}

func prepareStartupDatabase(appConfig *config.AppConfig, configPath, configDir, dataDir string, loggers ...*logging.AppLogger) (*database.SchemaManager, *database.AppDatabase, bool, error) {
	priorApplicationData, err := startupHasPriorApplicationData(appConfig, configDir, dataDir)
	if err != nil {
		return nil, nil, false, err
	}
	recordFirstRun := appConfig.Runtime.ResetPerformed
	schemaMgr, err := openStartupSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to initialize database: %v\n", err)
		return nil, nil, false, fmt.Errorf("failed to prepare database: %w", err)
	}
	store := schemaMgr.GetAppDatabase()
	databaseReady := pingStartupDatabase(store)
	driver := database.Driver(strings.ToLower(strings.TrimSpace(appConfig.Server.Database.Driver)))
	remoteDatabase := driver == database.DriverLibSQL || driver == database.DriverPostgres || driver == database.DriverMySQL || driver == database.DriverMSSQL
	if !databaseReady && remoteDatabase {
		warnRemoteDatabaseUnavailable(store)
	}
	if databaseReady {
		startupInitCtx, cancelStartupInit := context.WithTimeout(context.Background(), 5*time.Minute)
		if !store.RemoteFallbackActive(startupInitCtx) {
			schemaMgr, store, databaseReady, recordFirstRun = prepareStartupDatabaseVersionState(
				startupInitCtx, schemaMgr, store, appConfig, &configPath, configDir, dataDir,
				priorApplicationData, recordFirstRun,
			)
		}
		if !databaseReady {
			cancelStartupInit()
			return schemaMgr, store, false, nil
		}
		if initErr := initializeRecoveredDatabase(startupInitCtx, schemaMgr, appConfig, configPath, configDir, dataDir, recordFirstRun); initErr != nil {
			var logger *logging.AppLogger
			if len(loggers) > 0 {
				logger = loggers[0]
			}
			logDatabaseSchemaInitializationFailure(logger, initErr)
			databaseReady = false
		}
		cancelStartupInit()
	}
	return schemaMgr, store, databaseReady, nil
}

func pingStartupDatabase(store *database.AppDatabase) bool {
	ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutSimpleSelect)
	defer cancel()
	return store.PingContext(ctx) == nil
}

func warnRemoteDatabaseUnavailable(store *database.AppDatabase) {
	if store.RemoteFallbackActive(context.Background()) {
		fmt.Fprintln(os.Stderr, terminal.WarningIcon()+" Remote database is unavailable; starting degraded on the local SQLite mirror")
		return
	}
	fmt.Fprintln(os.Stderr, terminal.WarningIcon()+" Remote database is unavailable and no complete local mirror exists; starting in maintenance mode")
}

func prepareStartupDatabaseVersionState(ctx context.Context, schemaMgr *database.SchemaManager, store *database.AppDatabase, appConfig *config.AppConfig, configPath *string, configDir, dataDir string, priorApplicationData, recordFirstRun bool) (*database.SchemaManager, *database.AppDatabase, bool, bool) {
	version, hasSchema, err := schemaMgr.SpecVersionState(ctx)
	if err != nil {
		logDatabaseSchemaInitializationFailure(nil, err)
		return schemaMgr, store, false, recordFirstRun
	}
	databaseStale := hasSchema && config.SpecVersionRequiresReset(version)
	configRecorded := strings.TrimSpace(appConfig.Server.SpecVersion)
	recordFirstRun = appConfig.Runtime.ResetPerformed || (!priorApplicationData && !hasSchema) || (!hasSchema && configRecorded != "" && !config.SpecVersionRequiresReset(configRecorded))
	configStale := (configRecorded != "" && config.SpecVersionRequiresReset(configRecorded)) ||
		(configRecorded == "" && (hasSchema || priorApplicationData))
	if !databaseStale && !configStale {
		return schemaMgr, store, true, recordFirstRun
	}
	recorded := configRecorded
	if databaseStale && (recorded == "" || version < recorded) {
		recorded = version
	}
	if !config.SpecResetEnabled() {
		fmt.Fprintf(os.Stderr, "[WARN] Installation spec version %s is older than required version %s; app_reset is not set\n", recorded, config.SpecVersionRequiredAt(time.Now()))
		return schemaMgr, store, true, recordFirstRun
	}
	recordFirstRun = true
	if recorded == "" {
		recorded = "missing"
	}
	fmt.Fprintf(os.Stderr, "[WARN] Resetting installation recorded spec version %s; required version is %s\n", recorded, config.SpecVersionRequiredAt(time.Now()))
	return resetStaleStartupDatabase(ctx, schemaMgr, store, appConfig, configPath, configDir, dataDir, databaseStale, configStale, recordFirstRun)
}

func resetStaleStartupDatabase(ctx context.Context, schemaMgr *database.SchemaManager, store *database.AppDatabase, appConfig *config.AppConfig, configPath *string, configDir, dataDir string, databaseStale, configStale, recordFirstRun bool) (*database.SchemaManager, *database.AppDatabase, bool, bool) {
	if databaseStale {
		err := resetDatabaseAfterClearingCache(appConfig, clearResetSearchCache, func() error {
			return schemaMgr.ResetSchema(ctx)
		})
		if err != nil {
			logDatabaseSchemaInitializationFailure(nil, err)
			return schemaMgr, store, false, recordFirstRun
		}
	}
	if !configStale {
		return schemaMgr, store, true, recordFirstRun
	}
	if err := schemaMgr.Close(); err != nil {
		logDatabaseSchemaInitializationFailure(nil, err)
		return schemaMgr, store, false, recordFirstRun
	}
	return resetStaleStartupConfiguration(schemaMgr, store, appConfig, configPath, configDir, dataDir, databaseStale, recordFirstRun)
}

func resetStaleStartupConfiguration(schemaMgr *database.SchemaManager, store *database.AppDatabase, appConfig *config.AppConfig, configPath *string, configDir, dataDir string, databaseStale, recordFirstRun bool) (*database.SchemaManager, *database.AppDatabase, bool, bool) {
	preservedDatabaseFiles, err := resetDatabaseFilesToPreserve(appConfig, configDir, dataDir, databaseStale)
	if err != nil {
		logDatabaseSchemaInitializationFailure(nil, err)
		return schemaMgr, store, false, recordFirstRun
	}
	resetPaths := &config.AppPaths{
		Config: appConfig.Runtime.ConfigDir,
		Data:   appConfig.Runtime.DataDir,
		Cache:  appConfig.Runtime.CacheDir,
		Log:    appConfig.Runtime.LogDir,
		Backup: appConfig.Runtime.BackupDir,
	}
	externalDatabasePaths, externalErr := externalDatabaseResetPaths(appConfig, configDir, dataDir)
	resetLinkedFiles, linkedErr := resetLinkedDatabaseFiles(appConfig, configDir, dataDir, databaseStale)
	if externalErr != nil {
		logDatabaseSchemaInitializationFailure(nil, externalErr)
		return schemaMgr, store, false, recordFirstRun
	}
	if linkedErr != nil {
		logDatabaseSchemaInitializationFailure(nil, linkedErr)
		return schemaMgr, store, false, recordFirstRun
	}
	resetPaths = restrictResetPathsToOwnedDirectories(resetPaths, externalDatabasePaths...)
	return applyStaleStartupConfigurationReset(schemaMgr, store, appConfig, configPath, configDir, dataDir, resetPaths, preservedDatabaseFiles, resetLinkedFiles, recordFirstRun)
}

func applyStaleStartupConfigurationReset(schemaMgr *database.SchemaManager, store *database.AppDatabase, appConfig *config.AppConfig, configPath *string, configDir, dataDir string, resetPaths *config.AppPaths, preservedDatabaseFiles, resetLinkedFiles []string, recordFirstRun bool) (*database.SchemaManager, *database.AppDatabase, bool, bool) {
	if err := config.WriteResetConnectionConfig(*configPath, appConfig); err != nil {
		logDatabaseSchemaInitializationFailure(nil, err)
		return schemaMgr, store, false, recordFirstRun
	}
	if err := config.ResetInstallationDirectoriesPreservingFiles(resetPaths, preservedDatabaseFiles, resetLinkedFiles...); err != nil {
		logDatabaseSchemaInitializationFailure(nil, err)
		return schemaMgr, store, false, recordFirstRun
	}
	resetConfig, resetPath, err := config.LoadAppConfig(configDir, dataDir, appConfig.Runtime)
	if err != nil {
		logDatabaseSchemaInitializationFailure(nil, err)
		return schemaMgr, store, false, recordFirstRun
	}
	*appConfig = *resetConfig
	*configPath = resetPath
	schemaMgr, err = openStartupSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		logDatabaseSchemaInitializationFailure(nil, err)
		return schemaMgr, store, false, recordFirstRun
	}
	return schemaMgr, schemaMgr.GetAppDatabase(), true, recordFirstRun
}

func startupHasPriorApplicationData(appConfig *config.AppConfig, configDir, dataDir string) (bool, error) {
	databaseConfig, err := configuredDatabaseConfig(appConfig, configDir, dataDir)
	if err != nil {
		return false, err
	}
	for _, path := range []string{databaseConfig.Path, databaseConfig.Cache.Path} {
		if path == "" || path == ":memory:" {
			continue
		}
		if _, err := os.Lstat(path); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("inspect prior database path %s: %w", path, err)
		}
	}
	return directoryHasStoredFiles(dataDir)
}

func restrictResetPathsToOwnedDirectories(paths *config.AppPaths, additionalExternal ...string) *config.AppPaths {
	if paths == nil {
		return nil
	}
	filtered := *paths
	checks := []struct {
		name string
		path *string
	}{
		{name: "data", path: &filtered.Data},
		{name: "cache", path: &filtered.Cache},
		{name: "log", path: &filtered.Log},
		{name: "backup", path: &filtered.Backup},
	}
	var external []string
	for _, check := range checks {
		if *check.path == "" || appOwnedResetDirectory(*check.path) {
			continue
		}
		external = append(external, check.name+"="+*check.path)
		*check.path = ""
	}
	for _, entry := range additionalExternal {
		if strings.TrimSpace(entry) != "" {
			external = append(external, entry)
		}
	}
	if len(external) > 0 {
		sort.Strings(external)
		fmt.Fprintf(os.Stderr, "[WARN] Reset leaves external configured paths untouched: %s\n", strings.Join(external, ", "))
	}
	return &filtered
}

func externalDatabaseResetPaths(appConfig *config.AppConfig, configDir, dataDir string) ([]string, error) {
	databaseConfig, err := configuredDatabaseConfig(appConfig, configDir, dataDir)
	if err != nil {
		return nil, err
	}
	var external []string
	for _, item := range []struct {
		name string
		path string
	}{{name: "database", path: databaseConfig.Path}, {name: "database_cache", path: databaseConfig.Cache.Path}} {
		if item.path == "" || item.path == ":memory:" || appOwnedResetDirectory(filepath.Dir(item.path)) {
			continue
		}
		external = append(external, item.name+"="+item.path)
	}
	return external, nil
}

func appOwnedResetDirectory(path string) bool {
	cleanPath, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return false
	}
	isRoot := pathpkg.IsPrivilegedMode()
	roots := []string{
		pathpkg.GetDefaultConfigDir(isRoot), pathpkg.GetDefaultDataDir(isRoot),
		pathpkg.GetDefaultCacheDir(isRoot), pathpkg.GetDefaultLogDir(isRoot),
		pathpkg.GetDefaultBackupDir(isRoot), filepath.Join("/config", pathpkg.ProjectName),
		filepath.Join("/data", pathpkg.ProjectName),
	}
	for _, root := range roots {
		cleanRoot, err := filepath.Abs(filepath.Clean(root))
		if err != nil {
			continue
		}
		relative, err := filepath.Rel(cleanRoot, cleanPath)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) && !filepath.IsAbs(relative) {
			return true
		}
	}
	return false
}

func directoryHasStoredFiles(dir string) (bool, error) {
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect prior data directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("prior data path %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, fmt.Errorf("read prior data directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			return true, nil
		}
		hasFiles, err := directoryHasStoredFiles(filepath.Join(dir, entry.Name()))
		if err != nil {
			return false, err
		}
		if hasFiles {
			return true, nil
		}
	}
	return false, nil
}

func resetDatabaseFilesToPreserve(appConfig *config.AppConfig, configDir, dataDir string, databaseStale bool) ([]string, error) {
	if databaseStale {
		return nil, nil
	}
	databaseConfig, err := configuredDatabaseConfig(appConfig, configDir, dataDir)
	if err != nil {
		return nil, err
	}
	var preserved []string
	for _, path := range []string{databaseConfig.Path, databaseConfig.Cache.Path} {
		if path == "" || path == ":memory:" {
			continue
		}
		preserved = append(preserved, path, path+"-wal", path+"-shm", path+"-journal")
	}
	return preserved, nil
}

func resetLinkedDatabaseFiles(appConfig *config.AppConfig, configDir, dataDir string, databaseStale bool) ([]string, error) {
	if !databaseStale {
		return nil, nil
	}
	databaseConfig, err := configuredDatabaseConfig(appConfig, configDir, dataDir)
	if err != nil {
		return nil, err
	}
	var linked []string
	for _, path := range []string{databaseConfig.Path, databaseConfig.Cache.Path} {
		if path == "" || path == ":memory:" {
			continue
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect reset database path %s: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			linked = append(linked, path)
			if resolved, resolveErr := filepath.EvalSymlinks(path); resolveErr == nil && resolved != path {
				linked = append(linked, resolved)
			}
		}
	}
	return linked, nil
}

func logDatabaseSchemaInitializationFailure(logger *logging.AppLogger, err error) {
	if err == nil {
		return
	}
	if logger != nil {
		logger.Error("database schema initialization failed; starting in maintenance mode", map[string]interface{}{"error": err.Error()})
		return
	}
	fmt.Fprintf(os.Stderr, "[ERROR] Database schema initialization failed; starting in maintenance mode: %v\n", err)
}

func initializeSearchEngineManager(appConfig *config.AppConfig) *engine.EngineManager {
	manager := engine.NewEngineManager(appConfig)
	manager.InitializeEngines()
	if len(appConfig.Search.CustomTerms) > 0 {
		engine.SetCustomTerms(appConfig.Search.CustomTerms)
	}
	return manager
}

func initializeSSLService(appConfig *config.AppConfig, paths *config.AppPaths, store *database.AppDatabase) (*ssl.SSLManager, error) {
	service := ssl.NewSSLManager(appConfig, paths.Config)
	service.SetDatabase(store)
	if err := service.Initialize(); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" SSL service initialization failed: %v\n", err)
		return nil, fmt.Errorf("initialize HTTPS listener: %w", err)
	}
	return service, nil
}

func initializeGeoIPService(appConfig *config.AppConfig, logger *logging.AppLogger) *geoip.GeoIPService {
	service := geoip.NewGeoIPService(appConfig)
	service.SetLogger(logger)
	if err := service.Initialize(); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" GeoIP service initialization failed: %v\n", err)
	}
	return service
}

func registerStartupHealthChecks(registry *health.Registry, engineMgr *engine.EngineManager, geoipSvc *geoip.GeoIPService, blocklistSvc *blocklist.BlocklistService, cveSvc *cve.CVEService) {
	engineMgr.RegisterHealthChecks(registry)
	geoipSvc.RegisterHealthChecks(registry)
	blocklistSvc.RegisterHealthChecks(registry)
	cveSvc.RegisterHealthChecks(registry)
	registry.Refresh()
}

func initializeAuditMirror(logger *logging.AppLogger, schemaMgr *database.SchemaManager, appConfig *config.AppConfig) {
	logger.SetAuditMirror(func(entry logging.AuditEntry) error {
		return schemaMgr.InsertAuditMirror(context.Background(), entry)
	})
	schemaMgr.GetAppDatabase().SetMirrorAuditLogger(func(event string, details map[string]interface{}) {
		status := "failure"
		if event == "db.recovered" {
			status = "success"
		}
		logger.Audit(event, "system", "system", "", status, details)
	})
	logger.ReportAuditChainIssue()
	for _, key := range appConfig.GeneratedSecretKeys {
		logger.Audit("config.secret_generated", "system", "system", "", "success", map[string]interface{}{"key_name": key})
	}
	engine.SetDebugLogger(logger)
}

func initializeOverlayServices(appConfig *config.AppConfig, paths *config.AppPaths, logger *logging.AppLogger) (*tor.TorService, *i2p.Service, context.Context, context.CancelFunc) {
	torSvc := tor.NewTorService(paths.Data, logger)
	torSvc.SetConfig(&appConfig.Server.Tor)
	torSvc.SetConfigDir(filepath.Join(paths.Config, "tor"))
	torSvc.SetLogDir(paths.Log)
	i2pSvc := i2p.NewService(appConfig.Server.I2P, paths.Config, paths.Data, paths.Log, logger)
	i2pCtx, cancelI2P := context.WithCancel(context.Background())
	return torSvc, i2pSvc, i2pCtx, cancelI2P
}

func initializeBlocklistService(appConfig *config.AppConfig, store *database.AppDatabase, logger *logging.AppLogger, databaseReady bool) (*blocklist.BlocklistService, *ipblock.Service, *cve.CVEService, *health.Registry, error) {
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
		return nil, nil, nil, nil, fmt.Errorf("initialize IP block service: %w", err)
	}
	cveSvc := cve.NewCVEService(appConfig)
	cveSvc.SetLogger(logger)
	if err := cveSvc.Initialize(); err != nil {
		logger.Warn("Failed to start CVE service", map[string]interface{}{"error": err.Error()})
	}
	registry := health.NewRegistry()
	return blocklistSvc, ipBlockSvc, cveSvc, registry, nil
}

type startupServices struct {
	engineMgr      *engine.EngineManager
	sslSvc         *ssl.SSLManager
	geoipSvc       *geoip.GeoIPService
	torSvc         *tor.TorService
	i2pSvc         *i2p.Service
	i2pCtx         context.Context
	cancelI2P      context.CancelFunc
	blocklistSvc   *blocklist.BlocklistService
	ipBlockSvc     *ipblock.Service
	cveSvc         *cve.CVEService
	healthRegistry *health.Registry
}

func initializeStartupServices(appConfig *config.AppConfig, paths *config.AppPaths, schemaMgr *database.SchemaManager, store *database.AppDatabase, logger *logging.AppLogger, databaseReady bool) (startupServices, error) {
	sslSvc, err := initializeSSLService(appConfig, paths, store)
	if err != nil {
		return startupServices{}, err
	}
	services := startupServices{
		engineMgr: initializeSearchEngineManager(appConfig),
		sslSvc:    sslSvc,
		geoipSvc:  initializeGeoIPService(appConfig, logger),
	}
	initializeAuditMirror(logger, schemaMgr, appConfig)
	services.torSvc, services.i2pSvc, services.i2pCtx, services.cancelI2P = initializeOverlayServices(appConfig, paths, logger)
	services.blocklistSvc, services.ipBlockSvc, services.cveSvc, services.healthRegistry, err = initializeBlocklistService(appConfig, store, logger, databaseReady)
	if err != nil {
		if err := services.i2pSvc.Close(); err != nil {
			logger.Warn("I2P shutdown failed", map[string]interface{}{"error": err.Error()})
		}
		services.cancelI2P()
		return startupServices{}, err
	}
	registerStartupHealthChecks(services.healthRegistry, services.engineMgr, services.geoipSvc, services.blocklistSvc, services.cveSvc)
	return services, nil
}

func registerStartupScheduler(appConfig *config.AppConfig, paths *config.AppPaths, appName string, logger *logging.AppLogger, store *database.AppDatabase, schemaMgr *database.SchemaManager, engineMgr *engine.EngineManager, sslSvc *ssl.SSLManager, geoipSvc *geoip.GeoIPService, blocklistSvc *blocklist.BlocklistService, cveSvc *cve.CVEService, ipBlockSvc *ipblock.Service, healthRegistry *health.Registry, torSvc *tor.TorService, i2pSvc *i2p.Service, cacheWarmServer **server.Server, httpListener, httpsListener *net.Listener, backupDirExplicit bool) (*scheduler.Scheduler, error) {
	backupManager := maintenance.NewMaintenanceManager(paths.Config, paths.Data, version.GetVersion())
	backupManager.SetBackupDirectoryExplicit(backupDirExplicit || strings.TrimSpace(appConfig.Server.Backup.Dir) != "")
	configureMaintenanceDatabaseCache(backupManager, appConfig, paths.Data)
	backupManager.SetDatabase(store)
	backupManager.SetLogger(logger)
	backupManager.CheckBackupEncryptionConfiguration(appConfig.Server.Backup.EncryptionPassword)
	if err := backupManager.SyncFallbackBackups(); err != nil {
		logger.Warn("backup fallback startup sync failed", map[string]interface{}{"error": err.Error()})
	}
	if err := sweepBackupDirectory(paths.Backup); err != nil {
		logger.Warn("backup startup sweep failed", map[string]interface{}{"error": err.Error()})
	}
	sched := scheduler.NewSchedulerWithDB(schemaMgr.GetAppDatabase())
	sched.SetLogger(logger)
	go urlvar.RefreshPublicIP()
	serviceManager := svcmgr.NewServiceManager(appName, "", paths.Config, paths.Data)
	taskDeps := schedulerStartupDeps{
		appConfig: appConfig, paths: paths, logger: logger, store: store, sched: sched,
		backupDirExplicit: backupDirExplicit || strings.TrimSpace(appConfig.Server.Backup.Dir) != "",
		backupManager:     backupManager,
		sslSvc:            sslSvc, geoipSvc: geoipSvc, blocklistSvc: blocklistSvc, cveSvc: cveSvc,
		ipBlockCleanup: func(ctx context.Context) error { return ipBlockSvc.CleanupExpired(ctx) },
		healthRegistry: healthRegistry, torSvc: torSvc, i2pSvc: i2pSvc,
		serviceManager: serviceManager, cacheWarmServer: cacheWarmServer,
		httpListener: httpListener, httpsListener: httpsListener,
	}
	if err := sched.RegisterBuiltinTasks(builtinTaskFuncs(taskDeps)); err != nil {
		logger.Error("failed to register built-in scheduler tasks", map[string]interface{}{"error": err.Error()})
		return nil, fmt.Errorf("register built-in scheduler tasks: %w", err)
	}
	engineMgr.SetTorProvider(torSvc)
	if err := sched.LoadHistoryFromDB(100); err != nil {
		logger.Warn("failed to load scheduler history", map[string]interface{}{"error": err.Error()})
	}
	return sched, nil
}

func sweepBackupDirectory(backupDir string) error {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return fmt.Errorf("read backup directory: %w", err)
	}
	var cleanupErr error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, ".vidveil-backup-") || !strings.HasSuffix(name, ".tmp") || !entry.Type().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(backupDir, name)); err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove incomplete backup %q: %w", name, err))
		}
	}
	return cleanupErr
}

func createAndWireStartupServer(ctx context.Context, appConfig *config.AppConfig, configDir, dataDir string, engineMgr *engine.EngineManager, schemaMgr *database.SchemaManager, sched *scheduler.Scheduler, logger *logging.AppLogger, databaseReady bool, sub []string, configPath string, torSvc *tor.TorService, i2pSvc *i2p.Service, healthRegistry *health.Registry, geoipSvc *geoip.GeoIPService, blocklistSvc *blocklist.BlocklistService, ipBlockSvc *ipblock.Service, sslSvc *ssl.SSLManager, updateManager *maintenance.MaintenanceManager, paths *config.AppPaths, updateAttempt string, updatePhase startupUpdatePhase) (*server.Server, error) {
	appServer, err := createStartupServer(appConfig, configDir, dataDir, engineMgr, schemaMgr, sched, logger, databaseReady)
	if err != nil {
		return nil, err
	}
	if len(sub) >= 2 && sub[0] == "--maintenance" && sub[1] == "scheduler" {
		requestExit(handleSchedulerCommand(sched, sub[2:], appConfig, configPath, logger))
	}
	wireStartupServer(appServer, logger, torSvc, i2pSvc, healthRegistry, geoipSvc, blocklistSvc, ipBlockSvc, sslSvc, updateManager)
	if err := recoverStartupUpdate(ctx, paths, updateManager, appServer, logger, updateAttempt, updatePhase); err != nil {
		return nil, err
	}
	appServer.SetSSLManager(sslSvc)
	return appServer, nil
}

func startConfiguredScheduler(sched *scheduler.Scheduler, cveSvc *cve.CVEService, blocklistSvc *blocklist.BlocklistService, healthRegistry *health.Registry, logger *logging.AppLogger) {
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
}

func initializeStartupLogging(serverConfig *config.AppConfig, runtimeConfig config.RuntimeConfig, startupPeek config.ServerStartupPeek, paths *config.AppPaths, appName string, testMode bool, pidFile string, instanceLock *startupInstanceLock) (*logging.AppLogger, string, func(), func(), error) {
	logger, err := createStartupLogger(runtimeConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Logger initialization failed: %v\n", err)
		return nil, pidFile, nil, nil, fmt.Errorf("initialize required startup logging: %w", err)
	}
	logger.Info("Server starting, version "+version.GetVersion(), nil)
	pidFile, cleanupPIDFile := setupStartupPIDFile(serverConfig, runtimeConfig, startupPeek, paths, appName, testMode, pidFile, instanceLock)
	return logger, pidFile, func() { logger.Close() }, cleanupPIDFile, nil
}

type startupPreparation struct {
	paths               *config.AppPaths
	dnsCredentialImport map[string]string
	appName             string
	updateManager       *maintenance.MaintenanceManager
	updateAttempt       string
	updateReadiness     *maintenance.UpdateReadinessWatchdog
	stopReadiness       func()
	auditFileMode       os.FileMode
	preboundListener    map[string]net.Listener
}

func readStartupDNSCredentials(configDir, configuredPath string) map[string]string {
	if strings.TrimSpace(configuredPath) == "" {
		return nil
	}
	credentials, warnPermissions, err := ssl.ReadRFC2136CredentialFile(configDir, configuredPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "WARN: DNSUPDATE_TSIG_FILE %q %s; existing DNS credentials retained\n", configuredPath, err.Error())
		return nil
	}
	if warnPermissions {
		fmt.Fprintf(os.Stderr, "WARN: DNSUPDATE_TSIG_FILE %q is readable by group or others\n", configuredPath)
	}
	return credentials
}

func startupDNSCredentialImport(configDir string, appConfig *config.AppConfig, systemMode bool, earlyImport map[string]string) map[string]string {
	if systemMode || appConfig == nil {
		return earlyImport
	}
	return readStartupDNSCredentials(configDir, appConfig.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_FILE"])
}

func applyStartupDNSCredentialImport(appConfig *config.AppConfig, imported map[string]string) []string {
	if appConfig == nil || len(imported) == 0 {
		return nil
	}
	credentials := appConfig.Server.SSL.LetsEncrypt.DNSCredentials
	if credentials == nil {
		credentials = make(map[string]string)
		appConfig.Server.SSL.LetsEncrypt.DNSCredentials = credentials
	}
	keys := make([]string, 0, len(imported))
	for _, name := range []string{"DNSUPDATE_TSIG_KEY", "DNSUPDATE_TSIG_SECRET", "DNSUPDATE_TSIG_ALGORITHM", "DNSUPDATE_NAMESERVER"} {
		value, ok := imported[name]
		if !ok || (name == "DNSUPDATE_NAMESERVER" && strings.TrimSpace(credentials[name]) != "") || credentials[name] == value {
			continue
		}
		credentials[name] = value
		keys = append(keys, "ssl.letsencrypt.dns.credentials."+name)
	}
	return keys
}

type startupUpdatePhase struct {
	paths          *config.AppPaths
	manager        *maintenance.MaintenanceManager
	attempt        string
	readiness      *maintenance.UpdateReadinessWatchdog
	stopReadiness  func()
	recovery       *maintenance.PendingUpdateResult
	applyError     error
	applyAttempted bool
}

func prepareStartupEnvironment(serverConfig *config.AppConfig, resolved resolvedStartupConfiguration, updatePhase startupUpdatePhase) (startupPreparation, error) {
	options := resolved.options
	testMode := options.runtimeConfig.TestMode
	paths, appName, err := prepareStartupPaths(options.configDir, options.dataDir, options.logDir, testMode, updatePhase.paths)
	if err != nil {
		return startupPreparation{}, err
	}
	_, auditFileMode, err := prepareStartupAudit(paths, serverConfig, resolved.peek, startedElevated)
	if err != nil {
		if updatePhase.stopReadiness != nil {
			updatePhase.stopReadiness()
		}
		return startupPreparation{}, err
	}
	var dnsCredentialImport map[string]string
	if startedElevated {
		dnsCredentialImport = readStartupDNSCredentials(paths.Config, resolved.peek.DNSKeyFile)
	}
	daemonizeStartup(testMode, options.daemon, options.runtimeConfig.DaemonSet, resolved.peek)
	prebound := prebindStartupListeners(resolved.port, resolved.address, serverConfig.Server.SSL.Enabled, options.runtimeConfig.Listener)
	dropStartupPrivileges(testMode, appName, paths)
	return startupPreparation{paths: paths, dnsCredentialImport: dnsCredentialImport, appName: appName, updateManager: updatePhase.manager, updateAttempt: updatePhase.attempt,
		updateReadiness: updatePhase.readiness,
		stopReadiness:   updatePhase.stopReadiness, auditFileMode: auditFileMode, preboundListener: prebound}, nil
}

type loadedStartupServer struct {
	appConfig  *config.AppConfig
	configPath string
	mode       string
	listeners  startupListeners
}

func loadStartupServer(configDir, dataDir string, runtimeConfig config.RuntimeConfig, address, port, baseURL, mode string, debug bool, logger **logging.AppLogger, auditFileMode os.FileMode, preboundListeners map[string]net.Listener, dnsCredentialImport map[string]string) (loadedStartupServer, error) {
	appConfig, configPath, mode, err := loadConfiguredServer(configDir, dataDir, runtimeConfig, address, port, baseURL, mode, debug)
	if err != nil {
		return loadedStartupServer{}, err
	}
	dnsCredentialImport = startupDNSCredentialImport(configDir, appConfig, startedElevated, dnsCredentialImport)
	changedDNSKeys := applyStartupDNSCredentialImport(appConfig, dnsCredentialImport)
	dnsImportPersisted := true
	if len(changedDNSKeys) > 0 {
		encryptionKeyWasUnset := appConfig.Server.Security.EncryptionKey == ""
		if err := config.SaveAppConfig(appConfig, configPath); err != nil {
			dnsImportPersisted = false
			(*logger).Error("failed to persist imported RFC 2136 DNS credentials", map[string]interface{}{"error": err.Error()})
		} else if encryptionKeyWasUnset && appConfig.Server.Security.EncryptionKey != "" {
			changedDNSKeys = append(changedDNSKeys, "security.encryption_key")
			sort.Strings(changedDNSKeys)
		}
	}
	if err := configureServerLogger(logger, appConfig, auditFileMode); err != nil {
		return loadedStartupServer{}, err
	}
	if len(changedDNSKeys) > 0 && dnsImportPersisted {
		(*logger).Audit("config.updated", "system", "system", "", "success", map[string]interface{}{"changed_keys": changedDNSKeys, "source": "startup"})
	}
	return loadedStartupServer{appConfig: appConfig, configPath: configPath, mode: mode, listeners: configureStartupListeners(appConfig, preboundListeners)}, nil
}

func run(ctx context.Context) error {
	signalpkg.ResetShutdown()
	resolved, commandHandled, instanceLock, err := resolveRunConfiguration(loadedServerConfig)
	if err != nil {
		return err
	}
	if commandHandled {
		return nil
	}
	resetPerformed, err := preflightStartupReset(ctx, resolved, instanceLock)
	if err != nil {
		releaseStartupInstanceLock(instanceLock)
		return err
	}
	resolved.options.runtimeConfig.ResetPerformed = resetPerformed
	state := &startupExecution{resolved: resolved, instanceLock: instanceLock, startTime: time.Now(), cleanups: []func(){func() { releaseStartupInstanceLock(instanceLock) }}}
	defer state.close()
	return state.execute(ctx)
}

type startupExecution struct {
	resolved           resolvedStartupConfiguration
	instanceLock       *startupInstanceLock
	startTime          time.Time
	cleanups           []func()
	options            startupRuntimeOptions
	serverConfig       *config.AppConfig
	preparation        startupPreparation
	updatePhase        startupUpdatePhase
	logger             *logging.AppLogger
	appConfig          *config.AppConfig
	configPath         string
	mode               string
	paths              *config.AppPaths
	appName            string
	updateManager      *maintenance.MaintenanceManager
	updateAttempt      string
	updateReadiness    *maintenance.UpdateReadinessWatchdog
	auditFileMode      os.FileMode
	preboundListeners  map[string]net.Listener
	httpListener       net.Listener
	httpsListener      net.Listener
	httpPort           string
	httpsPort          string
	primaryPort        string
	primaryIsHTTPS     bool
	schemaMgr          *database.SchemaManager
	store              *database.AppDatabase
	databaseReady      bool
	services           startupServices
	sched              *scheduler.Scheduler
	appServer          *server.Server
	torStartupComplete chan struct{}
	i2pStartupComplete chan struct{}
	torStartAttempted  bool
	serving            startupServingRuntime
}

func (s *startupExecution) execute(ctx context.Context) error {
	if err := s.prepareUpdateStep(ctx); err != nil {
		return err
	}
	if err := s.prepareEnvironment(); err != nil {
		return err
	}
	if err := s.loadServerAndServices(ctx); err != nil {
		return err
	}
	if err := s.buildServer(ctx); err != nil {
		return err
	}
	return s.serve(ctx)
}

func (s *startupExecution) prepareUpdateStep(ctx context.Context) error {
	options := s.resolved.options
	paths := resolveStartupAppPaths(options, s.resolved.peek)
	options.configDir, options.dataDir = paths.Config, paths.Data
	options.cacheDir, options.logDir, options.backupDir = paths.Cache, paths.Log, paths.Backup
	options.runtimeConfig.ConfigDir, options.runtimeConfig.DataDir = paths.Config, paths.Data
	options.runtimeConfig.CacheDir, options.runtimeConfig.LogDir, options.runtimeConfig.BackupDir = paths.Cache, paths.Log, paths.Backup
	s.resolved.options = options
	phase := startupUpdatePhase{}
	phase.paths = paths
	completed := false
	defer func() {
		if !completed && phase.stopReadiness != nil {
			phase.stopReadiness()
		}
	}()
	phase.manager = maintenance.NewMaintenanceManager(paths.Config, paths.Data, version.GetVersion())
	phase.manager.SetBuildEpoch(buildEpoch())
	phase.attempt = maintenance.PendingUpdateAttemptFromEnvironment()
	var err error
	phase.manager, phase.attempt, phase.readiness, phase.stopReadiness, err = startUpdateReadiness(paths, phase.attempt)
	if err != nil {
		return err
	}
	if options.runtimeConfig.TestMode {
		phase.applyAttempted = true
	}
	s.updatePhase = phase
	if phase.stopReadiness != nil {
		s.cleanups = append(s.cleanups, phase.stopReadiness)
	}
	completed = true
	return nil
}

func recoverOrApplyStartupUpdate(ctx context.Context, paths *config.AppPaths, phase *startupUpdatePhase) error {
	candidateAttempt := phase.readiness != nil
	windowsService := runtime.GOOS == "windows" && system.IsWindowsService()
	phase.applyAttempted = candidateAttempt
	if candidateAttempt || windowsService || !startupMayRecoverUpdate() {
		return nil
	}

	var err error
	phase.recovery, err = phase.manager.RecoverPendingUpdateForStartup(phase.attempt)
	if err != nil {
		return fmt.Errorf("recover pending update at startup step 7b: %w", err)
	}
	if phase.recovery != nil && phase.recovery.RolledBack {
		if err := phase.manager.RestartAfterUpdate(); err != nil {
			return fmt.Errorf("restart restored update at startup step 7b: %w", err)
		}
		return errors.New("restored update process returned without re-executing")
	}

	phase.applyAttempted = true
	staged, err := startupStagedUpdatePresent(paths.Data)
	if err != nil {
		return fmt.Errorf("inspect staged update at startup step 7b: %w", err)
	}
	if staged {
		return applyStartupStagedUpdate(ctx, phase)
	}
	return nil
}

func applyStartupStagedUpdate(ctx context.Context, phase *startupUpdatePhase) error {
	if err := phase.manager.ApplyStagedUpdateAtStartupContext(ctx); err != nil {
		pending, pendingErr := startupPendingUpdatePresent()
		if pendingErr != nil || pending {
			return errors.Join(fmt.Errorf("apply staged update at startup step 7b: %w", err), pendingErr)
		}
		phase.applyError = err
		return nil
	}

	pending, err := startupPendingUpdatePresent()
	if err != nil {
		return fmt.Errorf("inspect applied update at startup step 7b: %w", err)
	}
	if pending && (!startedElevated || runtime.GOOS == "windows") {
		if err := phase.manager.RestartAfterUpdate(); err != nil {
			return fmt.Errorf("restart applied update at startup step 7b: %w", err)
		}
		if runtime.GOOS == "windows" {
			requestExit(0)
		}
		return errors.New("updated process returned without re-executing")
	}
	requestExit(0)
	return nil
}

func resolveStartupAppPaths(options startupRuntimeOptions, peek config.ServerStartupPeek) *config.AppPaths {
	safeDirectory := func(value string) string {
		if value == "" {
			return ""
		}
		safe, err := pathpkg.SafeDirPath(value)
		if err != nil {
			return ""
		}
		return safe
	}
	paths := pathpkg.GetAppPathsWithOverrides(
		options.configDir, options.dataDir, options.cacheDir, options.logDir, options.backupDir,
		safeDirectory(peek.DataDir), safeDirectory(peek.CacheDir), safeDirectory(peek.LogDir), safeDirectory(peek.BackupDir), "",
	)
	if options.pidFile != "" {
		paths.PIDFile = options.pidFile
	}
	return paths
}

func startupPendingUpdatePresent() (bool, error) {
	executable, err := os.Executable()
	if err != nil {
		return false, fmt.Errorf("resolve current executable: %w", err)
	}
	if startedElevated {
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return false, fmt.Errorf("resolve current executable symlink: %w", err)
		}
	}
	return maintenance.PendingUpdateArtifactPresent(executable)
}

func startupStagedUpdatePresent(dataDir string) (bool, error) {
	path := filepath.Join(dataDir, "update", pathpkg.ProjectName+".new.version")
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *startupExecution) prepareEnvironment() error {
	s.serverConfig = loadedServerConfig
	s.options = s.resolved.options
	prep, err := prepareStartupEnvironment(s.serverConfig, s.resolved, s.updatePhase)
	if err != nil {
		return err
	}
	s.preparation = prep
	s.paths, s.appName = prep.paths, prep.appName
	s.updateManager, s.updateAttempt, s.updateReadiness = prep.updateManager, prep.updateAttempt, prep.updateReadiness
	s.auditFileMode, s.preboundListeners = prep.auditFileMode, prep.preboundListener
	return s.initializeLogging()
}

func (s *startupExecution) initializeLogging() error {
	logger, _, closeLogger, cleanupPIDFile, err := initializeStartupLogging(s.serverConfig, s.options.runtimeConfig, s.resolved.peek,
		s.paths, s.appName, s.options.runtimeConfig.TestMode, s.options.pidFile, s.instanceLock)
	if err != nil {
		return err
	}
	s.logger = logger
	s.cleanups = append(s.cleanups, closeLogger, cleanupPIDFile)
	return nil
}

func (s *startupExecution) loadServerAndServices(ctx context.Context) error {
	options := s.options
	loaded, err := loadStartupServer(options.configDir, options.dataDir, options.runtimeConfig, s.resolved.address,
		s.resolved.port, options.baseURL, options.mode, options.debug, &s.logger, s.auditFileMode, s.preboundListeners, s.preparation.dnsCredentialImport)
	if err != nil {
		if errors.Is(err, config.ErrPrivatePath) {
			fmt.Fprintf(os.Stderr, "vidveil: private path enforcement failed: %v\n", err)
			return ExitError{Code: 78}
		}
		return err
	}
	s.appConfig, s.configPath, s.mode = loaded.appConfig, loaded.configPath, loaded.mode
	s.httpListener, s.httpsListener = loaded.listeners.http, loaded.listeners.https
	s.httpPort, s.httpsPort = loaded.listeners.httpPort, loaded.listeners.httpsPort
	s.primaryPort, s.primaryIsHTTPS = loaded.listeners.primaryPort, loaded.listeners.primaryIsHTTPS
	s.schemaMgr, s.store, s.databaseReady, err = prepareStartupDatabase(s.appConfig, s.configPath, options.configDir, options.dataDir, s.logger)
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, func() { _ = s.schemaMgr.Close() })
	if !options.runtimeConfig.TestMode {
		if err := recoverOrApplyStartupUpdate(ctx, s.updatePhase.paths, &s.updatePhase); err != nil {
			return err
		}
	}
	s.services, err = initializeStartupServices(s.appConfig, s.paths, s.schemaMgr, s.store, s.logger, s.databaseReady)
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, s.services.cancelI2P, func() { closeStartupI2P(s.services.i2pSvc, s.logger) })
	return nil
}

func (s *startupExecution) buildServer(ctx context.Context) error {
	var cacheWarmServer *server.Server
	var err error
	s.sched, err = registerStartupScheduler(s.appConfig, s.paths, s.appName, s.logger, s.store, s.schemaMgr,
		s.services.engineMgr, s.services.sslSvc, s.services.geoipSvc, s.services.blocklistSvc, s.services.cveSvc,
		s.services.ipBlockSvc, s.services.healthRegistry, s.services.torSvc, s.services.i2pSvc,
		&cacheWarmServer, &s.httpListener, &s.httpsListener,
		s.options.runtimeConfig.BackupDir != "")
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, func() { _ = s.services.torSvc.Stop() })
	s.appServer, err = createAndWireStartupServer(ctx, s.appConfig, s.options.configDir, s.options.dataDir,
		s.services.engineMgr, s.schemaMgr, s.sched, s.logger, s.databaseReady, s.options.sub, s.configPath,
		s.services.torSvc, s.services.i2pSvc, s.services.healthRegistry, s.services.geoipSvc, s.services.blocklistSvc,
		s.services.ipBlockSvc, s.services.sslSvc, s.updateManager, s.paths, s.updateAttempt, s.updatePhase)
	if err != nil {
		return err
	}
	cacheWarmServer = s.appServer
	startConfiguredScheduler(s.sched, s.services.cveSvc, s.services.blocklistSvc, s.services.healthRegistry, s.logger)
	s.cleanups = append(s.cleanups, func() { s.sched.Stop() })
	return s.startConfigWatcher(cacheWarmServer)
}

func (s *startupExecution) startConfigWatcher(cacheWarmServer *server.Server) error {
	config.SetCurrent(s.appConfig)
	serveProxy := func(listener net.Listener) { serveTorProxy(cacheWarmServer, s.logger, listener) }
	s.torStartupComplete = make(chan struct{})
	s.i2pStartupComplete = make(chan struct{})
	reloadState := newConfigReloadState(s.appConfig, s.appServer, s.logger, s.sched,
		s.services.ipBlockSvc, s.services.blocklistSvc, s.services.healthRegistry, s.services.torSvc,
		s.services.i2pSvc, serveProxy, s.torStartupComplete, s.i2pStartupComplete, &s.torStartAttempted)
	configWatcher := startLiveConfigWatcher(s.configPath, reloadState)
	s.cleanups = append(s.cleanups, configWatcher.Stop)
	return nil
}

func (s *startupExecution) serve(ctx context.Context) error {
	var err error
	s.serving, err = startStartupServing(startupServingOptions{
		ctx: ctx, appConfig: s.appConfig, paths: s.paths, appName: s.appName, testMode: s.options.runtimeConfig.TestMode,
		logger: s.logger, appServer: s.appServer, torSvc: s.services.torSvc, i2pSvc: s.services.i2pSvc,
		i2pCtx: s.services.i2pCtx, cancelI2P: s.services.cancelI2P, updateReadiness: s.updateReadiness,
		language: s.options.language, httpListener: s.httpListener, httpsListener: s.httpsListener,
		httpPort: s.httpPort, httpsPort: s.httpsPort,
		torStartupComplete: s.torStartupComplete, i2pStartupComplete: s.i2pStartupComplete,
		torStartAttempted: &s.torStartAttempted,
	})
	if err != nil {
		return err
	}
	shutdownSignal, cancelSignalWait := registerStartupSignals(ctx, s.logger, s.appConfig, s.startTime, s.serving.signalReady)
	s.cleanups = append(s.cleanups, cancelSignalWait)
	startDatabaseHealthMonitor(s.options.runtimeConfig.TestMode, ctx, s.appConfig, s.configPath, s.options.configDir,
		s.options.dataDir, s.paths, s.store, s.schemaMgr, s.services.ipBlockSvc, s.appServer, s.logger, s.databaseReady)
	return waitForServerShutdown(shutdownSignal, s.serving.serverErrors, s.appServer, s.services.cancelI2P)
}

func (s *startupExecution) close() {
	for index := len(s.cleanups) - 1; index >= 0; index-- {
		s.cleanups[index]()
	}
}

func closeStartupI2P(service *i2p.Service, logger *logging.AppLogger) {
	if err := service.Close(); err != nil {
		logger.Warn("I2P shutdown failed", map[string]interface{}{"error": err.Error()})
	}
}

func printHelp() {
	// Per AI.md PART 8: Exact --help output format with " - " separator
	binaryName := filepath.Base(os.Args[0])
	fmt.Printf(`%s %s - Privacy-respecting adult video meta search engine

Usage:
  %s [flags]

%s

Run '%s <flag> --help' for detailed help on any command flag.
`, binaryName, version.GetVersion(), binaryName, serverCompletionHelpText(), binaryName)
	fmt.Print("\nExit Codes (0 success, 1 error, 2 usage; the codes above 2 this binary can return):\n" +
		"65  invalid input data              66  input not found\n" +
		"69  service unavailable             74  I/O error\n" +
		"75  temporary failure, retry        77  permission denied\n" +
		"78  configuration cannot be used\n")
}

func serverCompletionHelpText() string {
	var help strings.Builder
	group := func(title string, optionNames ...string) {
		fmt.Fprintf(&help, "%s:\n", title)
		for _, name := range optionNames {
			for _, option := range serverCompletionOptions {
				if option.name != name || option.usage == "" {
					continue
				}
				usage := option.usage
				if option.name == "--shell" {
					usage += " {" + strings.Join(option.values, "|") + "} [SHELL]"
				} else if option.name != "--update" && len(option.values) > 0 {
					usage += " {" + strings.Join(option.values, "|") + "}"
				}
				fmt.Fprintf(&help, "%-38s - %s\n", usage, option.description)
			}
		}
		help.WriteByte('\n')
	}
	group("Information", "-h", "-v", "--status")
	group("Shell Integration", "--shell")
	group("Server Configuration", "--mode", "--config", "--data", "--cache", "--log", "--backup", "--pid", "--address", "--port", "--baseurl", "--daemon", "--debug", "--color", "--lang")
	group("Service Management", "--service", "--maintenance", "--update")
	fmt.Fprint(&help, "Tor Hidden Service:\n")
	for _, command := range serverCompletionCommands {
		fmt.Fprintf(&help, "%-38s - %s\n", command.usage, command.description)
	}
	return help.String()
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
	statusPort := effectiveStatusPort(statusConfig.Server.Port)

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

	healthFailure := printServerHealthStatus(statusPort, health)
	printTorHealthStatus(health)
	printI2PHealthStatus(health, appPaths.Data)
	displayPersistedUpdateStatus(statusConfig, appPaths.Config, appPaths.Data)
	if healthFailure != "" {
		return reportStatusError(healthFailure)
	}
	return 0
}

func effectiveStatusPort(configPort string) string {
	if envPort := os.Getenv("PORT"); envPort != "" {
		return envPort
	}
	return configPort
}

func printServerHealthStatus(statusPort string, health *healthzResponse) string {
	fmt.Println("Server Status: Running")
	fmt.Printf("  Port: %s\n", statusPort)
	fmt.Printf("  Mode: %s\n", health.Mode)
	fmt.Printf("  Uptime: %s\n", health.Uptime)
	rawStatus := strings.TrimSpace(health.Status)
	status := strings.ToLower(rawStatus)
	if status == "" {
		status = "unknown"
	}
	fmt.Printf("  Health: %s\n\n", status)
	if strings.EqualFold(rawStatus, "healthy") {
		return ""
	}
	if rawStatus == "" {
		rawStatus = "unknown"
	}
	return fmt.Sprintf("server health is %s", rawStatus)
}

func printTorHealthStatus(health *healthzResponse) {
	torStatus := health.Features.Tor
	switch {
	case torStatus.Running:
		fmt.Println("Tor Hidden Service: Connected")
		fmt.Printf("  Address: %s\n", torStatus.Hostname)
	case torStatus.Status == "starting":
		fmt.Println("Tor Hidden Service: Starting")
	default:
		fmt.Println("Tor Hidden Service: Disabled")
	}
}

func printI2PHealthStatus(health *healthzResponse, dataDir string) {
	i2pStatus := health.Features.I2P
	state := i2pStatus.State
	if state == "" {
		state = inferredI2PStatus(i2pStatus.Enabled, i2pStatus.Running, i2pStatus.Provider)
	}
	if state != "running" {
		if state == "disabled" || state == "no_provider" || state == "starting" || state == "building" || state == "error" {
			fmt.Printf("\nI2P Eepsite: %s\n", state)
			return
		}
		fmt.Println("\nI2P Eepsite: error")
		return
	}
	if i2pStatus.Provider == "" || i2pStatus.Provider == "none" {
		fmt.Println("\nI2P Eepsite: error")
		return
	}
	fmt.Printf("\nI2P Eepsite: running (%s)\n", i2pStatus.Provider)
	address := i2pStatus.Hostname
	if address == "" {
		address = readI2PHostname(dataDir)
	}
	if address != "" {
		fmt.Printf("  Address: %s\n", address)
	}
}

func inferredI2PStatus(enabled, running bool, provider string) string {
	switch {
	case !enabled:
		return "disabled"
	case running:
		return "running"
	case provider == "none":
		return "no_provider"
	default:
		return "error"
	}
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
		requestExit(2)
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

type serverCompletionOption struct {
	name, usage, description string
	values                   []string
	value, path, directory   bool
}

type serverCompletionCommand struct {
	name, usage, description string
}

var serverCompletionOptions = []serverCompletionOption{
	{name: "-h", usage: "-h, --help", description: "Show help"},
	{name: "--help", usage: "--help", description: "Show help"},
	{name: "-v", usage: "-v, --version", description: "Show version"},
	{name: "--version", usage: "--version", description: "Show version"},
	{name: "--status", usage: "--status", description: "Show server status and health"},
	{name: "--shell", usage: "--shell", description: "Shell integration command", value: true, values: []string{"completions", "init"}},
	{name: "--mode", usage: "--mode", description: "Application mode", value: true, values: []string{"production", "development", "debug"}},
	{name: "--config", usage: "--config DIR", description: "Config directory", value: true, path: true, directory: true},
	{name: "--data", usage: "--data DIR", description: "Data directory", value: true, path: true, directory: true},
	{name: "--cache", usage: "--cache DIR", description: "Cache directory", value: true, path: true, directory: true},
	{name: "--log", usage: "--log DIR", description: "Log directory", value: true, path: true, directory: true},
	{name: "--backup", usage: "--backup DIR", description: "Backup directory", value: true, path: true, directory: true},
	{name: "--pid", usage: "--pid FILE", description: "PID file path", value: true, path: true},
	{name: "--address", usage: "--address ADDR", description: "Listen address", value: true},
	{name: "--port", usage: "--port PORT", description: "Listen port", value: true},
	{name: "--baseurl", usage: "--baseurl PATH", description: "URL path prefix", value: true},
	{name: "--daemon", usage: "--daemon[=BOOL]", description: "Run as daemon"},
	{name: "--debug", usage: "--debug[=BOOL]", description: "Enable debug mode"},
	{name: "--color", usage: "--color <auto|on|off>", description: "Color output", value: true, values: []string{"auto", "on", "off"}},
	{name: "--lang", usage: "--lang CODE", description: "Output language", value: true},
	{name: "--service", usage: "--service", description: "Service management", value: true, values: []string{"start", "stop", "restart", "reload", "--install", "--uninstall", "--disable", "--help"}},
	{name: "--maintenance", usage: "--maintenance", description: "Maintenance operations", value: true, values: []string{"backup", "restore", "update", "mode", "setup", "pgp", "security", "secret", "token", "data", "compliance", "scheduler", "config", "email", "tor", "--help"}},
	{name: "--update", usage: "--update [CMD]", description: "Check or perform updates", value: true, values: []string{"check", "yes", "branch", "help"}},
}

var serverCompletionCommands = []serverCompletionCommand{{name: "tor", usage: "tor CMD", description: "Tor management (run tor help for details)"}}
var serverTorCompletionCommands = []string{"status", "validate", "restart", "regenerate", "vanity", "import-keys", "help"}

func printServerCompletionCandidates(words []string) {
	current := ""
	if len(words) > 0 {
		current = words[len(words)-1]
		words = words[:len(words)-1]
	}
	definitions := make(map[string]serverCompletionOption, len(serverCompletionOptions))
	for _, option := range serverCompletionOptions {
		definitions[option.name] = option
	}
	used, pending, command, shellAction := parseServerCompletionWords(words, definitions)
	candidates := serverCompletionCandidates(definitions, used, pending, command, shellAction)
	sort.Strings(candidates)
	for _, candidate := range candidates {
		if candidate == "__complete_file__" || candidate == "__complete_dir__" || strings.HasPrefix(candidate, current) {
			fmt.Println(candidate)
		}
	}
}

func parseServerCompletionWords(words []string, definitions map[string]serverCompletionOption) (map[string]bool, string, string, string) {
	used := make(map[string]bool)
	pending := ""
	command := ""
	shellAction := ""
	for index := 0; index < len(words); index++ {
		word := words[index]
		if pending != "" {
			if pending == "--shell" {
				shellAction = word
			}
			pending = ""
			continue
		}
		if strings.HasPrefix(word, "-") && strings.Contains(word, "=") {
			word = strings.SplitN(word, "=", 2)[0]
		}
		switch word {
		case "-h":
			word = "--help"
		case "-v":
			word = "--version"
		}
		if option, ok := definitions[word]; ok && option.value {
			used[word] = true
			pending = word
			if index+1 < len(words) {
				if word == "--shell" {
					shellAction = words[index+1]
				}
				index++
				pending = ""
			}
			continue
		}
		if strings.HasPrefix(word, "-") {
			used[word] = true
			continue
		}
		if command == "" {
			command = word
		}
	}
	return used, pending, command, shellAction
}

func serverCompletionCandidates(definitions map[string]serverCompletionOption, used map[string]bool, pending, command, shellAction string) []string {
	candidates := make([]string, 0)
	if pending != "" {
		candidates = append(candidates, definitions[pending].values...)
		if definitions[pending].path {
			if definitions[pending].directory {
				candidates = append(candidates, "__complete_dir__")
			} else {
				candidates = append(candidates, "__complete_file__")
			}
		}
	} else if shellAction != "" {
		candidates = serverCompletionShells(shellAction)
	} else {
		if command == "" {
			for _, commandDefinition := range serverCompletionCommands {
				candidates = append(candidates, commandDefinition.name)
			}
		}
		if command == "tor" {
			candidates = append(candidates, serverTorCompletionCommands...)
		}
		for _, option := range serverCompletionOptions {
			canonical := option.name
			switch option.name {
			case "-h":
				canonical = "--help"
			case "-v":
				canonical = "--version"
			}
			if !used[canonical] && option.usage != "" {
				candidates = append(candidates, option.name)
			}
		}
	}
	return candidates
}

func serverCompletionShells(action string) []string {
	shells := []string{"bash", "zsh", "fish", "powershell", "pwsh"}
	if action == "init" {
		shells = append(shells, "sh", "dash", "ksh")
	}
	return shells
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
		requestExit(2)
	}
}

func printBashCompletions(binaryName string) {
	fmt.Printf(`_%s_completions() {
    local cur="${COMP_WORDS[COMP_CWORD]}" item
    local -a words=("${COMP_WORDS[@]:1:COMP_CWORD}") candidates=()
    COMPREPLY=()
    while IFS= read -r item; do candidates+=("$item"); done < <("${COMP_WORDS[0]}" --shell complete "${words[@]}")
    if [[ " ${candidates[*]} " == *" __complete_dir__ "* ]]; then
        COMPREPLY=( $(compgen -d -- "$cur") )
        return 0
    fi
    if [[ " ${candidates[*]} " == *" __complete_file__ "* ]]; then
        COMPREPLY=( $(compgen -f -- "$cur") )
        return 0
    fi
    COMPREPLY=( $(compgen -W "${candidates[*]}" -- "$cur") )
}
complete -F _%s_completions %s
`, binaryName, binaryName, binaryName)
}
func printZshCompletions(binaryName string) {
	fmt.Printf(`#compdef %s
_%s() {
    local -a candidates
    candidates=("${(@f)$($words[1] --shell complete "${words[@]:1:$((CURRENT - 1))}")}")
    if (( ${candidates[(Ie)__complete_dir__]} )); then
        _files -/
        return
    fi
    if (( ${candidates[(Ie)__complete_file__]} )); then
        _files
        return
    fi
    _describe 'completion' candidates
}
compdef _%s %s
`, binaryName, binaryName, binaryName, binaryName)
}
func printFishCompletions(binaryName string) {
	fmt.Printf(`complete -c %s -f -a '(__%s_complete)'
function __%s_complete
    set -l tokens (commandline -opc)
    set -e tokens[1]
    set -l suggestions (command %s --shell complete $tokens)
    if contains __complete_dir__ $suggestions
        __fish_complete_directories
    else if contains __complete_file__ $suggestions
        __fish_complete_path
    else
        printf '%s\n' $suggestions
    end
end
`, binaryName, binaryName, binaryName, binaryName, "%s")
}
func printPowerShellCompletions(binaryName string) {
	fmt.Printf(`Register-ArgumentCompleter -Native -CommandName %s -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $tokens = @($commandAst.CommandElements | Where-Object { $_.Extent.StartOffset -lt $cursorPosition } | Select-Object -Skip 1 | ForEach-Object { $_.Extent.Text })
    $commandName = $commandAst.GetCommandName()
    $candidates = @(& $commandName --shell complete @tokens)
    if ($candidates -contains '__complete_dir__' -or $candidates -contains '__complete_file__') {
        $directory = Split-Path -Parent $wordToComplete
        $prefix = Split-Path -Leaf $wordToComplete
        if ($directory -eq '') { $directory = '.' }
        Get-ChildItem -Force -LiteralPath $directory -Name | Where-Object { $_ -like "$prefix*" -and ($candidates -contains '__complete_file__' -or $_.PSIsContainer) } | ForEach-Object { [System.Management.Automation.CompletionResult]::new($_, $_, 'ProviderItem', $_) }
        return
    }
    $candidates | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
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
				exitAfterServiceEscalationError(err)
			}
		}
	}

	dispatchServiceCommand(cmd, locale, svc, filepath.Base(os.Args[0]))
}

func dispatchServiceCommand(cmd, locale string, svc *svcmgr.ServiceManager, binaryName string) {
	switch cmd {
	case "start", "stop", "restart", "reload":
		handleServiceLifecycle(cmd, locale, svc)
	case "--install":
		installService(locale, svc)
	case "--uninstall":
		uninstallService(locale, svc)
	case "--disable":
		disableService(locale, svc)
	case "--help":
		printServiceHelp(locale, svc, binaryName)
	default:
		fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.unknown_command", "{command}", cmd))
		fmt.Fprintln(os.Stderr, serviceText(locale, "cli.service.help_hint", "{binary}", binaryName))
		requestExit(2)
	}
}

func handleServiceLifecycle(cmd, locale string, svc *svcmgr.ServiceManager) {
	labels := map[string]string{"start": "starting", "stop": "stopping", "restart": "restarting"}
	results := map[string]string{"start": "started", "stop": "stopped", "restart": "restarted"}
	if label, ok := labels[cmd]; ok {
		fmt.Println(serviceText(locale, "cli.service."+label))
		var err error
		switch cmd {
		case "start":
			err = svc.Start()
		case "stop":
			err = svc.Stop()
		case "restart":
			err = svc.Restart()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service."+cmd+"_error", "{error}", err.Error()))
			requestExit(1)
		}
		fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service."+results[cmd]))
		return
	}
	if cmd == "reload" {
		result, err := svc.ReloadWithResult()
		if err != nil {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.reload_error", "{error}", err.Error()))
			requestExit(1)
		}
		fmt.Println(terminal.StatusIcon(true) + serviceText(locale, result))
		return
	}
}

func installService(locale string, svc *svcmgr.ServiceManager) {
	if err := system.HandleEscalation(serviceText(locale, "cli.service.installing"), locale); err != nil {
		fmt.Fprintf(os.Stderr, "Using the current user's service scope: %v\n", err)
	}
	fmt.Println(serviceText(locale, "cli.service.installing"))
	if err := svc.Install(); err != nil {
		fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.install_error", "{error}", err.Error()))
		requestExit(1)
	}
}

func uninstallService(locale string, svc *svcmgr.ServiceManager) {
	if !confirmServiceUninstall(locale) {
		return
	}
	if !system.IsElevated() && svc.SystemServiceInstalled() {
		if err := system.HandleEscalation(serviceText(locale, "cli.service.managing_system"), locale); err != nil {
			exitAfterServiceEscalationError(err)
		}
	}
	fmt.Println(serviceText(locale, "cli.service.uninstalling"))
	if err := svc.UninstallConfirmed(); err != nil {
		fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.uninstall_error", "{error}", err.Error()))
		requestExit(1)
	}
	fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service.uninstalled"))
}

func confirmServiceUninstall(locale string) bool {
	fmt.Println(terminal.WarningIcon() + serviceText(locale, "cli.service.uninstall_warning"))
	for _, key := range []string{"uninstall_stop", "uninstall_remove_config", "uninstall_delete_data", "uninstall_remove_user"} {
		fmt.Println("   • " + serviceText(locale, "cli.service."+key))
	}
	fmt.Println()
	fmt.Print(serviceText(locale, "cli.service.uninstall_prompt"))
	var response string
	if _, err := fmt.Scanln(&response); err != nil {
		fmt.Fprintf(os.Stderr, "Unable to read confirmation: %v\n", err)
		requestExit(1)
	}
	if strings.EqualFold(strings.TrimSpace(response), "y") || strings.EqualFold(strings.TrimSpace(response), "yes") {
		return true
	}
	fmt.Println(serviceText(locale, "cli.service.cancelled"))
	requestExit(0)
	return false
}

func disableService(locale string, svc *svcmgr.ServiceManager) {
	fmt.Println(serviceText(locale, "cli.service.disabling"))
	if err := svc.Disable(); err != nil {
		fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+serviceText(locale, "cli.service.disable_error", "{error}", err.Error()))
		requestExit(1)
	}
	fmt.Println(terminal.StatusIcon(true) + serviceText(locale, "cli.service.disabled"))
}

func printServiceHelp(locale string, svc *svcmgr.ServiceManager, binaryName string) {
	printServiceHelpCommands(locale, binaryName)
	printServiceHelpStatus(locale, svc)
	printServiceHelpManagers(locale)
	printServiceHelpExitCodes()
}

func exitAfterServiceEscalationError(err error) {
	fmt.Fprintln(os.Stderr, err)
	if system.IsEscalationDenied(err) {
		requestExit(77)
	}
	requestExit(1)
}

func printServiceHelpExitCodes() {
	fmt.Print("\nExit Codes (codes above 2 this command can return):\n77  permission denied or authentication failed\n")
}

func printServiceHelpCommands(locale, binaryName string) {
	fmt.Println(serviceText(locale, "cli.service.help_title"))
	for _, item := range []struct{ key, command string }{
		{"cli.service.help_start", "start"}, {"cli.service.help_stop", "stop"},
		{"cli.service.help_restart", "restart"}, {"cli.service.help_reload", "reload"},
		{"cli.service.help_install", "--install"},
		{"cli.service.help_uninstall", "--uninstall"}, {"cli.service.help_disable", "--disable"},
	} {
		fmt.Println(serviceText(locale, item.key, "{binary}", binaryName, "{command}", item.command))
	}
}

func printServiceHelpStatus(locale string, svc *svcmgr.ServiceManager) {
	fmt.Println()
	status, err := svc.GetServiceStatusDetails()
	if err != nil {
		status.State, status.Autostart = "unknown", "unknown"
	}
	installedText := "cli.service.value_not_installed"
	if status.Installed {
		installedText = "cli.service.value_installed"
	}
	stateText := map[string]string{"running": "cli.service.value_running", "stopped": "cli.service.value_stopped"}[status.State]
	if stateText == "" {
		stateText = "cli.service.value_unknown"
	}
	autostartText := map[string]string{"enabled": "cli.service.value_enabled", "disabled": "cli.service.value_disabled"}[status.Autostart]
	if autostartText == "" {
		autostartText = "cli.service.value_unknown"
	}
	pid := status.PID
	if pid == "" {
		pid = serviceText(locale, "cli.service.value_unknown")
	}
	fmt.Println(serviceText(locale, "cli.service.help_current_status", "{installed}", serviceText(locale, installedText),
		"{state}", serviceText(locale, stateText), "{autostart}", serviceText(locale, autostartText), "{pid}", pid))
}

func printServiceHelpManagers(locale string) {
	fmt.Println()
	fmt.Println(serviceText(locale, "cli.service.help_managers"))
	for _, key := range []string{"cli.service.manager_systemd", "cli.service.manager_openrc", "cli.service.manager_sysvinit",
		"cli.service.manager_runit", "cli.service.manager_launchd", "cli.service.manager_windows", "cli.service.manager_bsd"} {
		fmt.Println("  - " + serviceText(locale, key))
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
	return protocol + "://" + net.JoinHostPort(host, strconv.Itoa(address.Port)) + "/server/healthz", nil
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
	maint := newCLIUpdateManager()
	switch cmd {
	case "check":
		handleUpdateCheck(maint)
	case "yes", "":
		handleUpdateInstall(maint)
	case "branch":
		setCLIUpdateBranch(maint, arg)
	case "--help", "help", "-h":
		printUpdateHelp(binaryName)
	default:
		unknownUpdateCommand(cmd, binaryName)
	}
}

func newCLIUpdateManager() *maintenance.MaintenanceManager {
	configDir, dataDir := "", ""
	if loadedServerConfig != nil {
		configDir, dataDir = loadedServerConfig.Runtime.ConfigDir, loadedServerConfig.Runtime.DataDir
	}
	manager := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion())
	manager.SetBuildEpoch(buildEpoch())
	return manager
}

func handleUpdateCheck(manager *maintenance.MaintenanceManager) {
	fmt.Println("Checking for updates...")
	fmt.Printf("Current version: %s\n", version.GetVersion())
	info, err := manager.CheckUpdate()
	if err != nil {
		if strings.Contains(err.Error(), "404") {
			fmt.Println(terminal.StatusIcon(true) + " Already up to date (no newer release found)")
			requestExit(0)
		}
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update check failed: %v\n", err)
		requestExit(1)
	}
	configDir, dataDir := cliUpdateDirectories()
	if err := persistManualUpdateCheck(configDir, dataDir, manager, info); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update check failed: %v\n", err)
		requestExit(1)
	}
	printUpdateCheckResult(info)
	requestExit(0)
}

func cliUpdateDirectories() (string, string) {
	if loadedServerConfig == nil {
		return "", ""
	}
	return loadedServerConfig.Runtime.ConfigDir, loadedServerConfig.Runtime.DataDir
}

func printUpdateCheckResult(info *maintenance.UpdateInfo) {
	fmt.Printf("Latest version:  %s\n", info.LatestVersion)
	if !info.UpdateAvailable {
		fmt.Println(terminal.StatusIcon(true) + " Already up to date")
		return
	}
	fmt.Println("\n" + terminal.PackageIcon() + " Update available!")
	fmt.Printf("   Release: %s\n", info.ReleaseURL)
	fmt.Println("\n   Run 'vidveil --update' to download and install")
}

func handleUpdateInstall(manager *maintenance.MaintenanceManager) {
	if runtime.GOOS == "windows" && loadedServerConfig != nil {
		logger := initializeUpdateAuditLogger()
		defer logger.Close()
		manager.SetLogger(logger)
	}
	fmt.Println("Checking for updates...")
	fmt.Printf("Current version: %s\n", version.GetVersion())
	info, err := manager.CheckUpdate()
	if err != nil {
		if strings.Contains(err.Error(), "404") {
			fmt.Println(terminal.StatusIcon(true) + " Already up to date")
			requestExit(0)
		}
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update check failed: %v\n", err)
		requestExit(1)
	}
	applyAvailableUpdate(manager, info)
	requestExit(0)
}

func initializeUpdateAuditLogger() *logging.AppLogger {
	auditConfig := config.DefaultAppConfig()
	auditConfig.Runtime = loadedServerConfig.Runtime
	auditConfig.Server.Logs.Audit = loadedServerConfig.Server.Logs.Audit
	auditConfig.Server.Logs.Audit.Enabled = true
	if auditConfig.Server.Logs.Audit.Filename == "" {
		auditConfig.Server.Logs.Audit.Filename = "audit.log"
	}
	logger, err := logging.NewAppLogger(auditConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update audit log initialization failed: %v\n", err)
		requestExit(1)
	}
	return logger
}

func applyAvailableUpdate(manager *maintenance.MaintenanceManager, info *maintenance.UpdateInfo) {
	fmt.Printf("Latest version:  %s\n", info.LatestVersion)
	if !info.UpdateAvailable {
		fmt.Println(terminal.StatusIcon(true) + " Already up to date")
		return
	}
	fmt.Println("\n" + terminal.PackageIcon() + " Update available!")
	fmt.Printf("   Release: %s\n", info.ReleaseURL)
	if info.DownloadURL == "" {
		return
	}
	fmt.Println("\nStaging and verifying update...")
	if err := manager.StageUpdateContext(context.Background(), info.LatestVersion, info.DownloadURL); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update failed: %v\n", err)
		requestExit(1)
	}
	fmt.Println("Applying verified update...")
	if err := manager.ApplyStagedUpdateContext(context.Background()); err != nil {
		cleanupErr := manager.FailStagedUpdate(err)
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Update failed: %v\n", errors.Join(err, cleanupErr))
		requestExit(1)
	}
	if runtime.GOOS == "windows" && !system.IsRunningElevated() {
		fmt.Println("Update installed. Start the server again to complete readiness checks.")
	}
}

func setCLIUpdateBranch(manager *maintenance.MaintenanceManager, value string) {
	branch, valid := config.NormalizeUpdateChannel(value)
	if value == "" || !valid {
		fmt.Fprintf(os.Stderr, "Error: invalid update branch %q; valid branches are stable, beta, devel (aliases: daily, rolling, dev, development)\n", value)
		requestExit(2)
	}
	if err := manager.SetUpdateBranch(branch); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to set branch: %v\n", err)
		requestExit(1)
	}
	fmt.Printf(terminal.StatusIcon(true)+" Update branch set to: %s\n", branch)
	requestExit(0)
}

func printUpdateHelp(binaryName string) {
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
}

func unknownUpdateCommand(cmd, binaryName string) {
	fmt.Fprintf(os.Stderr, "Error: unknown update command %q\nUsage: %s --update [check|yes|branch <stable|beta|devel>|--help]\nRun '%s --update --help' for detailed help.\n", cmd, binaryName, binaryName)
	requestExit(2)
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
	if handled, err := inspectSetupConfiguration(paths.Config, serverPath); err != nil || handled {
		return err
	}
	if err := inspectSetupDatabase(paths.Data); err != nil {
		return err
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

func inspectSetupConfiguration(configDir, serverPath string) (bool, error) {
	for _, path := range []struct{ name, label string }{{serverPath, "server configuration"}} {
		if _, err := os.Lstat(path.name); err == nil {
			if !system.IsRunningAsRoot() {
				return true, setupCompleteError{}
			}
			fmt.Println(configurationRecoveryAdvice(path.name))
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("inspect %s: %w", path.label, err)
		}
	}
	return false, nil
}

func inspectSetupDatabase(dataDir string) error {
	databasePath := config.SQLiteDatabasePath("", dataDir)
	if _, err := os.Stat(databasePath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect database: %w", err)
	}
	readOnly, err := database.OpenReadOnlySQLite(databasePath)
	if err != nil {
		return fmt.Errorf("check existing database without modifying it: %w", err)
	}
	empty, checkErr := setupDatabaseIsEmpty(readOnly)
	_ = readOnly.Close()
	if checkErr != nil {
		return fmt.Errorf("check existing database without modifying it: %w", checkErr)
	}
	if !empty && !system.IsRunningAsRoot() {
		return setupCompleteError{}
	}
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
	return fmt.Sprintf("Configuration at %s has valid YAML structure. If startup still fails, inspect server.mode, server.address, server.port, db.*, TLS paths, and the service logs. Check secrets.yml permissions separately. Recovery is read-only; credentials, database, tokens, and runtime data were not changed.", path)
}

func handleMaintenanceCommand(cmd, arg, configDir, dataDir string) {
	binaryName := filepath.Base(os.Args[0])
	maint := maintenance.NewMaintenanceManager(configDir, dataDir, version.GetVersion())
	if loadedServerConfig != nil {
		maint.SetDiskThreshold(loadedServerConfig.Server.Maintenance.Cleanup.DiskThreshold)
	}

	switch cmd {
	case "backup":
		handleMaintenanceBackup(arg, configDir, dataDir, maint)

	case "restore":
		handleMaintenanceRestore(arg, configDir, dataDir, maint)

	case "mode":
		handleMaintenanceMode(arg, configDir, dataDir, binaryName)

	case "setup":
		handleMaintenanceSetupCommand(arg, configDir, dataDir, binaryName)

	case "compliance":
		handleMaintenanceCompliance(arg, configDir, dataDir, binaryName)

	case "pgp":
		// Per AI.md PART 12 "GPG Keypair Management": keypair actions run through
		// the --maintenance dispatcher, authorized like other sensitive operations.
		handlePGPMaintenance(arg, configDir, dataDir)

	case "secret":
		handleMaintenanceAction(cmd, arg, configDir, dataDir)

	case "token":
		handleMaintenanceAction(cmd, arg, configDir, dataDir)

	case "data":
		handleMaintenanceAction(cmd, arg, configDir, dataDir)

	case "security":
		handleMaintenanceAction(cmd, arg, configDir, dataDir)

	case "email":
		handleMaintenanceAction(cmd, arg, configDir, dataDir)

	case "--help", "help", "-h":
		printMaintenanceHelp(binaryName)

	default:
		unknownMaintenanceCommand(cmd, binaryName)
	}
}

func handleMaintenanceAction(command, arg, configDir, dataDir string) {
	var err error
	switch command {
	case "secret":
		err = handleMaintenanceSecret(arg, configDir, dataDir)
	case "token":
		err = handleMaintenanceToken(arg, configDir, dataDir)
	case "data":
		err = handleMaintenanceData(arg, configDir, dataDir)
	case "security":
		err = handleMaintenanceSecurity(arg, configDir, dataDir)
	case "email":
		err = handleMaintenanceEmail(arg, configDir, dataDir)
	}
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" "+err.Error())
	switch command {
	case "security":
		requestExit(maintenanceActionExitCode(command, err))
	case "email":
		requestExit(maintenanceActionExitCode(command, err))
	default:
		requestExit(maintenanceFailureExitCode(err))
	}
}

func maintenanceActionExitCode(command string, err error) int {
	if errors.Is(err, errMaintenanceAuthorization) {
		return 77
	}
	if command == "security" {
		return securityExitCode(err)
	}
	if command == "email" {
		return emailExitCode(err)
	}
	return 1
}

func maintenanceFailureExitCode(err error) int {
	if errors.Is(err, errMaintenanceAuthorization) {
		return 77
	}
	return 1
}

func handleMaintenanceMode(arg, configDir, dataDir, binaryName string) {
	if arg != "production" && arg != "development" && arg != "debug" {
		fmt.Fprintf(os.Stderr, "Usage: %s --maintenance mode <production|development|debug>\n", binaryName)
		requestExit(2)
	}
	if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(maintenanceFailureExitCode(err))
	}
	paths := config.GetAppPaths(configDir, dataDir)
	if err := config.SetServerMode(filepath.Join(paths.Config, "server.yml"), arg); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to update server mode: %v\n", err)
		requestExit(1)
	}
	fmt.Printf("Server mode set to %s. Restart the service to apply it: %s --service restart\n", arg, binaryName)
}

func handleMaintenanceSetupCommand(arg, configDir, dataDir, binaryName string) {
	if arg != "" {
		fmt.Fprintf(os.Stderr, "Usage: %s --maintenance setup\n", binaryName)
		requestExit(2)
	}
	if err := handleMaintenanceSetup(configDir, dataDir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		requestExit(1)
	}
}

func handleMaintenanceCompliance(arg, configDir, dataDir, binaryName string) {
	if arg != "" && arg != "report" {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Unknown compliance action: %s\n", arg)
		fmt.Fprintf(os.Stderr, "   Usage: %s --maintenance compliance report\n", binaryName)
		requestExit(2)
	}
	if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
		fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" "+err.Error())
		requestExit(maintenanceFailureExitCode(err))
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
}

func unknownMaintenanceCommand(cmd, binaryName string) {
	fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Unknown maintenance command: %s\n", cmd)
	fmt.Fprintf(os.Stderr, "\nUsage: %s --maintenance [backup|restore|update|mode|setup|pgp|security|secret|token|data|compliance|scheduler|email|tor|--help]\n\nRun '%s --maintenance --help' for detailed help.\n", binaryName, binaryName)
	requestExit(2)
}

const maintenanceHelpText = `Maintenance Commands:
  %s --maintenance backup [file]      Create backup (uses configured password)
      backup test [file]               Verify archive without touching live data
  %s --maintenance restore [file]     Restore from backup (prompts if encrypted)
  %s --maintenance update             Check and apply updates
  %s --maintenance mode <production|development|debug>  Set server mode
  %s --maintenance compliance report  Show regulatory compliance summary
  %s --maintenance pgp <action>       Manage the security PGP keypair
  %s --maintenance secret rotate <n>  Rotate installation_secret or encryption_key
  %s --maintenance token list         List active API tokens (prefix + resource)
	  %s --maintenance security <list|show|export|update>
                                      Manage coordinated-disclosure reports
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
`

func printMaintenanceHelp(binaryName string) {
	fmt.Printf(maintenanceHelpText, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName,
		binaryName, binaryName, binaryName, binaryName, binaryName, binaryName,
		binaryName, binaryName, binaryName, binaryName, binaryName, binaryName, binaryName,
		binaryName, binaryName, binaryName, binaryName)
	printMaintenanceHelpExitCodes()
	requestExit(0)
}

func printMaintenanceHelpExitCodes() {
	fmt.Print("\nExit Codes (codes above 2 this command can return):\n65  invalid input data              77  permission denied or authentication failed\n")
}

func handleMaintenanceBackup(arg, configDir, dataDir string, maint *maintenance.MaintenanceManager) {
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
	if strings.HasPrefix(arg, "test") && (arg == "test" || strings.HasPrefix(arg, "test ")) {
		runMaintenanceBackupTests(strings.TrimSpace(strings.TrimPrefix(arg, "test")), maint)
		return
	}
	appConfig, _, err = config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Failed to load configuration: %v\n", err)
		requestExit(1)
	}
	createMaintenanceBackup(arg, appConfig, configDir, dataDir, maint)
}

func handleMaintenanceRestore(arg, configDir, dataDir string, maint *maintenance.MaintenanceManager) {
	paths := config.GetAppPaths(configDir, dataDir)
	binaryName := filepath.Base(os.Args[0])
	if err := authorizeRestore(configDir, dataDir); err != nil {
		reportMaintenanceRestoreError("%v", err)
	}
	if err := restorePreflight(paths.PIDFile, binaryName); err != nil {
		reportMaintenanceRestoreError("%v", err)
	}
	if !confirmMaintenanceRestore(arg) {
		return
	}
	archive, err := resolveMaintenanceRestoreArchive(arg, maint)
	if err != nil {
		reportMaintenanceRestoreError("Restore operation failed: %v", err)
	}
	archivePassword, newBackupPassword, err := maintenanceRestorePasswords(archive, os.Getenv, promptPassword, term.IsTerminal(int(os.Stdin.Fd())))
	if err != nil {
		reportMaintenanceRestoreError("Restore operation failed: %v", err)
	}
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		reportMaintenanceRestoreError("Failed to load configuration: %v", err)
	}
	configureMaintenanceDatabaseCache(maint, appConfig, dataDir)
	if err := maint.ConfigureRestore(appConfig.Server.Restore); err != nil {
		reportMaintenanceRestoreError("Invalid restore limits: %v", err)
	}
	restoreLogger, loggerErr := logging.NewAppLogger(appConfig)
	if loggerErr != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Restore audit logger unavailable: %v\n", loggerErr)
	} else {
		maint.SetLogger(restoreLogger)
		defer restoreLogger.Close()
	}
	restoreDBManager := configureRemoteRestoreDatabase(appConfig, configDir, dataDir, maint)
	if restoreDBManager != nil {
		defer func() { _ = restoreDBManager.Close() }()
	}
	if err := executeMaintenanceRestore(archive, archivePassword, newBackupPassword, maint, restoreDBManager, configDir, dataDir); err != nil {
		reportMaintenanceRestoreError("Restore operation failed: %v", err)
	}
	controller := svcmgr.NewServiceManager(binaryName, "", paths.Config, paths.Data)
	command, detected := controller.SuggestedStartCommand()
	fmt.Println(restoreCompletionMessage(command, detected))
}

func reportMaintenanceRestoreError(format string, err error) {
	fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+format+"\n", err)
	requestExit(maintenanceFailureExitCode(err))
}

func confirmMaintenanceRestore(arg string) bool {
	if arg != "" {
		fmt.Printf("Restoring from %s...\n", arg)
		return true
	}
	fmt.Println("Restoring from most recent backup...")
	if promptLine("Type RESTORE to confirm: ") == "RESTORE" {
		return true
	}
	fmt.Println("Restore cancelled.")
	return false
}

func configureRemoteRestoreDatabase(appConfig *config.AppConfig, configDir, dataDir string, maint *maintenance.MaintenanceManager) *database.SchemaManager {
	driver := strings.ToLower(strings.TrimSpace(appConfig.Server.Database.Driver))
	if driver != "libsql" && driver != "turso" {
		return nil
	}
	manager, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Open remote database for restore: %v\n", err)
		requestExit(1)
	}
	if err := manager.EnsureSchema(); err != nil {
		_ = manager.Close()
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Initialize remote database schema for restore: %v\n", err)
		requestExit(1)
	}
	maint.SetDatabase(manager.GetAppDatabase())
	return manager
}

func resolveMaintenanceRestoreArchive(arg string, maint *maintenance.MaintenanceManager) (string, error) {
	if arg != "" {
		return arg, nil
	}
	files, err := maint.DefaultBackupTestFiles()
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", errors.New("no default backup archive found")
	}
	return files[0], nil
}

func maintenanceRestorePasswords(archive string, getenv func(string) string, prompt func(string) string, interactive bool) (string, string, error) {
	archivePassword, newPassword := "", ""
	if strings.HasSuffix(archive, ".enc") {
		prefix := strings.ToUpper(pathpkg.ProjectName) + "_BACKUP_PASSWORD"
		archivePassword = getenv(prefix)
		newPassword = getenv(prefix + "_NEW")
		if archivePassword == "" {
			if !interactive {
				return "", "", fmt.Errorf("encrypted backup requires %s in non-interactive mode", prefix)
			}
			archivePassword = prompt("Enter backup password: ")
		}
		if newPassword == "" {
			if !interactive {
				return "", "", fmt.Errorf("encrypted restore requires %s_NEW in non-interactive mode", prefix)
			}
			newPassword = prompt("Enter new scheduled-backup password: ")
			confirmation := prompt("Confirm new scheduled-backup password: ")
			if newPassword != confirmation {
				return "", "", errors.New("new scheduled-backup passwords do not match")
			}
		}
		if strings.TrimSpace(newPassword) == "" {
			return "", "", errors.New("new scheduled-backup password must not be empty")
		}
	}
	return archivePassword, newPassword, nil
}

func executeMaintenanceRestore(archive, archivePassword, newBackupPassword string, maint *maintenance.MaintenanceManager, restoreDBManager *database.SchemaManager, configDir, dataDir string) error {
	if err := maint.RestoreWithPassword(archive, archivePassword); err != nil {
		return err
	}
	if strings.HasSuffix(archive, ".enc") {
		appConfig, configPath, err := config.LoadAppConfig(configDir, dataDir)
		if err != nil {
			return fmt.Errorf("load restored configuration: %w", err)
		}
		appConfig.Server.Backup.Encryption.Enabled = true
		appConfig.Server.Backup.Encryption.Password = newBackupPassword
		appConfig.Server.Backup.EncryptionPassword = newBackupPassword
		if err := config.SaveAppConfig(appConfig, configPath); err != nil {
			return fmt.Errorf("save new scheduled-backup password: %w", err)
		}
	}
	if restoreDBManager != nil {
		clearRemoteRestoreCache(restoreDBManager)
	}
	return nil
}

func clearRemoteRestoreCache(manager *database.SchemaManager) {
	ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutBulk)
	defer cancel()
	store := manager.GetAppDatabase()
	if err := store.RebuildReadCache(ctx); err != nil {
		if clearErr := store.InvalidateReadCache(ctx); clearErr != nil {
			fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Restored data is remote-authoritative; cache could not be cleared: %v\n", clearErr)
		}
	}
}

func runMaintenanceBackupTests(file string, maint *maintenance.MaintenanceManager) {
	if strings.HasPrefix(file, "--") {
		fmt.Fprintln(os.Stderr, "Usage: vidveil --maintenance backup test [file]")
		requestExit(2)
	}
	files, err := maintenanceBackupTestFiles(file, maint)
	if err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Backup test failed: %v\n", err)
		requestExit(1)
	}
	password, err := backupTestPassword(files)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		requestExit(1)
	}
	if runBackupTests(files, password, maint) {
		requestExit(1)
	}
}

func maintenanceBackupTestFiles(file string, maint *maintenance.MaintenanceManager) ([]string, error) {
	if file != "" {
		return []string{file}, nil
	}
	return maint.DefaultBackupTestFiles()
}

func runBackupTests(files []string, password string, maint *maintenance.MaintenanceManager) bool {
	failed := false
	for _, file := range files {
		filePassword := password
		if !strings.HasSuffix(file, ".enc") {
			filePassword = ""
		}
		result, err := maint.TestBackup(file, filePassword)
		printBackupTestResult(result)
		if err != nil {
			fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Backup test failed: %v\n", err)
			failed = true
		} else {
			fmt.Println(terminal.StatusIcon(true) + " Backup test passed.")
		}
	}
	return failed
}

func printBackupTestResult(result maintenance.BackupTestResult) {
	fmt.Printf("Backup: %s\n", result.Filename)
	fmt.Printf("Archive checksum: %t\n", result.ChecksumVerified)
	fmt.Printf("Manifest and content: %t\n", result.ManifestVerified)
	fmt.Printf("SQLite database present and verified: %t\n", result.DatabaseVerified)
	fmt.Printf("PGP keypair: %t\n", result.PGPKeypairVerified)
}

func createMaintenanceBackup(arg string, appConfig *config.AppConfig, configDir, dataDir string, maint *maintenance.MaintenanceManager) {
	complianceMode := appConfig.Server.Compliance.IsEnabled()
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
	if err := createConfiguredBackup(arg, password, complianceMode, maint); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Backup failed: %v\n", err)
		requestExit(1)
	}
}

func createConfiguredBackup(arg, password string, complianceMode bool, maint *maintenance.MaintenanceManager) error {
	if password == "" {
		fmt.Println(terminal.WarningIcon() + " Creating an unencrypted backup because no backup password is configured.")
		fmt.Println("Creating backup...")
		return maint.Backup(arg)
	}
	fmt.Println("Creating encrypted backup...")
	return maint.BackupWithOptions(maintenance.BackupOptions{
		Filename: arg, Password: password, IncludeData: true, MaxBackups: 1, ComplianceMode: complianceMode,
	})
}

// handlePGPMaintenance implements "--maintenance pgp <action>" per AI.md PART 12
// "GPG Keypair Management". Keypair actions are sensitive operations, authorized
// the same way as other --maintenance sensitive operations (server.operator_token OR root).
func handlePGPMaintenance(arg, configDir, dataDir string) {
	fields := strings.Fields(arg)
	action := ""
	if len(fields) > 0 {
		action = fields[0]
	}
	switch action {
	case "generate":
		runAuthorizedPGPAction(configDir, dataDir, func() { pgpGenerate(configDir, dataDir) })
	case "rotate":
		runAuthorizedPGPAction(configDir, dataDir, func() { pgpRotate(configDir, dataDir) })
	case "publish":
		runAuthorizedPGPAction(configDir, dataDir, func() { pgpPublish(configDir, dataDir) })
	case "export":
		handlePGPExport(fields, configDir, dataDir)
	case "import":
		handlePGPImport(fields, configDir, dataDir)
	case "delete":
		runAuthorizedPGPAction(configDir, dataDir, func() { pgpDelete(configDir, dataDir) })
	default:
		unknownPGPAction(action)
	}
}

func runAuthorizedPGPAction(configDir, dataDir string, action func()) {
	if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" %v\n", err)
		requestExit(maintenanceFailureExitCode(err))
	}
	action()
}

func handlePGPExport(fields []string, configDir, dataDir string) {
	target, output := pgpField(fields, 1), pgpField(fields, 2)
	switch target {
	case "public":
		pgpExportPublic(configDir, dataDir, output)
	case "private":
		if output == "" {
			fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" A destination path is required for a private key export.")
			fmt.Printf("   Usage: %s --maintenance pgp export private <path>\n", filepath.Base(os.Args[0]))
			requestExit(1)
		}
		runAuthorizedPGPAction(configDir, dataDir, func() { pgpExportPrivate(configDir, dataDir, output) })
	default:
		fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Unsupported export target: %q\n", target)
		fmt.Printf("   Usage: %s --maintenance pgp export <public|private> [path]\n", filepath.Base(os.Args[0]))
		requestExit(1)
	}
}

func handlePGPImport(fields []string, configDir, dataDir string) {
	inPath := pgpField(fields, 1)
	if inPath == "" {
		fmt.Fprintln(os.Stderr, terminal.StatusIcon(false)+" A source file is required to import a private key.")
		fmt.Printf("   Usage: %s --maintenance pgp import <file>\n", filepath.Base(os.Args[0]))
		requestExit(1)
	}
	runAuthorizedPGPAction(configDir, dataDir, func() { pgpImport(configDir, dataDir, inPath) })
}

func pgpField(fields []string, index int) string {
	if index >= len(fields) {
		return ""
	}
	return fields[index]
}

func unknownPGPAction(action string) {
	fmt.Fprintf(os.Stderr, terminal.StatusIcon(false)+" Unknown pgp action: %q\n", action)
	fmt.Fprintf(os.Stderr, "   Usage: %s --maintenance pgp [generate|rotate|publish|export <public|private> [path]|import <file>|delete]\n", filepath.Base(os.Args[0]))
	requestExit(2)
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
	if err := dbMgr.EnsureSchema(); err != nil {
		return nil, "", "", "", fmt.Errorf("failed to ensure database schema: %w", err)
	}
	if err := pgp.SaveKeypairMeta(dbMgr.GetAppDatabase(), kp); err != nil {
		return nil, "", "", "", fmt.Errorf("failed to record keypair metadata: %w", err)
	}

	updatePGPPublishConfig(appConfig, configPath, "Keypair generated but failed to update config")

	pubKeyPath = filepath.Join(pgp.SecurityDir(paths.Config), pgp.PublicKeyFile)
	return kp, identityName, securityContact, pubKeyPath, nil
}

func updatePGPPublishConfig(appConfig *config.AppConfig, configPath, warning string) {
	appConfig.Web.Security.PublishPGPKey = true
	setPGPKeyURLFromDetectedHost(appConfig)
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" %s: %v\n", warning, err)
	}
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
	inputs, err := loadPGPRotationInputs(configDir, dataDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = inputs.dbManager.Close() }()
	newKP, err := pgp.GenerateKeypair(inputs.identityName, inputs.securityContact, pgp.DefaultValidity)
	if err != nil {
		return nil, fmt.Errorf("failed to generate new keypair: %w", err)
	}
	crossSigned, err := pgp.CrossSignPublicKey(newKP.PublicArmored, inputs.oldPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("failed to cross-sign new public key: %w", err)
	}
	newKP.PublicArmored = crossSigned
	rotatedAt := time.Now().UTC()
	archiveDir, err := commitPGPRotation(inputs, newKP, rotatedAt)
	if err != nil {
		return nil, err
	}
	return &pgpRotateResult{
		identityName:    inputs.identityName,
		securityContact: inputs.securityContact,
		newFingerprint:  newKP.Fingerprint,
		oldFingerprint:  inputs.oldFingerprint,
		expiresAt:       newKP.ExpiresAt,
		pubKeyPath:      filepath.Join(pgp.SecurityDir(inputs.paths.Config), pgp.PublicKeyFile),
		archiveDir:      archiveDir,
		graceUntil:      rotatedAt.Add(pgp.RotationGracePeriod),
	}, nil
}

type pgpRotationInputs struct {
	appConfig       *config.AppConfig
	configPath      string
	paths           *config.AppPaths
	secret          []byte
	identityName    string
	securityContact string
	oldPrivateKey   []byte
	oldFingerprint  string
	dbManager       *database.SchemaManager
}

func loadPGPRotationInputs(configDir, dataDir string) (pgpRotationInputs, error) {
	appConfig, configPath, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return pgpRotationInputs{}, fmt.Errorf("failed to load configuration: %w", err)
	}
	securityContact := appConfig.Server.Contact.Security.Email
	if securityContact == "" {
		return pgpRotationInputs{}, fmt.Errorf("no security contact configured: set server.contact.security.email in server.yml before rotating a keypair")
	}
	appName := appConfig.Server.Branding.Title
	if appName == "" {
		appName = "VidVeil"
	}
	paths := config.GetAppPaths(configDir, dataDir)
	secret, err := loadInstallationSecretForConfig(appConfig, configDir, dataDir)
	if err != nil {
		return pgpRotationInputs{}, fmt.Errorf("failed to load installation secret: %w", err)
	}
	oldPriv, err := pgp.LoadPrivateKey(paths.Config, secret)
	if err != nil {
		return pgpRotationInputs{}, fmt.Errorf("no existing keypair to rotate (run 'pgp generate' first): %w", err)
	}
	dbMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return pgpRotationInputs{}, fmt.Errorf("failed to open database: %w", err)
	}
	if err := dbMgr.EnsureSchema(); err != nil {
		_ = dbMgr.Close()
		return pgpRotationInputs{}, fmt.Errorf("failed to ensure database schema: %w", err)
	}
	oldMeta, err := pgp.GetKeypairMeta(dbMgr.GetAppDatabase())
	if err != nil {
		_ = dbMgr.Close()
		return pgpRotationInputs{}, fmt.Errorf("failed to read current keypair metadata: %w", err)
	}
	return pgpRotationInputs{appConfig: appConfig, configPath: configPath, paths: paths, secret: secret,
		identityName: appName + " Security", securityContact: securityContact, oldPrivateKey: oldPriv,
		oldFingerprint: rotationOldFingerprint(oldMeta), dbManager: dbMgr}, nil
}

func rotationOldFingerprint(meta *pgp.KeypairMeta) string {
	if meta == nil {
		return ""
	}
	return meta.Fingerprint
}

func commitPGPRotation(inputs pgpRotationInputs, newKey *pgp.Keypair, rotatedAt time.Time) (string, error) {
	unlockSubmissions := secreport.LockKeyRotation()
	defer unlockSubmissions()
	if _, err := pgp.CleanupRetiredPrivateKey(inputs.paths.Config, rotatedAt); err != nil {
		return "", err
	}
	archiveDir := filepath.Join(pgp.SecurityDir(inputs.paths.Config), pgp.RetiredPrivateKeyFile)
	if _, err := os.Stat(archiveDir); err == nil {
		return "", fmt.Errorf("previous PGP key is still inside its 30-day retention window")
	}
	if err := pgp.WriteStagedKeypair(inputs.paths.Config, newKey, inputs.secret); err != nil {
		return "", fmt.Errorf("failed to stage rotated keypair: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := persistPGPRotation(ctx, inputs, newKey, rotatedAt); err != nil {
		return "", fmt.Errorf("PGP rotation transaction outcome is uncertain; staged recovery will reconcile it: %w", err)
	}
	if err := pgp.InstallStagedKeypair(inputs.paths.Config); err != nil {
		return "", fmt.Errorf("PGP rotation committed but staged key install is pending startup recovery: %w", err)
	}
	updatePGPPublishConfig(inputs.appConfig, inputs.configPath, "Keypair rotated but failed to update config")
	return archiveDir, nil
}

func persistPGPRotation(ctx context.Context, inputs pgpRotationInputs, newKey *pgp.Keypair, rotatedAt time.Time) error {
	return inputs.dbManager.GetAppDatabase().Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE security_reports SET updated_at = updated_at WHERE tracking_id = ''`); err != nil {
			return fmt.Errorf("lock security report key rotation: %w", err)
		}
		if err := secreport.ReencryptPGPBodies(ctx, tx, inputs.oldPrivateKey, newKey.PublicArmored); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM security_pgp_key_metadata WHERE id = 1`); err != nil {
			return fmt.Errorf("update PGP rotation marker: %w", err)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO security_pgp_key_metadata (id,fingerprint,created_at,expires_at,last_rotated_at,keyservers_published,revoked) VALUES (1,?,?,?,?,?,FALSE)`, newKey.Fingerprint, newKey.CreatedAt.UTC(), newKey.ExpiresAt.UTC(), rotatedAt, "[]")
		if err != nil {
			return fmt.Errorf("write PGP rotation fingerprint marker: %w", err)
		}
		return nil
	})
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

	dbMgr, meta, currentState, err := loadPGPPublishDatabaseState(appConfig, configDir, dataDir, paths, previous)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dbMgr.Close() }()
	if retryOnly && !hasDueKeyserverRetry(currentState, meta.Fingerprint, keyservers, time.Now()) {
		return &pgpPublishResult{}, nil
	}
	states, published, pubErr := publish(ctx, pub, meta.Fingerprint, keyservers, currentState)
	res := &pgpPublishResult{published: published, attempted: len(keyservers)}

	if err := persistPGPPublishState(paths.Config, dbMgr, meta.Fingerprint, states, published); err != nil {
		return res, err
	}

	if pubErr != nil {
		return res, pubErr
	}
	return res, nil
}

func persistPGPPublishState(configDir string, dbMgr *database.SchemaManager, fingerprint string, states, published []pgp.KeyserverState) error {
	if err := pgp.WriteKeyserverState(configDir, states); err != nil {
		return fmt.Errorf("failed to write keyserver state: %w", err)
	}
	if len(published) == 0 {
		return nil
	}
	allPublished := publishedKeyserverStates(states, fingerprint)
	if err := pgp.UpdateKeyserversPublished(dbMgr.GetAppDatabase(), allPublished); err != nil {
		return fmt.Errorf("published but failed to record keyserver state: %w", err)
	}
	return nil
}

func publishedKeyserverStates(states []pgp.KeyserverState, fingerprint string) []pgp.KeyserverState {
	var published []pgp.KeyserverState
	for _, state := range states {
		if state.Fingerprint == fingerprint && !state.PublishedAt.IsZero() {
			published = append(published, state)
		}
	}
	return published
}

func loadPGPPublishDatabaseState(appConfig *config.AppConfig, configDir, dataDir string, paths *config.AppPaths, previous []pgp.KeyserverState) (*database.SchemaManager, *pgp.KeypairMeta, []pgp.KeyserverState, error) {
	dbMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to open database: %w", err)
	}
	if err := dbMgr.EnsureSchema(); err != nil {
		_ = dbMgr.Close()
		return nil, nil, nil, fmt.Errorf("failed to ensure database schema: %w", err)
	}
	meta, err := pgp.GetKeypairMeta(dbMgr.GetAppDatabase())
	if err != nil {
		_ = dbMgr.Close()
		return nil, nil, nil, fmt.Errorf("failed to read keypair metadata: %w", err)
	}
	if meta == nil {
		_ = dbMgr.Close()
		return nil, nil, nil, fmt.Errorf("keypair metadata is unavailable")
	}
	return dbMgr, meta, currentPGPPublishState(previous, meta), nil
}

func currentPGPPublishState(previous []pgp.KeyserverState, meta *pgp.KeypairMeta) []pgp.KeyserverState {
	legacyPublished := make(map[string]struct{}, len(meta.KeyserversPublished))
	for _, state := range meta.KeyserversPublished {
		legacyPublished[state.URL] = struct{}{}
	}
	current := make([]pgp.KeyserverState, 0, len(previous))
	for _, state := range previous {
		if state.Fingerprint == "" {
			if _, ok := legacyPublished[state.URL]; !ok {
				continue
			}
			state.Fingerprint = meta.Fingerprint
		}
		current = append(current, state)
	}
	return current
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
	if !confirmPGPImportIdentity(appConfig, name, email, confirmMismatch) {
		return nil, nil
	}

	paths := config.GetAppPaths(configDir, dataDir)
	secret, err := loadInstallationSecretForConfig(appConfig, configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to load installation secret: %w", err)
	}
	if err := persistImportedPGPKey(appConfig, configPath, paths.Config, secret, kp, configDir, dataDir); err != nil {
		return nil, err
	}

	auditPrivateKeyImport(configDir, dataDir, inPath, kp.Fingerprint)

	return &pgpImportResult{
		identityName:  name,
		identityEmail: email,
		fingerprint:   kp.Fingerprint,
		expiresAt:     kp.ExpiresAt,
		pubKeyPath:    filepath.Join(pgp.SecurityDir(paths.Config), pgp.PublicKeyFile),
	}, nil
}

func confirmPGPImportIdentity(appConfig *config.AppConfig, name, email string, confirm func(expected, actual string) bool) bool {
	appName := appConfig.Server.Branding.Title
	if appName == "" {
		appName = "VidVeil"
	}
	expectedName := appName + " Security"
	expectedEmail := appConfig.Server.Contact.Security.Email
	if name == expectedName && (expectedEmail == "" || email == expectedEmail) {
		return true
	}
	expected := fmt.Sprintf("%s <%s>", expectedName, expectedEmail)
	actual := fmt.Sprintf("%s <%s>", name, email)
	return confirm != nil && confirm(expected, actual)
}

func auditPrivateKeyImport(configDir, dataDir, inPath, fingerprint string) {
	operator := "unknown"
	if account, err := user.Current(); err == nil && account.Username != "" {
		operator = account.Username
	}
	emitPrivateImportAudit(configDir, dataDir, operator, localOperatorIP(), inPath, fingerprint)
}

func persistImportedPGPKey(appConfig *config.AppConfig, configPath, configDirPath string, secret []byte, kp *pgp.Keypair, configDir, dataDir string) error {
	if err := pgp.WriteKeypair(configDirPath, kp, secret); err != nil {
		return fmt.Errorf("failed to write keypair: %w", err)
	}
	dbMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}
	defer func() { _ = dbMgr.Close() }()
	if err := dbMgr.EnsureSchema(); err != nil {
		return fmt.Errorf("failed to ensure database schema: %w", err)
	}
	if err := pgp.SaveKeypairMeta(dbMgr.GetAppDatabase(), kp); err != nil {
		return fmt.Errorf("failed to record keypair metadata: %w", err)
	}
	updatePGPPublishConfig(appConfig, configPath, "Key imported but failed to update config")
	return nil
}

// promptImportOverride warns about an identity mismatch and asks the operator to
// confirm the import (AI.md PART 12 "warns on mismatch — operator can override").
func promptImportOverride(expected, got string) bool {
	fmt.Fprintf(os.Stderr, terminal.WarningIcon()+" Imported key identity %q does not match the expected identity %q.\n", got, expected)
	ans := promptLine("Import anyway? [y/N]: ")
	return config.IsTruthy(ans)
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
	if err := dbMgr.EnsureSchema(); err != nil {
		return false, fmt.Errorf("failed to ensure database schema: %w", err)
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
	if err := dbMgr.EnsureSchema(); err != nil {
		return nil, fmt.Errorf("ensure database schema: %w", err)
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
	counts := complianceDataCounts(dataDir, appConfig, paths)
	fmt.Println("\nData summary:")
	for _, label := range []string{"owners", "resources", "active tokens", "open security reports", "compliance events (30 days)"} {
		fmt.Printf("  %s: %s\n", label, counts[label])
	}
	retention := appConfig.Server.Privacy.GetRetentionPeriod("en")
	if retention == "" {
		retention = "not configured"
	}
	fmt.Printf("Retention period: %s\n", retention)
	backupRetention := appConfig.Server.Backup.Retention
	fmt.Printf("Backup retention: daily=%d, weekly=%d, monthly=%d, yearly=%d, max_total_size=%s\n",
		backupRetention.MaxBackups, backupRetention.KeepWeekly, backupRetention.KeepMonthly,
		backupRetention.KeepYearly, backupRetention.MaxTotalSize)
	printComplianceBackupSummary(paths.Backup)
	printComplianceAuditIntegrity(paths.Log, appConfig.Server.Logs.Audit.Filename)
}

func complianceDataCounts(dataDir string, appConfig *config.AppConfig, paths *config.AppPaths) map[string]string {
	counts := map[string]string{"owners": "unavailable", "resources": "unavailable", "active tokens": "unavailable", "open security reports": "unavailable", "compliance events (30 days)": "unavailable"}
	remote := isRemoteComplianceDatabase(appConfig)
	dbPath := config.SQLiteDatabasePath(appConfig.Server.Database.URL, paths.Data)
	db, closeDB := openComplianceSummaryDatabase(appConfig, dataDir, dbPath, remote)
	if db == nil {
		return counts
	}
	defer closeDB()
	readComplianceDataCounts(db, remote, counts)
	return counts
}

func isRemoteComplianceDatabase(appConfig *config.AppConfig) bool {
	driver := strings.ToLower(strings.TrimSpace(appConfig.Server.Database.Driver))
	return driver == "libsql" || driver == "turso"
}

func openComplianceSummaryDatabase(appConfig *config.AppConfig, dataDir, dbPath string, remote bool) (*database.AppDatabase, func()) {
	if remote {
		manager, err := openAuditMirrorDatabase(appConfig, "", dataDir)
		if err != nil {
			return nil, func() {}
		}
		return manager.GetAppDatabase(), func() { _ = manager.Close() }
	}
	if _, err := os.Stat(dbPath); err != nil {
		return nil, func() {}
	}
	manager, err := database.NewSchemaManager(dbPath)
	if err != nil {
		return nil, func() {}
	}
	return manager.GetAppDatabase(), func() { _ = manager.Close() }
}

func readComplianceDataCounts(db *database.AppDatabase, remote bool, counts map[string]string) {
	tablePrefix := ""
	if remote {
		tablePrefix = "srv_"
	}
	queries := complianceCountQueries(tablePrefix)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		for label, query := range queries {
			var count int64
			if err := readDB.QueryRowContext(readCtx, query).Scan(&count); err == nil {
				counts[label] = strconv.FormatInt(count, 10)
			}
		}
		return nil
	})
}

func complianceCountQueries(tablePrefix string) map[string]string {
	return map[string]string{
		"owners":                      "SELECT COUNT(*) FROM " + tablePrefix + "owners",
		"resources":                   "SELECT COUNT(*) FROM " + tablePrefix + "favorites",
		"active tokens":               "SELECT COUNT(*) FROM " + tablePrefix + "api_tokens WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > CAST(strftime('%s','now') AS INTEGER))",
		"open security reports":       "SELECT COUNT(*) FROM " + tablePrefix + "security_reports WHERE status NOT IN ('closed','resolved','disclosed')",
		"compliance events (30 days)": "SELECT COUNT(*) FROM " + tablePrefix + "audit_log WHERE action LIKE 'compliance.%' AND timestamp >= CAST(strftime('%s','now','-30 days') AS INTEGER)",
	}
}

func printComplianceBackupSummary(backupDir string) {
	lastBackup := "never"
	if entries, err := os.ReadDir(backupDir); err == nil {
		var newest time.Time
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), "vidveil_backup_") {
				continue
			}
			if info, err := entry.Info(); err == nil && info.ModTime().After(newest) {
				newest = info.ModTime()
			}
		}
		if !newest.IsZero() {
			lastBackup = newest.Format("January 02, 2006 at 15:04:05 MST")
		}
	}
	fmt.Printf("Last backup: %s\n", lastBackup)
}

func printComplianceAuditIntegrity(logDir, filename string) {
	if filename == "" {
		filename = "audit.log"
	}
	if !filepath.IsAbs(filename) {
		filename = filepath.Join(logDir, filename)
	}
	fmt.Printf("Audit log integrity: %s\n", logging.AuditLogIntegrity(filename, logging.AuditAnchorPath(filename)))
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

var errMaintenanceAuthorization = errors.New("maintenance authorization denied")

func maintenanceAuthorizationError(reason string) error {
	return fmt.Errorf("%w: %s", errMaintenanceAuthorization, reason)
}

// authorizeRestore enforces AI.md PART 5 "Sensitive Operations" restore
// authorization flow:
//   - Empty database (first run) -> allowed, nothing to protect
//   - Root -> allowed (with a warning; caller proceeds)
//   - Service user ({project_name}) -> requires the operator token (server.operator_token)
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
//   - Service user ({project_name}) -> requires the operator token (server.operator_token)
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
		return maintenanceAuthorizationError("requires administrator authorization: no config directory to verify the operator token")
	}

	currentUser, err := user.Current()
	if err != nil {
		return fmt.Errorf("resolve current user for authorization: %w", err)
	}
	if currentUser.Username != "vidveil" {
		return maintenanceAuthorizationError("requires administrator authorization\n   Run as root or provide the operator token")
	}

	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}
	if appConfig.Server.Token == "" {
		return maintenanceAuthorizationError("requires administrator authorization: no operator token configured")
	}

	token := promptPassword(prompt)
	sum := sha256.Sum256([]byte(token))
	expected := sha256.Sum256([]byte(appConfig.Server.Token))
	if subtle.ConstantTimeCompare(sum[:], expected[:]) != 1 {
		return maintenanceAuthorizationError("invalid operator token")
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
	schemaMgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return false
	}
	defer func() { _ = schemaMgr.Close() }()
	if err := schemaMgr.EnsureSchema(); err != nil {
		return false
	}
	firstRun, err := databaseHasNoSettings(schemaMgr.GetAppDatabase())
	return err == nil && firstRun
}

func initializeRecoveredDatabase(ctx context.Context, manager *database.SchemaManager, appConfig *config.AppConfig, configPath, configDir, dataDir string, recordFirstRun bool) error {
	store, paths, err := prepareRecoveredDatabase(ctx, manager, appConfig, configPath, configDir, dataDir, recordFirstRun)
	if err != nil {
		return err
	}
	keyCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := recoverDatabaseEncryptionKey(keyCtx, store, paths, appConfig, configPath); err != nil {
		return err
	}
	return nil
}

func prepareRecoveredDatabase(ctx context.Context, manager *database.SchemaManager, appConfig *config.AppConfig, configPath, configDir, dataDir string, recordFirstRun bool) (*database.AppDatabase, *config.AppPaths, error) {
	if manager == nil || manager.GetAppDatabase() == nil {
		return nil, nil, fmt.Errorf("database manager is unavailable")
	}
	if err := manager.RefreshHandles(ctx); err != nil {
		return nil, nil, err
	}
	store := manager.GetAppDatabase()
	installedVersion, _, err := manager.SpecVersionState(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := manager.EnsureSchema(); err != nil {
		return nil, nil, err
	}
	if err := manager.RunMigrations(ctx, installedVersion); err != nil {
		return nil, nil, err
	}
	versionAfterMigrations, _, err := manager.SpecVersionState(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := recordRecoveredDatabaseVersion(ctx, manager, appConfig, configPath, installedVersion, versionAfterMigrations, recordFirstRun); err != nil {
		return nil, nil, err
	}
	secrets := secret.NewManager(store)
	if err := secrets.EnsureSecrets(ctx); err != nil {
		return nil, nil, err
	}
	paths := config.GetAppPaths(configDir, dataDir)
	if err := pgp.RecoverStagedRotation(paths.Config, store); err != nil {
		return nil, nil, err
	}
	return store, paths, nil
}

func recordRecoveredDatabaseVersion(ctx context.Context, manager *database.SchemaManager, appConfig *config.AppConfig, configPath, installedVersion, versionAfterMigrations string, recordFirstRun bool) error {
	if recordFirstRun {
		recordedVersion := config.SpecVersionToRecord(time.Now())
		if versionAfterMigrations > recordedVersion {
			recordedVersion = versionAfterMigrations
		}
		if versionAfterMigrations == "" {
			if err := manager.RecordSpecVersion(ctx, recordedVersion); err != nil {
				return err
			}
		}
		if appConfig.Server.SpecVersion != recordedVersion {
			appConfig.Server.SpecVersion = recordedVersion
			if err := config.SaveAppConfig(appConfig, configPath); err != nil {
				return fmt.Errorf("record spec version in server.yml: %w", err)
			}
		}
	} else if versionAfterMigrations != "" && versionAfterMigrations != installedVersion {
		appConfig.Server.SpecVersion = versionAfterMigrations
		if err := config.SaveAppConfig(appConfig, configPath); err != nil {
			return fmt.Errorf("record migrated spec version in server.yml: %w", err)
		}
	}
	return nil
}

func recoverDatabaseEncryptionKey(keyCtx context.Context, store *database.AppDatabase, paths *config.AppPaths, appConfig *config.AppConfig, configPath string) error {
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
	return nil
}

func getDisplayAddress(serverConfig *config.AppConfig, listenPort string) string {
	// Per AI.md PART 8, omit the URL when no public host resolves.
	host := config.GetDisplayHost(serverConfig)
	if host == "" {
		return ""
	}
	return net.JoinHostPort(host, listenPort)
}
