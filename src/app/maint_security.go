// SPDX-License-Identifier: MIT
// AI.md PART 11: operator maintenance for coordinated security reports.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/email"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/secreport"
	"github.com/apimgr/vidveil/src/server/service/secret"
)

func handleMaintenanceSecurity(arg, configDir, dataDir string) error {
	if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
		return err
	}
	fields := strings.Fields(arg)
	if len(fields) == 0 {
		return errors.New("usage: --maintenance security <list|show|export|update|adopt-legacy>")
	}
	if fields[0] == "adopt-legacy" {
		if len(fields) != 1 {
			return errors.New("usage: --maintenance security adopt-legacy")
		}
		return adoptLegacySecurityReports(configDir, dataDir)
	}
	mgr, err := openSecretDB(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("open security report database: %w", err)
	}
	defer func() { _ = mgr.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return runMaintenanceSecurityAction(ctx, mgr.GetAppDatabase(), fields, configDir, dataDir)
}

func adoptLegacySecurityReports(configDir, dataDir string) error {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("load security report adoption configuration: %w", err)
	}
	mgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return fmt.Errorf("open security report database: %w", err)
	}
	defer func() { _ = mgr.Close() }()
	db := mgr.GetAppDatabase()
	if db.Driver() != database.DriverSQLite {
		return fmt.Errorf("legacy security report adoption is supported only for SQLite databases")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	installationSecret, err := secret.NewManager(db).GetInstallationSecret(ctx)
	if err != nil {
		legacySecret := appConfig.LegacyAppSecrets["installation_secret"]
		if legacySecret == "" {
			return fmt.Errorf("load installation secret for security report adoption: %w", err)
		}
		installationSecret = []byte(legacySecret)
	}
	if err := secreport.AdoptLegacySchema(ctx, db, config.GetAppPaths(configDir, dataDir).Config, appConfig.Server.Security.EncryptionKey, installationSecret); err != nil {
		return fmt.Errorf("adopt legacy security report schema: %w", err)
	}
	fmt.Println(terminal.StatusIcon(true) + " Legacy security report adoption completed")
	return nil
}

func runMaintenanceSecurityAction(ctx context.Context, db *database.AppDatabase, fields []string, configDir, dataDir string) error {
	switch fields[0] {
	case "list":
		return listMaintenanceSecurityReports(ctx, db, fields)
	case "show":
		return showMaintenanceSecurityReport(ctx, db, fields)
	case "export":
		return exportMaintenanceSecurityReport(ctx, db, fields, configDir, dataDir)
	case "update":
		return updateMaintenanceSecurityReport(ctx, db, fields, configDir, dataDir)
	default:
		return fmt.Errorf("unknown security report action %q", fields[0])
	}
}

func listMaintenanceSecurityReports(ctx context.Context, db *database.AppDatabase, fields []string) error {
	status := ""
	if len(fields) != 1 {
		if len(fields) != 3 || fields[1] != "--status" {
			return errors.New("usage: --maintenance security list [--status STATUS]")
		}
		status = fields[2]
	}
	reports, err := secreport.ListReports(ctx, db, status)
	if err != nil {
		return err
	}
	fmt.Printf("%-24s %-12s %-14s %-24s %-20s %s\n", "TRACKING_ID", "STATUS", "SEVERITY", "COMPONENT", "CREATED_AT", "UPDATED_AT")
	for _, report := range reports {
		fmt.Printf("%-24s %-12s %-14s %-24q %-20s %s\n", report.TrackingID, report.Status, report.Severity, report.Component, report.CreatedAt.UTC().Format(time.RFC3339), report.UpdatedAt.UTC().Format(time.RFC3339))
	}
	return nil
}

