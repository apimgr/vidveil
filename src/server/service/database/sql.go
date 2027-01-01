// SPDX-License-Identifier: MIT
// AI.md PART 10: PostgreSQL, MySQL/MariaDB, and MSSQL drivers.
package database

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/apimgr/vidveil/src/common/connectionurl"
	mysql "github.com/go-sql-driver/mysql"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

var mysqlTLSMu sync.Mutex
var mysqlTLSConfigs = make(map[string]struct{})

func openSQL(cfg DatabaseConfig, selected Driver) (*sql.DB, error) {
	driverName, dsn, err := sqlConnection(selected, cfg)
	if err != nil {
		return nil, err
	}
	if selected == DriverMSSQL {
		connectionConfig, err := parseMSSQLConnectionConfig(dsn, cfg)
		if err != nil {
			return nil, fmt.Errorf("open %s database: %w", selected, err)
		}
		connector := mssql.NewConnectorConfig(connectionConfig)
		return sql.OpenDB(mappedSQLConnector{driver: connector.Driver(), connector: connector, dsn: dsn, typeID: selected}), nil
	}
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s database: %w", selected, err)
	}
	driver := db.Driver()
	if err := db.Close(); err != nil {
		return nil, fmt.Errorf("close %s driver handle: %w", selected, err)
	}
	return sql.OpenDB(mappedSQLConnector{driver: driver, dsn: dsn, typeID: selected}), nil
}

func parseMSSQLConnectionConfig(dsn string, cfg DatabaseConfig) (msdsn.Config, error) {
	connectionConfig, err := msdsn.Parse(dsn)
	if err != nil {
		return msdsn.Config{}, err
	}
	if connectionConfig.TLSConfig != nil && connectionConfig.TLSConfig.MinVersion < tls.VersionTLS12 {
		connectionConfig.TLSConfig = connectionConfig.TLSConfig.Clone()
		connectionConfig.TLSConfig.MinVersion = tls.VersionTLS12
	}
	if cfg.SSLCert == "" && cfg.SSLKey == "" {
		return connectionConfig, nil
	}
	if cfg.SSLCert == "" || cfg.SSLKey == "" {
		return msdsn.Config{}, fmt.Errorf("db.tls.cert and db.tls.key must be configured together")
	}
	if connectionConfig.TLSConfig == nil {
		return msdsn.Config{}, fmt.Errorf("db.tls.cert and db.tls.key require TLS to be enabled")
	}
	certificate, err := tls.LoadX509KeyPair(cfg.SSLCert, cfg.SSLKey)
	if err != nil {
		return msdsn.Config{}, fmt.Errorf("load database client certificate: %w", err)
	}
	connectionConfig.TLSConfig = connectionConfig.TLSConfig.Clone()
	connectionConfig.TLSConfig.Certificates = append(connectionConfig.TLSConfig.Certificates, certificate)
	return connectionConfig, nil
}

func sqlConnection(selected Driver, cfg DatabaseConfig) (string, string, error) {
	if err := validateSQLTLSOptions(selected, cfg); err != nil {
		return "", "", err
	}
	switch selected {
	case DriverPostgres:
		return "pgx", postgresDSN(cfg), nil
	case DriverMySQL:
		dsn, err := mysqlDSN(cfg)
		return "mysql", dsn, err
	case DriverMSSQL:
		return "sqlserver", mssqlDSN(cfg), nil
	default:
		return "", "", fmt.Errorf("unsupported SQL database driver: %s", selected)
	}
}

func validateSQLTLSOptions(selected Driver, cfg DatabaseConfig) error {
	mode := strings.ToLower(strings.TrimSpace(cfg.SSLMode))
	caConfigured := strings.TrimSpace(cfg.SSLCA) != ""
	var err error
	if strings.Contains(cfg.URL, "://") {
		mode, caConfigured, err = sqlTLSSettingsFromURL(selected, cfg, mode, caConfigured)
	} else if cfg.URL != "" {
		mode, caConfigured = sqlTLSSettingsFromNativeDSN(selected, cfg.URL, mode, caConfigured)
	}
	if err != nil {
		return err
	}
	if strings.EqualFold(mode, "disable") {
		if caConfigured {
			return fmt.Errorf("db.tls.mode disable cannot be combined with db.tls.ca")
		}
		if cfg.SSLCert != "" || cfg.SSLKey != "" {
			return fmt.Errorf("db.tls.mode disable cannot be combined with db.tls.cert or db.tls.key")
		}
	}
	return nil
}

func sqlTLSSettingsFromURL(selected Driver, cfg DatabaseConfig, mode string, caConfigured bool) (string, bool, error) {
	parsed, err := url.Parse(connectionurl.NormalizeUserInfo(cfg.URL))
	if err != nil {
		return mode, caConfigured, nil
	}
	query := parsed.Query()
	switch selected {
	case DriverPostgres:
		if query.Has("sslmode") {
			mode = strings.ToLower(query.Get("sslmode"))
		}
		caConfigured = caConfigured || query.Get("sslrootcert") != ""
	case DriverMySQL:
		key := "tls"
		if !query.Has(key) {
			key = "ssl"
		}
		if query.Has(key) {
			mode, err = normalizeMySQLTLSMode(key, query.Get(key))
		}
	case DriverMSSQL:
		if query.Has("encrypt") {
			mode = "require"
			if strings.EqualFold(query.Get("encrypt"), "disable") {
				mode = "disable"
			}
		}
		caConfigured = caConfigured || query.Get("certificate") != ""
	}
	return mode, caConfigured, err
}

func sqlTLSSettingsFromNativeDSN(selected Driver, dsn, mode string, caConfigured bool) (string, bool) {
	lower := strings.ToLower(dsn)
	switch selected {
	case DriverPostgres:
		if match := regexp.MustCompile(`(?i)(?:^|\s)sslmode\s*=\s*([^\s]+)`).FindStringSubmatch(dsn); len(match) == 2 {
			mode = strings.ToLower(match[1])
		}
		caConfigured = caConfigured || regexp.MustCompile(`(?i)(?:^|\s)sslrootcert\s*=`).MatchString(dsn)
	case DriverMSSQL:
		if regexp.MustCompile(`(?i)(?:^|[;&])encrypt\s*=\s*(?:false|no|0|disable)`).MatchString(lower) {
			mode = "disable"
		} else if regexp.MustCompile(`(?i)(?:^|[;&])encrypt\s*=`).MatchString(lower) {
			mode = "require"
		}
		caConfigured = caConfigured || regexp.MustCompile(`(?i)(?:^|[;&])certificate\s*=`).MatchString(lower)
	}
	return mode, caConfigured
}

func postgresDSN(cfg DatabaseConfig) string {
	if strings.TrimSpace(cfg.URL) != "" {
		return postgresURLDSN(cfg)
	}
	return postgresHostDSN(cfg)
}

func postgresURLDSN(cfg DatabaseConfig) string {
	rawURL := connectionurl.NormalizeUserInfo(cfg.URL)
	if parsed, err := url.Parse(rawURL); err == nil && parsed.Scheme != "" {
		query := parsed.Query()
		if query.Get("sslmode") == "" {
			mode := cfg.SSLMode
			if mode == "" {
				mode = "disable"
				if query.Get("sslrootcert") != "" || cfg.SSLCA != "" {
					mode = "verify-full"
				}
			}
			query.Set("sslmode", normalizePostgresTLSMode(mode))
		} else {
			query.Set("sslmode", normalizePostgresTLSMode(query.Get("sslmode")))
		}
		if cfg.SSLCA != "" && query.Get("sslrootcert") == "" {
			query.Set("sslrootcert", cfg.SSLCA)
		}
		if cfg.SSLCert != "" && query.Get("sslcert") == "" {
			query.Set("sslcert", cfg.SSLCert)
		}
		if cfg.SSLKey != "" && query.Get("sslkey") == "" {
			query.Set("sslkey", cfg.SSLKey)
		}
		parsed.RawQuery = query.Encode()
		return parsed.String()
	}
	return appendPostgresSSLSettings(rawURL, cfg)
}

func postgresHostDSN(cfg DatabaseConfig) string {
	connection := &url.URL{Scheme: "postgresql"}
	query := connection.Query()
	if strings.HasPrefix(strings.ToLower(cfg.Host), "unix://") {
		socket, err := url.Parse(cfg.Host)
		if err == nil && filepath.IsAbs(socket.Path) {
			query.Set("host", socket.Path)
		} else {
			query.Set("host", cfg.Host)
		}
		query.Set("port", defaultDatabasePort(cfg.Port, "5432"))
		query.Set("dbname", defaultDatabaseName(cfg.Name))
		if cfg.Username != "" {
			query.Set("user", cfg.Username)
		}
		if cfg.Password != "" {
			query.Set("password", cfg.Password)
		}
	} else {
		connection.Host = net.JoinHostPort(defaultDatabaseHost(cfg.Host), defaultDatabasePort(cfg.Port, "5432"))
		connection.Path = "/" + defaultDatabaseName(cfg.Name)
		if cfg.Username != "" || cfg.Password != "" {
			connection.User = url.UserPassword(cfg.Username, cfg.Password)
		}
	}
	mode := cfg.SSLMode
	if mode == "" {
		mode = "disable"
		if cfg.SSLCA != "" {
			mode = "verify-full"
		}
	}
	query.Set("sslmode", normalizePostgresTLSMode(mode))
	if cfg.SSLCA != "" {
		query.Set("sslrootcert", cfg.SSLCA)
	}
	if cfg.SSLCert != "" {
		query.Set("sslcert", cfg.SSLCert)
	}
	if cfg.SSLKey != "" {
		query.Set("sslkey", cfg.SSLKey)
	}
	connection.RawQuery = query.Encode()
	return connection.String()
}

func mysqlDSN(cfg DatabaseConfig) (string, error) {
	settings, err := newMySQLConfig(cfg)
	if err != nil {
		return "", err
	}
	queryTLSMode, err := applyMySQLURL(settings, cfg.URL)
	if err != nil {
		return "", err
	}
	if queryTLSMode != "" {
		cfg.SSLMode = queryTLSMode
	}
	if err := applyMySQLTLS(settings, cfg); err != nil {
		return "", err
	}
	return settings.FormatDSN(), nil
}