func showMaintenanceSecurityReport(ctx context.Context, db *database.AppDatabase, fields []string) error {
	if len(fields) != 2 {
		return errors.New("usage: --maintenance security show TRACKING_ID")
	}
	report, err := secreport.GetReportDetails(ctx, db, fields[1])
	if err != nil {
		return err
	}
	fmt.Printf("Tracking ID: %s\nStatus: %s\nSeverity: %s\nComponent: %q\nCreated: %s\nUpdated: %s\nResearcher comment: %q\n", report.TrackingID, report.Status, report.Severity, report.Component, report.CreatedAt.UTC().Format(time.RFC3339), report.UpdatedAt.UTC().Format(time.RFC3339), report.ResearcherComment)
	if report.DisclosureDate.Valid {
		fmt.Printf("Disclosure date: %s\n", report.DisclosureDate.Time.UTC().Format("2006-01-02"))
		return nil
	}
	fmt.Println("Disclosure date: (not set)")
	return nil
}

func exportMaintenanceSecurityReport(ctx context.Context, db *database.AppDatabase, fields []string, configDir, dataDir string) error {
	if len(fields) != 2 && len(fields) != 4 || len(fields) == 4 && fields[2] != "--output" {
		return errors.New("usage: --maintenance security export TRACKING_ID [--output FILE]")
	}
	trackingID := fields[1]
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("load security notification settings: %w", err)
	}
	body, algorithm, err := encryptedSecurityReportBody(ctx, db, trackingID, appConfig, configDir, dataDir)
	if err != nil {
		return err
	}
	if algorithm == secreport.EncryptionMethodAES {
		body, err = buildAESecurityReportExport(ctx, db, trackingID, body, appConfig)
		if err != nil {
			return err
		}
	}
	if err := writeSecurityReportExport(fields, trackingID, body); err != nil {
		return err
	}
	return logSecurityMaintenance(configDir, dataDir, "security.report_exported", trackingID, map[string]interface{}{"body_alg": string(algorithm)})
}

func encryptedSecurityReportBody(ctx context.Context, db *database.AppDatabase, trackingID string, appConfig *config.AppConfig, configDir, dataDir string) ([]byte, secreport.EncryptionMethod, error) {
	previousKey, valid, err := secret.LoadPreviousEncryptionKey(ctx, db, appConfig.Server.Security.EncryptionKey, time.Now().UTC())
	if err != nil {
		return nil, "", err
	}
	if !valid {
		previousKey = ""
	}
	body, algorithm, err := secreport.EncryptedBodyWithKeys(ctx, db, trackingID, appConfig.Server.Security.EncryptionKey, previousKey)
	if err != nil {
		_ = logSecurityMaintenance(configDir, dataDir, "security.decrypt_failed", trackingID, map[string]interface{}{"table": "security_reports"})
		return nil, "", err
	}
	return body, algorithm, nil
}

func buildAESecurityReportExport(ctx context.Context, db *database.AppDatabase, trackingID string, body []byte, appConfig *config.AppConfig) ([]byte, error) {
	report, err := secreport.GetReportDetails(ctx, db, trackingID)
	if err != nil {
		return nil, err
	}
	from := appConfig.Server.Notifications.Email.From
	fromAddr := from.Email
	if fromAddr == "" {
		if fqdn := config.GetFQDN(); fqdn != "" {
			fromAddr = "no-reply@" + fqdn
		}
	}
	fromName := from.Name
	if fromName == "" {
		fromName = appConfig.Server.Branding.Title
	}
	to := appConfig.Server.Contact.Security.Email
	if to == "" {
		to = appConfig.Server.Contact.Admin.Email
	}
	subject := fmt.Sprintf("[Security Report] %s - %s (%s)", report.Severity, report.Component, trackingID)
	warning := "The security report is attached as AES-256-GCM ciphertext. Decrypt it with the configured security.encryption_key. The attachment contains no plaintext fallback."
	filename := "security-report-" + trackingID + ".aesgcm"
	message, err := email.BuildRawAttachmentMessage(fromName, fromAddr, to, subject, warning, filename, "application/octet-stream", body)
	if err != nil {
		return nil, fmt.Errorf("build encrypted report export message: %w", err)
	}
	return message, nil
}