func newMySQLConfig(cfg DatabaseConfig) (*mysql.Config, error) {
	settings := mysql.NewConfig()
	settings.User = cfg.Username
	settings.Passwd = cfg.Password
	settings.Net = "tcp"
	settings.Addr = net.JoinHostPort(defaultDatabaseHost(cfg.Host), defaultDatabasePort(cfg.Port, "3306"))
	settings.DBName = defaultDatabaseName(cfg.Name)
	settings.ParseTime = true
	if strings.HasPrefix(strings.ToLower(cfg.Host), "unix://") {
		socket, err := url.Parse(cfg.Host)
		if err != nil || !filepath.IsAbs(socket.Path) {
			return nil, fmt.Errorf("MySQL Unix socket host must contain an absolute socket path")
		}
		settings.Net = "unix"
		settings.Addr = socket.Path
	}
	return settings, nil
}

func applyMySQLURL(settings *mysql.Config, rawURL string) (string, error) {
	if rawURL == "" {
		return "", nil
	}
	parsed, err := url.Parse(connectionurl.NormalizeUserInfo(rawURL))
	if err != nil || parsed.Host == "" || (strings.ToLower(parsed.Scheme) != "mysql" && strings.ToLower(parsed.Scheme) != "mariadb") {
		return "", fmt.Errorf("invalid MySQL connection URL")
	}
	settings.Addr = parsed.Host
	settings.DBName = strings.TrimPrefix(parsed.Path, "/")
	settings.User = ""
	settings.Passwd = ""
	if parsed.User != nil {
		settings.User = parsed.User.Username()
		settings.Passwd, _ = parsed.User.Password()
	}
	queryTLSKey, queryTLSMode := "", ""
	for key, values := range parsed.Query() {
		if len(values) == 0 {
			continue
		}
		if strings.EqualFold(key, "tls") || strings.EqualFold(key, "ssl") {
			if queryTLSKey != "" {
				return "", fmt.Errorf("multiple MySQL TLS URL options")
			}
			queryTLSKey, queryTLSMode = strings.ToLower(key), values[len(values)-1]
			continue
		}
		if settings.Params == nil {
			settings.Params = make(map[string]string)
		}
		settings.Params[key] = values[len(values)-1]
	}
	if queryTLSKey == "" {
		return "", nil
	}
	return normalizeMySQLTLSMode(queryTLSKey, queryTLSMode)
}

func applyMySQLTLS(settings *mysql.Config, cfg DatabaseConfig) error {
	mode := cfg.SSLMode
	if mode == "" && cfg.SSLCA != "" {
		mode = "verify-full"
	}
	if mode == "" {
		return nil
	}
	tlsName, err := registerMySQLTLS(cfg, settings.Addr, mode)
	if err != nil {
		return err
	}
	settings.TLSConfig = tlsName
	return nil
}

func normalizeMySQLTLSMode(key, mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "true", "required", "require":
		return "require", nil
	case "false", "disabled", "disable", "off":
		return "disable", nil
	case "optional":
		if key == "ssl" {
			return "prefer", nil
		}
	case "preferred":
		return "prefer", nil
	case "skip-verify":
		if key == "tls" {
			return "skip-verify", nil
		}
	default:
		return "", fmt.Errorf("invalid MySQL TLS option")
	}
	return "", fmt.Errorf("invalid MySQL TLS option")
}

func registerMySQLTLS(cfg DatabaseConfig, address, mode string) (string, error) {
	setting, tlsConfig, err := mysqlTLSConfig(cfg, address, mode)
	if err != nil || tlsConfig == nil {
		return setting, err
	}
	key := fmt.Sprintf("vidveil-%x", sha256.Sum256([]byte(mode+"\x00"+address+"\x00"+cfg.SSLCA+"\x00"+cfg.SSLCert+"\x00"+cfg.SSLKey)))
	mysqlTLSMu.Lock()
	defer mysqlTLSMu.Unlock()
	if _, loaded := mysqlTLSConfigs[key]; loaded {
		return key, nil
	}
	if err := mysql.RegisterTLSConfig(key, tlsConfig); err != nil {
		return "", fmt.Errorf("register database TLS configuration: %w", err)
	}
	mysqlTLSConfigs[key] = struct{}{}
	return key, nil
}