func writeSecurityReportExport(fields []string, trackingID string, body []byte) error {
	output := trackingID + ".asc"
	if len(fields) == 4 {
		output = fields[3]
	}
	if output == "-" {
		_, err := os.Stdout.Write(body)
		return err
	}
	if err := os.WriteFile(output, body, 0600); err != nil {
		return fmt.Errorf("write encrypted report export: %w", err)
	}
	if err := os.Chmod(output, 0600); err != nil {
		return fmt.Errorf("secure encrypted report export: %w", err)
	}
	return nil
}

func updateMaintenanceSecurityReport(ctx context.Context, db *database.AppDatabase, fields []string, configDir, dataDir string) error {
	trackingID, update, err := parseMaintenanceSecurityUpdate(fields)
	if err != nil {
		return err
	}
	result, err := secreport.UpdateReport(ctx, db, trackingID, update, time.Now().UTC())
	if err != nil {
		return err
	}
	if err := logSecurityMaintenance(configDir, dataDir, "security.report_updated", trackingID, map[string]interface{}{"old_status": result.OldStatus, "new_status": result.NewStatus}); err != nil {
		return err
	}
	if result.OldStatus != result.NewStatus || result.CVEAssigned {
		return notifySecurityResearcher(ctx, db, configDir, dataDir, trackingID, result)
	}
	return nil
}

func parseMaintenanceSecurityUpdate(fields []string) (string, secreport.UpdateInput, error) {
	if len(fields) < 2 {
		return "", secreport.UpdateInput{}, errors.New("usage: --maintenance security update TRACKING_ID [--status STATUS] [--comment TEXT] [--disclosure-date YYYY-MM-DD] [--severity LEVEL] [--cve CVE-ID]")
	}
	update := secreport.UpdateInput{}
	for index := 2; index < len(fields); index++ {
		option := fields[index]
		if index+1 >= len(fields) {
			return "", secreport.UpdateInput{}, fmt.Errorf("missing value for %s", option)
		}
		value := fields[index+1]
		next, err := applyMaintenanceSecurityUpdateOption(fields, index, value, &update)
		if err != nil {
			return "", secreport.UpdateInput{}, err
		}
		index = next
	}
	return fields[1], update, nil
}

func applyMaintenanceSecurityUpdateOption(fields []string, index int, value string, update *secreport.UpdateInput) (int, error) {
	option := fields[index]
	switch option {
	case "--status":
		update.Status = &value
	case "--comment":
		end := index + 2
		for end < len(fields) && !strings.HasPrefix(fields[end], "--") {
			end++
		}
		value = strings.Join(fields[index+1:end], " ")
		update.Comment = &value
		return end - 2, nil
	case "--severity":
		update.Severity = &value
	case "--disclosure-date":
		date, err := time.Parse("2006-01-02", value)
		if err != nil {
			return index, fmt.Errorf("invalid disclosure date %q", value)
		}
		update.DisclosureDate = &date
	case "--cve":
		if !secreport.ValidateCVEID(value) {
			return index, maintenanceSecurityExitError{code: 2, err: fmt.Errorf("invalid CVE identifier %q; expected CVE-YYYY-NNNN", value)}
		}
		update.CVEID = &value
	default:
		return index, fmt.Errorf("unknown security update option %q", option)
	}
	return index + 1, nil
}

type maintenanceSecurityExitError struct {
	code int
	err  error
}

func (e maintenanceSecurityExitError) Error() string { return e.err.Error() }
func (e maintenanceSecurityExitError) Unwrap() error { return e.err }

func securityExitCode(err error) int {
	var exitError maintenanceSecurityExitError
	if errors.As(err, &exitError) {
		return exitError.code
	}
	return 1
}