func mysqlTLSConfig(cfg DatabaseConfig, address, mode string) (string, *tls.Config, error) {
	if setting, handled, err := mysqlTLSModeSetting(cfg, mode); handled {
		return setting, nil, err
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if err := setMySQLTLSRootCAs(cfg, tlsConfig); err != nil {
		return "", nil, err
	}
	if err := setMySQLTLSClientCertificate(cfg, tlsConfig); err != nil {
		return "", nil, err
	}
	if mode == "verify-ca" {
		if err := setMySQLTLSVerifyCA(tlsConfig); err != nil {
			return "", nil, err
		}
	}
	return "", tlsConfig, nil
}

func mysqlTLSModeSetting(cfg DatabaseConfig, mode string) (string, bool, error) {
	switch mode {
	case "disable":
		if cfg.SSLCA != "" {
			return "", true, fmt.Errorf("db.tls.ca cannot be used when db.tls.mode is disable")
		}
		return "false", true, nil
	case "prefer":
		return "preferred", true, nil
	case "require", "skip-verify":
		return "skip-verify", true, nil
	default:
		return "", false, nil
	}
}

func setMySQLTLSRootCAs(cfg DatabaseConfig, tlsConfig *tls.Config) error {
	if cfg.SSLCA == "" {
		return nil
	}
	pem, err := os.ReadFile(cfg.SSLCA)
	if err != nil {
		return fmt.Errorf("read database CA certificate: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return fmt.Errorf("database CA file contains no certificates")
	}
	tlsConfig.RootCAs = roots
	return nil
}

func setMySQLTLSClientCertificate(cfg DatabaseConfig, tlsConfig *tls.Config) error {
	if cfg.SSLCert == "" && cfg.SSLKey == "" {
		return nil
	}
	if cfg.SSLCert == "" || cfg.SSLKey == "" {
		return fmt.Errorf("db.tls.cert and db.tls.key must be configured together")
	}
	certificate, err := tls.LoadX509KeyPair(cfg.SSLCert, cfg.SSLKey)
	if err != nil {
		return fmt.Errorf("load database client certificate: %w", err)
	}
	tlsConfig.Certificates = []tls.Certificate{certificate}
	return nil
}

func setMySQLTLSVerifyCA(tlsConfig *tls.Config) error {
	if tlsConfig.RootCAs == nil {
		return fmt.Errorf("db.tls.mode verify-ca requires db.tls.ca")
	}
	// InsecureSkipVerify disables hostname checking only; VerifyConnection
	// still validates the full certificate chain against the configured CA.
	tlsConfig.InsecureSkipVerify = true
	tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
		intermediates := x509.NewCertPool()
		for _, certificate := range state.PeerCertificates[1:] {
			intermediates.AddCert(certificate)
		}
		_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{
			Roots: tlsConfig.RootCAs, Intermediates: intermediates,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
		return err
	}
	return nil
}

func mssqlDSN(cfg DatabaseConfig) string {
	if cfg.URL != "" {
		return mssqlURLDSN(cfg)
	}
	return mssqlFieldsDSN(cfg)
}

func mssqlURLDSN(cfg DatabaseConfig) string {
	connection := connectionurl.NormalizeUserInfo(cfg.URL)
	if strings.Contains(connection, "://") {
		if parsed, err := url.Parse(connection); err == nil {
			return mssqlURLQueryDSN(parsed, cfg)
		}
	}
	return mssqlNativeDSN(connection, cfg)
}

func mssqlURLQueryDSN(parsed *url.URL, cfg DatabaseConfig) string {
	query := parsed.Query()
	if query.Get("encrypt") == "" {
		mode := mssqlConfiguredTLSMode(cfg)
		query.Set("encrypt", mssqlEncryptMode(mode))
		switch mode {
		case "require":
			query.Set("TrustServerCertificate", "true")
		case "verify-ca", "verify-full":
			query.Set("TrustServerCertificate", "false")
		}
	} else if query.Get("TrustServerCertificate") == "" && strings.EqualFold(query.Get("encrypt"), "true") {
		mode := mssqlConfiguredTLSMode(cfg)
		query.Set("TrustServerCertificate", strconv.FormatBool(mode != "verify-full" && mode != "verify-ca"))
	}
	if cfg.SSLCA != "" && query.Get("certificate") == "" {
		query.Set("certificate", cfg.SSLCA)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func mssqlNativeDSN(connection string, cfg DatabaseConfig) string {
	mode := mssqlConfiguredTLSMode(cfg)
	if strings.Contains(strings.ToLower(connection), "encrypt=") {
		connection = appendMSSQLCertificate(connection, cfg.SSLCA)
		return appendMSSQLTrustServerCertificate(connection, mode)
	}
	connection += ";Encrypt=" + mssqlEncryptMode(mode)
	connection = appendMSSQLCertificate(connection, cfg.SSLCA)
	return appendMSSQLTrustServerCertificate(connection, mode)
}

func mssqlFieldsDSN(cfg DatabaseConfig) string {
	connection := &url.URL{Scheme: "sqlserver", Host: net.JoinHostPort(defaultDatabaseHost(cfg.Host), defaultDatabasePort(cfg.Port, "1433"))}
	if cfg.Username != "" || cfg.Password != "" {
		connection.User = url.UserPassword(cfg.Username, cfg.Password)
	}
	query := connection.Query()
	query.Set("database", defaultDatabaseName(cfg.Name))
	mode := mssqlConfiguredTLSMode(cfg)
	query.Set("encrypt", mssqlEncryptMode(mode))
	switch mode {
	case "require":
		query.Set("TrustServerCertificate", "true")
	case "verify-full":
		query.Set("TrustServerCertificate", "false")
	}
	if cfg.SSLCA != "" {
		query.Set("certificate", cfg.SSLCA)
	}
	connection.RawQuery = query.Encode()
	return connection.String()
}

func mssqlConfiguredTLSMode(cfg DatabaseConfig) string {
	if mode := strings.ToLower(strings.TrimSpace(cfg.SSLMode)); mode != "" {
		return mode
	}
	if cfg.SSLCA != "" {
		return "verify-full"
	}
	if cfg.SSLCert != "" || cfg.SSLKey != "" {
		return "require"
	}
	return "disable"
}

func appendMSSQLCertificate(connection, certificate string) string {
	if strings.TrimSpace(certificate) == "" || regexp.MustCompile(`(?i)(?:^|[;&])certificate\s*=`).MatchString(connection) {
		return connection
	}
	quoted := `"` + strings.ReplaceAll(certificate, `"`, `""`) + `"`
	return connection + ";certificate=" + quoted
}

func mssqlEncryptMode(mode string) string {
	if strings.EqualFold(mode, "disable") {
		return "disable"
	}
	return "true"
}

func appendMSSQLTrustServerCertificate(connection, mode string) string {
	if regexp.MustCompile(`(?i)(?:^|[;&])trustservercertificate\s*=`).MatchString(connection) {
		return connection
	}
	if strings.EqualFold(strings.TrimSpace(mode), "verify-full") {
		return connection + ";TrustServerCertificate=false"
	}
	if regexp.MustCompile(`(?i)(?:^|[;&])encrypt\s*=\s*(?:true|yes|1)`).MatchString(connection) {
		return connection + ";TrustServerCertificate=true"
	}
	return connection
}

func appendPostgresSSLSettings(connection string, cfg DatabaseConfig) string {
	values := map[string]string{}
	mode := cfg.SSLMode
	if mode == "" {
		mode = "disable"
		if cfg.SSLCA != "" || regexp.MustCompile(`(?i)(?:^|\s)sslrootcert\s*=`).MatchString(connection) {
			mode = "verify-full"
		}
	}
	for key, value := range map[string]string{"sslmode": normalizePostgresTLSMode(mode), "sslrootcert": cfg.SSLCA, "sslcert": cfg.SSLCert, "sslkey": cfg.SSLKey} {
		if value != "" && !regexp.MustCompile(`(?i)(?:^|\s)`+key+`\s*=`).MatchString(connection) {
			values[key] = value
		}
	}
	var additions []string
	for _, key := range []string{"sslmode", "sslrootcert", "sslcert", "sslkey"} {
		if value := values[key]; value != "" {
			additions = append(additions, key+"='"+strings.ReplaceAll(strings.ReplaceAll(value, "\\", "\\\\"), "'", "\\'")+"'")
		}
	}
	if len(additions) == 0 {
		return connection
	}
	return strings.TrimSpace(connection + " " + strings.Join(additions, " "))
}

func normalizePostgresTLSMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "allow") {
		return "prefer"
	}
	return strings.ToLower(strings.TrimSpace(mode))
}

func defaultDatabaseHost(host string) string {
	if strings.TrimSpace(host) == "" {
		return "localhost"
	}
	return host
}

func defaultDatabasePort(port, fallback string) string {
	port = strings.TrimSpace(port)
	if port == "" {
		return fallback
	}
	if number, err := strconv.Atoi(port); err != nil || number < 1 || number > 65535 {
		return fallback
	}
	return port
}

func defaultDatabaseName(name string) string {
	if strings.TrimSpace(name) == "" {
		return "vidveil"
	}
	return name
}

var (
	createTablePattern = regexp.MustCompile(`(?is)^\s*CREATE\s+TABLE\s+IF\s+NOT\s+EXISTS\s+((?:dbo\.)?[A-Za-z_][A-Za-z0-9_]*)\s*(\(.*\))\s*;?\s*$`)
	createIndexPattern = regexp.MustCompile(`(?is)^\s*CREATE\s+(UNIQUE\s+)?INDEX\s+IF\s+NOT\s+EXISTS\s+([A-Za-z_][A-Za-z0-9_]*)\s+ON\s+((?:dbo\.)?[A-Za-z_][A-Za-z0-9_]*)\s*(\(.*\))\s*(WHERE\s+.+)?;?\s*$`)
	mysqlIndexPattern  = regexp.MustCompile(`(?is)^\s*CREATE\s+(UNIQUE\s+)?INDEX\s+IF\s+NOT\s+EXISTS\s+([A-Za-z_][A-Za-z0-9_]*)\s+ON\s+([A-Za-z_][A-Za-z0-9_]*)\s*(\(.*\))\s*(?:WHERE\s+.+)?;?\s*$`)
	addColumnPattern   = regexp.MustCompile(`(?is)^\s*ALTER\s+TABLE\s+((?:dbo\.)?[A-Za-z_][A-Za-z0-9_]*)\s+ADD\s+COLUMN\s+["'` + "`" + `]?([A-Za-z_][A-Za-z0-9_]*)["'` + "`" + `]?\s+(.+?)\s*;?\s*$`)
)

func translateSQLDialect(query string, databaseDriver Driver) string {
	if databaseDriver == DriverSQLite || databaseDriver == DriverLibSQL {
		return query
	}
	query = translateSQLTimestamps(query, databaseDriver)
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "CREATE TABLE") || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "ALTER TABLE") {
		query = translateSQLTypes(query, databaseDriver)
	}
	switch databaseDriver {
	case DriverPostgres:
		query = strings.ReplaceAll(query, "INTEGER PRIMARY KEY AUTOINCREMENT", "BIGSERIAL PRIMARY KEY")
		query = strings.ReplaceAll(query, "INTEGER PRIMARY KEY AUTOINCREMENT", "BIGSERIAL PRIMARY KEY")
		query = translatePostgresIgnore(query)
	case DriverMySQL:
		query = strings.ReplaceAll(query, "INTEGER PRIMARY KEY AUTOINCREMENT", "BIGINT AUTO_INCREMENT PRIMARY KEY")
		query = strings.ReplaceAll(query, "\"", "`")
		if match := mysqlIndexPattern.FindStringSubmatch(query); len(match) == 5 {
			unique := ""
			if strings.TrimSpace(match[1]) != "" {
				unique = "UNIQUE "
			}
			query = "CREATE " + unique + "INDEX " + match[2] + " ON " + match[3] + " " + match[4]
		}
		query = translateMySQLUpsert(query)
	case DriverMSSQL:
		if match := createTablePattern.FindStringSubmatch(query); len(match) == 3 {
			query = "IF OBJECT_ID(N'" + match[1] + "', N'U') IS NULL CREATE TABLE " + match[1] + " " + match[2]
		}
		if match := createIndexPattern.FindStringSubmatch(query); len(match) == 6 {
			unique := ""
			if strings.TrimSpace(match[1]) != "" {
				unique = "UNIQUE "
			}
			query = "IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = N'" + match[2] + "' AND object_id = OBJECT_ID(N'" + match[3] + "')) CREATE " + unique + "INDEX " + match[2] + " ON " + match[3] + " " + match[4]
			if match[5] != "" {
				query += " " + match[5]
			}
		}
		if match := addColumnPattern.FindStringSubmatch(query); len(match) == 4 {
			query = "IF COL_LENGTH(N'" + match[1] + "', N'" + match[2] + "') IS NULL ALTER TABLE " + match[1] + " ADD " + match[2] + " " + match[3]
		}
		query = translateMSSQLIgnore(query)
		query = translateMSSQLUpsert(query)
	}
	return query
}