func notifySecurityResearcher(ctx context.Context, db secreport.Store, configDir, dataDir, trackingID string, result *secreport.UpdateResult) error {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("load security notification settings: %w", err)
	}
	contact, found, err := securityResearcherContact(ctx, db, appConfig, configDir, dataDir, trackingID)
	if err != nil || !found {
		return err
	}
	notifier, available := securityResearcherNotifier(appConfig, configDir, dataDir)
	if !available {
		return nil
	}
	locale := contact.Language
	if _, ok := i18n.LocaleInfoFor(locale); !ok {
		locale = i18n.DefaultLocale
	}
	vars := securityResearcherStatusVariables(locale, appConfig, trackingID, result)
	if err := notifier.Send("security_report_status", contact.Email, vars); err != nil {
		return fmt.Errorf("send security report status notice: %w", err)
	}
	return nil
}

func securityResearcherContact(ctx context.Context, db secreport.Store, appConfig *config.AppConfig, configDir, dataDir, trackingID string) (*secreport.ContactDetails, bool, error) {
	previousKey, valid, err := secret.LoadPreviousEncryptionKey(ctx, db, appConfig.Server.Security.EncryptionKey, time.Now().UTC())
	if err != nil {
		return nil, false, fmt.Errorf("load previous security encryption key: %w", err)
	}
	if !valid {
		previousKey = ""
	}
	contact, err := secreport.GetContactWithPrevious(ctx, db, trackingID, appConfig.Server.Security.EncryptionKey, previousKey)
	if err != nil {
		if strings.Contains(err.Error(), "has no contact details") {
			return nil, false, nil
		}
		logErr := logSecurityMaintenance(configDir, dataDir, "security.decrypt_failed", trackingID, map[string]interface{}{"table": "security_reports", "column": "contact_enc"})
		if logErr != nil {
			return nil, false, fmt.Errorf("decrypt researcher contact: %v; record audit failure: %w", err, logErr)
		}
		return nil, false, fmt.Errorf("decrypt researcher contact: %w", err)
	}
	if contact.Email == "" {
		return nil, false, nil
	}
	return contact, true, nil
}

func securityResearcherNotifier(appConfig *config.AppConfig, configDir, dataDir string) (*email.EmailService, bool) {
	notifier := email.NewEmailServiceAt(appConfig, config.GetAppPaths(configDir, dataDir).Config)
	host, port, tlsMode, warnings := email.ResolveSMTPSettings(appConfig.Server.Notifications.Email.SMTP.Host, appConfig.Server.Notifications.Email.SMTP.Port, appConfig.Server.Notifications.Email.SMTP.TLS)
	for _, warning := range warnings {
		fmt.Fprintln(os.Stderr, "WARN:", warning)
	}
	if host == "" {
		host, port = email.AutodetectSMTP(email.SMTPAutodetectHosts(config.GetFQDN()), nil)
	}
	if host == "" || email.TestSMTPConfigMode(host, port, tlsMode) != nil {
		return nil, false
	}
	notifier.SetRuntimeSMTP(host, port)
	notifier.SetTransportAvailable(true)
	return notifier, true
}

func securityResearcherStatusVariables(locale string, appConfig *config.AppConfig, trackingID string, result *secreport.UpdateResult) map[string]string {
	variables := map[string]string{
		"tracking_id":       trackingID,
		"status":            result.NewStatus,
		"status_subject":    i18n.TranslateFormat(locale, "email.security_report_status.subject", "app_name", appConfig.Server.Branding.Title),
		"status_message":    i18n.Translate(locale, "email.security_report_status.message"),
		"tracking_id_label": i18n.Translate(locale, "email.security_report_status.tracking_id"),
		"status_label":      i18n.Translate(locale, "email.security_report_status.status"),
	}
	if result.CVEID != "" {
		variables["cve_line"] = i18n.TranslateFormat(locale, "email.security_report_status.cve", "cve_id", result.CVEID)
	}
	return variables
}

func logSecurityMaintenance(configDir, dataDir, event, trackingID string, details map[string]interface{}) error {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("load config for security audit event: %w", err)
	}
	logger, err := logging.NewAppLogger(appConfig)
	if err != nil {
		return fmt.Errorf("open security audit log: %w", err)
	}
	defer logger.Close()
	details["tracking_id"] = trackingID
	logger.Security(event, "", details)
	return nil
}