func translateMySQLUpsert(query string) string {
	query = regexp.MustCompile(`(?i)\bINSERT\s+OR\s+IGNORE\s+INTO\b`).ReplaceAllString(query, "INSERT IGNORE INTO")
	ignore := regexp.MustCompile(`(?is)\bON\s+CONFLICT\s*\(([^)]*)\)\s*DO\s+NOTHING\s*;?\s*$`)
	if match := ignore.FindStringSubmatch(query); len(match) == 2 {
		keys := splitSQLList(match[1])
		if len(keys) > 0 {
			key := strings.TrimSpace(keys[0])
			query = ignore.ReplaceAllString(query, "ON DUPLICATE KEY UPDATE "+key+" = "+key)
		}
	}
	upsert := regexp.MustCompile(`(?is)\bON\s+CONFLICT\s*\([^)]*\)\s*DO\s+UPDATE\s+SET\s+(.+)$`)
	match := upsert.FindStringSubmatch(query)
	if len(match) != 2 {
		return query
	}
	assignments := regexp.MustCompile(`(?i)excluded\.([a-z_][a-z0-9_]*)`).ReplaceAllString(match[1], "VALUES($1)")
	return upsert.ReplaceAllString(query, "ON DUPLICATE KEY UPDATE "+assignments)
}

func translatePostgresIgnore(query string) string {
	if !regexp.MustCompile(`(?i)^\s*INSERT\s+OR\s+IGNORE\s+INTO\b`).MatchString(query) {
		return query
	}
	query = regexp.MustCompile(`(?i)\bINSERT\s+OR\s+IGNORE\s+INTO\b`).ReplaceAllString(query, "INSERT INTO")
	return strings.TrimRight(strings.TrimSpace(query), ";") + " ON CONFLICT DO NOTHING"
}

func translateMSSQLIgnore(query string) string {
	if !regexp.MustCompile(`(?i)^\s*INSERT\s+OR\s+IGNORE\s+INTO\b`).MatchString(query) {
		return query
	}
	query = regexp.MustCompile(`(?i)\bINSERT\s+OR\s+IGNORE\s+INTO\b`).ReplaceAllString(query, "INSERT INTO")
	return "BEGIN TRY " + strings.TrimSpace(strings.TrimRight(query, ";")) + " END TRY BEGIN CATCH IF ERROR_NUMBER() NOT IN (2601, 2627) THROW; END CATCH"
}

func translateMSSQLUpsert(query string) string {
	insert := regexp.MustCompile(`(?is)^\s*INSERT\s+INTO\s+((?:dbo\.)?[a-z_][a-z0-9_]*)\s*\(([^)]*)\)\s*VALUES\s*\((.*)\)\s*ON\s+CONFLICT\s*\(([^)]*)\)\s*DO\s+UPDATE\s+SET\s+(.+?)\s*;?\s*$`)
	match := insert.FindStringSubmatch(query)
	if len(match) != 6 {
		return query
	}
	table, columns, values, keys, assignments := match[1], splitSQLList(match[2]), splitSQLList(match[3]), splitSQLList(match[4]), splitSQLList(match[5])
	if len(columns) != len(values) || len(keys) == 0 {
		return query
	}
	conditions := make([]string, 0, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		conditions = append(conditions, "target."+key+" = source."+key)
	}
	updates := make([]string, 0, len(assignments))
	for _, assignment := range assignments {
		parts := strings.SplitN(assignment, "=", 2)
		if len(parts) != 2 {
			return query
		}
		column := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(parts[0]), "excluded."))
		value := regexp.MustCompile(`(?i)excluded\.([a-z_][a-z0-9_]*)`).ReplaceAllString(strings.TrimSpace(parts[1]), "\x00SOURCE:$1")
		value = regexp.MustCompile(`(?i)\b(?:dbo\.)?[a-z_][a-z0-9_]*\.([a-z_][a-z0-9_]*)`).ReplaceAllString(value, "target.$1")
		value = strings.ReplaceAll(value, "\x00SOURCE:", "source.")
		updates = append(updates, "target."+column+" = "+value)
	}
	quotedColumns := make([]string, len(columns))
	insertValues := make([]string, len(columns))
	for index, column := range columns {
		quotedColumns[index] = strings.TrimSpace(column)
		insertValues[index] = "source." + quotedColumns[index]
	}
	return "MERGE INTO " + table + " AS target USING (VALUES (" + strings.Join(values, ",") + ")) AS source (" + strings.Join(quotedColumns, ",") + ") ON " + strings.Join(conditions, " AND ") + " WHEN MATCHED THEN UPDATE SET " + strings.Join(updates, ",") + " WHEN NOT MATCHED THEN INSERT (" + strings.Join(quotedColumns, ",") + ") VALUES (" + strings.Join(insertValues, ",") + ");"
}

func splitSQLList(value string) []string {
	var items []string
	start := 0
	depth := 0
	quote := byte(0)
	for index := 0; index < len(value); index++ {
		character := value[index]
		if quote != 0 {
			if character == quote {
				if index+1 < len(value) && value[index+1] == quote {
					index++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch character {
		case '\'', '"', '`':
			quote = character
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				items = append(items, strings.TrimSpace(value[start:index]))
				start = index + 1
			}
		}
	}
	return append(items, strings.TrimSpace(value[start:]))
}

func translateSQLTimestamps(query string, databaseDriver Driver) string {
	var now, old, column string
	switch databaseDriver {
	case DriverPostgres:
		now = "EXTRACT(EPOCH FROM NOW())::BIGINT"
		old = "EXTRACT(EPOCH FROM (NOW() - INTERVAL '30 days'))::BIGINT"
		column = "EXTRACT(EPOCH FROM CAST($1 AS TIMESTAMPTZ))::BIGINT"
	case DriverMySQL:
		now = "UNIX_TIMESTAMP()"
		old = "UNIX_TIMESTAMP(NOW() - INTERVAL 30 DAY)"
		column = "UNIX_TIMESTAMP($1)"
	case DriverMSSQL:
		now = "DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME())"
		old = "DATEDIFF_BIG(SECOND, '1970-01-01', DATEADD(DAY, -30, SYSUTCDATETIME()))"
		column = "DATEDIFF_BIG(SECOND, '1970-01-01', TRY_CONVERT(datetime2, $1))"
	default:
		return query
	}
	query = regexp.MustCompile(`(?i)strftime\s*\(\s*'%s'\s*,\s*'now'\s*,\s*'-30\s+days'\s*\)`).ReplaceAllString(query, old)
	query = regexp.MustCompile(`(?i)strftime\s*\(\s*'%s'\s*,\s*'now'\s*\)`).ReplaceAllString(query, now)
	columnPattern := regexp.MustCompile(`(?i)strftime\s*\(\s*'%s'\s*,\s*(["'` + "`" + `]?[a-z_][a-z0-9_]*["'` + "`" + `]?)\s*\)`)
	query = columnPattern.ReplaceAllString(query, strings.ReplaceAll(column, "$1", "$1"))
	datetimePattern := regexp.MustCompile(`(?i)datetime\s*\(\s*'now'\s*,\s*'\+30\s+minutes'\s*\)`)
	switch databaseDriver {
	case DriverPostgres:
		query = datetimePattern.ReplaceAllString(query, "CURRENT_TIMESTAMP + INTERVAL '30 minutes'")
	case DriverMySQL:
		query = datetimePattern.ReplaceAllString(query, "CURRENT_TIMESTAMP + INTERVAL 30 MINUTE")
	case DriverMSSQL:
		query = datetimePattern.ReplaceAllString(query, "DATEADD(MINUTE, 30, SYSUTCDATETIME())")
	}
	typePattern := regexp.MustCompile(`(?i)\btypeof\s*\(\s*([^)]+)\s*\)`)
	query = typePattern.ReplaceAllStringFunc(query, func(expression string) string {
		match := typePattern.FindStringSubmatch(expression)
		if len(match) != 2 {
			return expression
		}
		value := strings.TrimSpace(match[1])
		switch databaseDriver {
		case DriverPostgres:
			return "CASE WHEN pg_typeof(" + value + ")::text IN ('integer','bigint','numeric','real','double precision') THEN 'integer' ELSE 'text' END"
		case DriverMySQL:
			return "CASE WHEN CAST(" + value + " AS CHAR) REGEXP '^-?[0-9]+([.][0-9]+)?$' THEN 'integer' ELSE 'text' END"
		default:
			return "CASE WHEN TRY_CONVERT(BIGINT, " + value + ") IS NOT NULL THEN 'integer' ELSE 'text' END"
		}
	})
	return query
}

func translateSQLTypes(query string, databaseDriver Driver) string {
	query = regexp.MustCompile(`(?i)\bINTEGER\s+PRIMARY\s+KEY\s+AUTOINCREMENT\b`).ReplaceAllString(query, autoIncrementType(databaseDriver))
	query = regexp.MustCompile(`(?i)\bINTEGER\b`).ReplaceAllString(query, integerType(databaseDriver))
	query = regexp.MustCompile(`(?i)\bREAL\b`).ReplaceAllString(query, realType(databaseDriver))
	timestampPattern := regexp.MustCompile(`(?i)((?:["'` + "`" + `]?[a-z_][a-z0-9_]*["'` + "`" + `]?\s+))(?:DATETIME|TIMESTAMP)\b`)
	query = timestampPattern.ReplaceAllString(query, "${1}"+timestampType(databaseDriver))
	blobPattern := regexp.MustCompile(`(?i)((?:["'` + "`" + `]?[a-z_][a-z0-9_]*["'` + "`" + `]?\s+))BLOB\b`)
	query = blobPattern.ReplaceAllString(query, "${1}"+blobType(databaseDriver))
	if databaseDriver == DriverMSSQL {
		query = regexp.MustCompile(`(?i)(\bcredit_name\s+)VARCHAR\(100\)`).ReplaceAllString(query, `${1}NVARCHAR(200)`)
		query = regexp.MustCompile(`(?i)(\bcredit\s+)VARCHAR\(120\)`).ReplaceAllString(query, `${1}NVARCHAR(240)`)
		booleanPattern := regexp.MustCompile(`(?i)((?:["'` + "`" + `]?[a-z_][a-z0-9_]*["'` + "`" + `]?\s+))BOOLEAN\b`)
		query = booleanPattern.ReplaceAllString(query, "${1}BIT")
	}
	textColumn := regexp.MustCompile(`(?i)((?:\[[a-z_][a-z0-9_]*\]|["'` + "`" + `]?[a-z_][a-z0-9_]*["'` + "`" + `]?)\s+)TEXT\b`)
	query = textColumn.ReplaceAllStringFunc(query, func(column string) string {
		match := textColumn.FindStringSubmatch(column)
		if len(match) != 2 {
			return column
		}
		name := strings.ToLower(strings.Trim(strings.TrimSpace(match[1]), "\"'`[]"))
		if databaseDriver == DriverPostgres {
			return column
		}
		if databaseDriver == DriverMySQL {
			if isBoundedTextColumn(name) {
				return match[1] + "VARCHAR(255)"
			}
			return match[1] + "LONGTEXT"
		}
		if isBoundedTextColumn(name) {
			return match[1] + "NVARCHAR(255)"
		}
		return match[1] + "NVARCHAR(MAX)"
	})
	if databaseDriver == DriverMySQL {
		defaultPattern := regexp.MustCompile(`(?i)((?:LONGTEXT|MEDIUMTEXT|TEXT)\s+(?:NOT\s+NULL\s+)?DEFAULT\s+)('(?:''|[^'])*')`)
		query = defaultPattern.ReplaceAllString(query, "${1}(${2})")
	}
	if databaseDriver == DriverMSSQL {
		defaultPattern := regexp.MustCompile(`(?i)\bDEFAULT\s+(TRUE|FALSE)\b`)
		query = defaultPattern.ReplaceAllStringFunc(query, func(value string) string {
			if strings.HasSuffix(strings.ToUpper(value), "TRUE") {
				return "DEFAULT 1"
			}
			return "DEFAULT 0"
		})
	}
	return query
}

func timestampType(databaseDriver Driver) string {
	switch databaseDriver {
	case DriverPostgres:
		return "TIMESTAMPTZ"
	case DriverMySQL:
		return "DATETIME"
	case DriverMSSQL:
		return "DATETIME2"
	default:
		return "DATETIME"
	}
}

func blobType(databaseDriver Driver) string {
	switch databaseDriver {
	case DriverPostgres:
		return "BYTEA"
	case DriverMySQL:
		return "MEDIUMBLOB"
	case DriverMSSQL:
		return "VARBINARY(MAX)"
	default:
		return "BLOB"
	}
}

func isBoundedTextColumn(name string) bool {
	for _, suffix := range []string{"_id", "_key", "_hash", "_token", "_name", "_slug", "_type", "_status", "_ip", "_code", "_kind", "_prefix", "_last4", "_category", "_source", "_engine", "_host", "_email", "_url"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	switch name {
	case "id", "key", "name", "type", "status", "kind", "ip", "email", "url", "slug", "engine", "category", "source", "nonce":
		return true
	default:
		return false
	}
}

func autoIncrementType(databaseDriver Driver) string {
	switch databaseDriver {
	case DriverPostgres:
		return "BIGSERIAL PRIMARY KEY"
	case DriverMySQL:
		return "BIGINT AUTO_INCREMENT PRIMARY KEY"
	case DriverMSSQL:
		return "BIGINT IDENTITY(1,1) PRIMARY KEY"
	default:
		return "INTEGER PRIMARY KEY AUTOINCREMENT"
	}
}

func integerType(databaseDriver Driver) string {
	if databaseDriver == DriverMySQL || databaseDriver == DriverMSSQL || databaseDriver == DriverPostgres {
		return "BIGINT"
	}
	return "INTEGER"
}

func realType(databaseDriver Driver) string {
	switch databaseDriver {
	case DriverPostgres:
		return "DOUBLE PRECISION"
	case DriverMySQL:
		return "DOUBLE"
	case DriverMSSQL:
		return "FLOAT"
	default:
		return "REAL"
	}
}
