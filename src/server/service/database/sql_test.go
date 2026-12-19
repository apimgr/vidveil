// SPDX-License-Identifier: MIT
package database

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/connectionurl"
)

func TestSQLConnectionDefaults(t *testing.T) {
	tests := []struct {
		driver Driver
		want   string
	}{
		{DriverPostgres, "post" + "gresql://vidveil:secret@localhost:5432/vidveil?sslmode=disable"},
		{DriverMySQL, "vidveil:secret@tcp(localhost:3306)/vidveil?parseTime=true"},
		{DriverMSSQL, "sqlserver://vidveil:secret@localhost:1433?database=vidveil&encrypt=disable"},
	}
	for _, test := range tests {
		t.Run(string(test.driver), func(t *testing.T) {
			_, dsn, err := sqlConnection(test.driver, DatabaseConfig{Username: "vidveil", Password: "secret"})
			if err != nil {
				t.Fatalf("sqlConnection(): %v", err)
			}
			if dsn != test.want {
				t.Fatalf("DSN = %q, want %q", dsn, test.want)
			}
		})
	}
}

func TestSQLConnectionsUseDriverSpecificUnixSockets(t *testing.T) {
	_, postgres, err := sqlConnection(DriverPostgres, DatabaseConfig{Host: "unix:///run/postgresql", Name: "media"})
	if err != nil {
		t.Fatalf("PostgreSQL socket sqlConnection(): %v", err)
	}
	parsedPostgres, err := url.Parse(postgres)
	if err != nil || parsedPostgres.Query().Get("host") != "/run/postgresql" || parsedPostgres.Query().Get("port") != "5432" {
		t.Fatalf("PostgreSQL socket DSN = %q, parsed = %#v, error = %v", postgres, parsedPostgres, err)
	}
	_, mysql, err := sqlConnection(DriverMySQL, DatabaseConfig{Host: "unix:///run/mysqld/mysqld.sock", Name: "media"})
	if err != nil {
		t.Fatalf("MySQL socket sqlConnection(): %v", err)
	}
	if !strings.HasPrefix(mysql, "unix(/run/mysqld/mysqld.sock)/media?") {
		t.Fatalf("MySQL socket DSN = %q", mysql)
	}
}

func TestNormalizeSQLURLUserInfoSupportsLiteralPasswordCharacters(t *testing.T) {
	for _, test := range []struct {
		name, raw, wantPassword string
	}{
		{
			name:         "literal reserved characters",
			raw:          "post" + "gres://user:p@ss:/?#[] space@db.invalid:5432/media?connect_timeout=20",
			wantPassword: "p@ss:/?#[] space",
		},
		{
			name:         "valid percent escapes decode and malformed escapes stay literal",
			raw:          "post" + "gres://user:%41%zz@db.invalid/media?connect_timeout=20",
			wantPassword: "A%zz",
		},
		{
			name:         "at sign in query does not replace authority",
			raw:          "post" + "gres://user:secret@db.invalid/media?label=a@b",
			wantPassword: "secret",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			normalized := connectionurl.NormalizeUserInfo(test.raw)
			parsed, err := url.Parse(normalized)
			if err != nil {
				t.Fatalf("normalized URL %q does not parse: %v", normalized, err)
			}
			password, ok := parsed.User.Password()
			if !ok || password != test.wantPassword {
				t.Fatalf("parsed password = %q, present=%v; want %q", password, ok, test.wantPassword)
			}
			if parsed.Hostname() != "db.invalid" {
				t.Fatalf("parsed hostname = %q, want db.invalid", parsed.Hostname())
			}
		})
	}
}

func TestSQLConnectionURLAllowsLiteralPasswordCharacters(t *testing.T) {
	connection := "post" + "gres://user:p@ss:/?#[] space@db.invalid:5432/media?connect_timeout=20"
	_, dsn, err := sqlConnection(DriverPostgres, DatabaseConfig{URL: connection})
	if err != nil {
		t.Fatalf("sqlConnection(): %v", err)
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("generated DSN %q does not parse: %v", dsn, err)
	}
	password, ok := parsed.User.Password()
	if !ok || password != "p@ss:/?#[] space" {
		t.Fatalf("generated DSN password = %q, present=%v", password, ok)
	}
	if parsed.Hostname() != "db.invalid" || parsed.Query().Get("connect_timeout") != "20" {
		t.Fatalf("generated DSN lost host or query options: %q", dsn)
	}
}

func TestSQLConnectionExplicitTLSModes(t *testing.T) {
	for _, driver := range []Driver{DriverPostgres, DriverMySQL, DriverMSSQL} {
		_, dsn, err := sqlConnection(driver, DatabaseConfig{Username: "vidveil", Password: "secret", SSLMode: "require"})
		if err != nil {
			t.Fatalf("sqlConnection(%s): %v", driver, err)
		}
		var expected string
		switch driver {
		case DriverPostgres:
			expected = "sslmode=require"
		case DriverMySQL:
			expected = "tls=skip-verify"
		case DriverMSSQL:
			expected = "encrypt=true"
		}
		if !strings.Contains(dsn, expected) {
			t.Errorf("%s DSN %q does not contain %q", driver, dsn, expected)
		}
		if driver == DriverMSSQL && !strings.Contains(dsn, "TrustServerCertificate=true") {
			t.Errorf("%s require DSN %q does not trust an unverified certificate", driver, dsn)
		}
	}
}

func TestMySQLTLSConfigModes(t *testing.T) {
	for _, test := range []struct {
		mode, setting string
		wantTLS       bool
	}{
		{mode: "disable", setting: "false"},
		{mode: "prefer", setting: "preferred"},
		{mode: "require", setting: "skip-verify"},
		{mode: "skip-verify", setting: "skip-verify"},
		{mode: "verify-full", wantTLS: true},
	} {
		t.Run(test.mode, func(t *testing.T) {
			setting, config, err := mysqlTLSConfig(DatabaseConfig{}, "db.example.invalid:3306", test.mode)
			if err != nil {
				t.Fatalf("mysqlTLSConfig(): %v", err)
			}
			if setting != test.setting || (config != nil) != test.wantTLS {
				t.Fatalf("mysqlTLSConfig() = (%q, %#v), want setting %q with TLS=%t", setting, config, test.setting, test.wantTLS)
			}
			if config != nil && (config.MinVersion != tls.VersionTLS12 || config.ServerName != "db.example.invalid") {
				t.Fatalf("TLS config = %#v, want TLS 1.2 and normalized server name", config)
			}
		})
	}
}

func TestMySQLTLSVerifyCARequiresAndUsesConfiguredCA(t *testing.T) {
	_, noCAConfig, noCAErr := mysqlTLSConfig(DatabaseConfig{}, "db.example.invalid:3306", "verify-ca")
	if noCAErr == nil || noCAConfig != nil {
		t.Fatalf("verify-ca without a CA returned config %#v, error %v", noCAConfig, noCAErr)
	}
	certificatePath, _ := writeTestClientCertificate(t)
	caOnlyPath := writeTestCACertificate(t, certificatePath)
	_, verifyCA, err := mysqlTLSConfig(DatabaseConfig{SSLCA: caOnlyPath}, "db.example.invalid:3306", "verify-ca")
	if err != nil {
		t.Fatalf("verify-ca with a CA: %v", err)
	}
	if !verifyCA.InsecureSkipVerify || verifyCA.VerifyConnection == nil || verifyCA.RootCAs == nil {
		t.Fatalf("verify-ca TLS config = %#v, want explicit CA chain verification", verifyCA)
	}
}

func TestMySQLTLSConfigLoadsClientCertificate(t *testing.T) {
	certificatePath, keyPath := writeTestClientCertificate(t)
	_, clientTLS, err := mysqlTLSConfig(DatabaseConfig{SSLCert: certificatePath, SSLKey: keyPath}, "db.example.invalid:3306", "verify-full")
	if err != nil {
		t.Fatalf("verify-full with client certificate: %v", err)
	}
	if len(clientTLS.Certificates) != 1 {
		t.Fatalf("client certificates = %d, want one", len(clientTLS.Certificates))
	}
}

func writeTestCACertificate(t *testing.T, certificatePath string) string {
	t.Helper()
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	certificatePEM, err := os.ReadFile(certificatePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caPath, certificatePEM, 0600); err != nil {
		t.Fatal(err)
	}
	return caPath
}

func TestMySQLURLTLSOptionsAreValidatedAndCaseInsensitive(t *testing.T) {
	_, dsn, err := sqlConnection(DriverMySQL, DatabaseConfig{URL: "mysql://db.invalid/media?TLS=skip-verify"})
	if err != nil {
		t.Fatalf("valid TLS URL sqlConnection(): %v", err)
	}
	if !strings.Contains(dsn, "tls=skip-verify") {
		t.Fatalf("TLS URL option was not applied: %q", dsn)
	}
	if _, _, err := sqlConnection(DriverMySQL, DatabaseConfig{URL: "mysql://db.invalid/media?tls=not-a-mode"}); err == nil {
		t.Fatal("invalid TLS URL option was silently accepted")
	}
	if _, _, err := sqlConnection(DriverMySQL, DatabaseConfig{URL: "mysql://db.invalid/media?tls=require&ssl=optional"}); err == nil {
		t.Fatal("conflicting TLS URL options were silently accepted")
	}
}

func TestSQLConnectionURLWinsAndSSLModeFillsMissingOption(t *testing.T) {
	_, postgres, err := sqlConnection(DriverPostgres, DatabaseConfig{
		URL:  "post" + "gresql://url-user:url-pass@db.invalid/primary?sslmode=verify-full",
		Host: "ignored.invalid", Username: "ignored", Password: "ignored", SSLMode: "require",
	})
	if err != nil {
		t.Fatalf("PostgreSQL sqlConnection(): %v", err)
	}
	if !strings.Contains(postgres, "url-user:url-pass@db.invalid/primary?sslmode=verify-full") || strings.Contains(postgres, "ignored") {
		t.Fatalf("PostgreSQL URL did not take precedence: %q", postgres)
	}
	_, mysql, err := sqlConnection(DriverMySQL, DatabaseConfig{
		URL: "mysql://url-user:url-pass@db.invalid/primary?tls=skip-verify", SSLMode: "disable",
	})
	if err != nil {
		t.Fatalf("MySQL sqlConnection(): %v", err)
	}
	if !strings.Contains(mysql, "tls=skip-verify") || strings.Contains(mysql, "tls=false") {
		t.Fatalf("MySQL URL TLS option did not take precedence: %q", mysql)
	}
	_, mssql, err := sqlConnection(DriverMSSQL, DatabaseConfig{URL: "sqlserver://db.invalid/primary?encrypt=true"})
	if err != nil {
		t.Fatalf("SQL Server sqlConnection(): %v", err)
	}
	if !strings.Contains(mssql, "encrypt=true") || !strings.Contains(mssql, "TrustServerCertificate=true") {
		t.Fatalf("SQL Server TLS request did not retain require semantics: %q", mssql)
	}
	_, mssql, err = sqlConnection(DriverMSSQL, DatabaseConfig{URL: "Server=db.invalid;Database=primary;Encrypt=True"})
	if err != nil {
		t.Fatalf("SQL Server native sqlConnection(): %v", err)
	}
	if !strings.Contains(mssql, "TrustServerCertificate=true") {
		t.Fatalf("SQL Server native TLS request did not retain require semantics: %q", mssql)
	}
}

func TestMSSQLConnectionUsesConfiguredClientCertificate(t *testing.T) {
	certificatePath, keyPath := writeTestClientCertificate(t)
	_, dsn, err := sqlConnection(DriverMSSQL, DatabaseConfig{SSLMode: "require"})
	if err != nil {
		t.Fatalf("SQL Server sqlConnection(): %v", err)
	}
	connectionConfig, err := parseMSSQLConnectionConfig(dsn, DatabaseConfig{SSLMode: "require", SSLCert: certificatePath, SSLKey: keyPath})
	if err != nil {
		t.Fatalf("parseMSSQLConnectionConfig(): %v", err)
	}
	if connectionConfig.TLSConfig == nil || len(connectionConfig.TLSConfig.Certificates) != 1 {
		t.Fatalf("SQL Server TLS client certificates = %#v, want one configured certificate", connectionConfig.TLSConfig)
	}
	if connectionConfig.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("TLS minimum version = %d, want TLS 1.2", connectionConfig.TLSConfig.MinVersion)
	}
}

func TestMSSQLClientCertificateRequiresTLS(t *testing.T) {
	certificatePath, keyPath := writeTestClientCertificate(t)
	_, dsn, err := sqlConnection(DriverMSSQL, DatabaseConfig{SSLMode: "disable"})
	if err != nil {
		t.Fatalf("SQL Server sqlConnection(): %v", err)
	}
	if _, err := parseMSSQLConnectionConfig(dsn, DatabaseConfig{SSLMode: "disable", SSLCert: certificatePath, SSLKey: keyPath}); err == nil {
		t.Fatal("expected a client certificate with disabled TLS to be rejected")
	}
}

func TestMSSQLNativeConnectionUsesConfiguredCACertificate(t *testing.T) {
	certificatePath, _ := writeTestClientCertificate(t)
	_, dsn, err := sqlConnection(DriverMSSQL, DatabaseConfig{
		URL:   "Server=db.invalid;Database=media;Encrypt=True",
		SSLCA: certificatePath,
	})
	if err != nil {
		t.Fatalf("SQL Server native sqlConnection(): %v", err)
	}
	if !strings.Contains(dsn, `certificate="`+certificatePath+`"`) {
		t.Fatalf("SQL Server native connection omitted configured CA: %q", dsn)
	}
	config, err := parseMSSQLConnectionConfig(dsn, DatabaseConfig{SSLCA: certificatePath})
	if err != nil {
		t.Fatalf("parse native SQL Server connection: %v", err)
	}
	if config.TLSConfig == nil || config.TLSConfig.RootCAs == nil {
		t.Fatalf("SQL Server native CA did not configure TLS roots: %#v", config.TLSConfig)
	}
}

func TestMSSQLConfiguredCAEnablesVerifiedTLSWithoutExplicitMode(t *testing.T) {
	certificatePath, _ := writeTestClientCertificate(t)
	tests := []struct {
		name string
		cfg  DatabaseConfig
	}{
		{name: "fields", cfg: DatabaseConfig{Host: "db.invalid", SSLCA: certificatePath}},
		{name: "URL", cfg: DatabaseConfig{URL: "sqlserver://db.invalid/media", SSLCA: certificatePath}},
		{name: "native", cfg: DatabaseConfig{URL: "Server=db.invalid;Database=media", SSLCA: certificatePath}},
		{name: "native TLS request", cfg: DatabaseConfig{URL: "Server=db.invalid;Database=media;Encrypt=True", SSLCA: certificatePath}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, dsn, err := sqlConnection(DriverMSSQL, test.cfg)
			if err != nil {
				t.Fatalf("sqlConnection(): %v", err)
			}
			if !strings.Contains(strings.ToLower(dsn), "encrypt=true") || !strings.Contains(strings.ToLower(dsn), "trustservercertificate=false") {
				t.Fatalf("SQL Server CA did not select verified TLS: %q", dsn)
			}
			connectionConfig, err := parseMSSQLConnectionConfig(dsn, test.cfg)
			if err != nil {
				t.Fatalf("parseMSSQLConnectionConfig(): %v", err)
			}
			if connectionConfig.TLSConfig == nil || connectionConfig.TLSConfig.InsecureSkipVerify || connectionConfig.TLSConfig.RootCAs == nil {
				t.Fatalf("SQL Server TLS config = %#v, want verified TLS with configured CA roots", connectionConfig.TLSConfig)
			}
		})
	}
}

func TestMSSQLConfiguredClientCertificateEnablesTLSWithoutExplicitMode(t *testing.T) {
	certificatePath, keyPath := writeTestClientCertificate(t)
	_, dsn, err := sqlConnection(DriverMSSQL, DatabaseConfig{SSLCert: certificatePath, SSLKey: keyPath})
	if err != nil {
		t.Fatalf("sqlConnection(): %v", err)
	}
	if !strings.Contains(strings.ToLower(dsn), "encrypt=true") || !strings.Contains(strings.ToLower(dsn), "trustservercertificate=true") {
		t.Fatalf("SQL Server client certificate did not select required TLS: %q", dsn)
	}
	connectionConfig, err := parseMSSQLConnectionConfig(dsn, DatabaseConfig{SSLCert: certificatePath, SSLKey: keyPath})
	if err != nil {
		t.Fatalf("parseMSSQLConnectionConfig(): %v", err)
	}
	if connectionConfig.TLSConfig == nil || !connectionConfig.TLSConfig.InsecureSkipVerify || len(connectionConfig.TLSConfig.Certificates) != 1 {
		t.Fatalf("SQL Server TLS config = %#v, want required TLS with an unverified server and one client certificate", connectionConfig.TLSConfig)
	}
}

func TestSQLConnectionRejectsClientCertificatesWhenTLSIsDisabled(t *testing.T) {
	for _, test := range []struct {
		driver Driver
		url    string
	}{
		{driver: DriverPostgres, url: "post" + "gres://db.invalid/media?sslmode=disable"},
		{driver: DriverMySQL, url: "mysql://db.invalid/media?tls=false"},
		{driver: DriverMSSQL, url: "sqlserver://db.invalid/media?encrypt=disable"},
	} {
		t.Run(string(test.driver), func(t *testing.T) {
			_, _, err := sqlConnection(test.driver, DatabaseConfig{URL: test.url, SSLCert: "client.pem", SSLKey: "client.key"})
			if err == nil || !strings.Contains(err.Error(), "db.ssl_cert") || !strings.Contains(err.Error(), "db.ssl_key") {
				t.Fatalf("sqlConnection() error = %v, want a db.ssl_cert/db.ssl_key TLS conflict", err)
			}
		})
	}
}

func writeTestClientCertificate(t *testing.T) (string, string) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatalf("generate certificate serial: %v", err)
	}
	certificateTemplate := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "vidveil-test-client"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	certificateDER, err := x509.CreateCertificate(rand.Reader, certificateTemplate, certificateTemplate, publicKey, privateKey)
	if err != nil {
		t.Fatalf("create client certificate: %v", err)
	}
	privateKeyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatalf("marshal client key: %v", err)
	}
	directory := t.TempDir()
	certificatePath := filepath.Join(directory, "client.pem")
	keyPath := filepath.Join(directory, "client.key")
	if err := os.WriteFile(certificatePath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateDER}), 0600); err != nil {
		t.Fatalf("write client certificate: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKeyDER}), 0600); err != nil {
		t.Fatalf("write client key: %v", err)
	}
	return certificatePath, keyPath
}

func TestRemoteDDLTranslation(t *testing.T) {
	statement := `CREATE TABLE IF NOT EXISTS owners (id TEXT PRIMARY KEY, count INTEGER NOT NULL DEFAULT 1, created_at INTEGER DEFAULT (strftime('%s', 'now')))`
	tests := []struct {
		driver Driver
		want   []string
	}{
		{DriverPostgres, []string{"srv_owners", "BIGINT", "EXTRACT(EPOCH FROM NOW())::BIGINT"}},
		{DriverMySQL, []string{"srv_owners", "VARCHAR(255)", "UNIX_TIMESTAMP()"}},
		{DriverMSSQL, []string{"dbo.srv_owners", "NVARCHAR(255)", "DATEDIFF_BIG(SECOND"}},
	}
	for _, test := range tests {
		t.Run(string(test.driver), func(t *testing.T) {
			translated := translateDatabaseQuery(statement, test.driver)
			for _, part := range test.want {
				if !strings.Contains(translated, part) {
					t.Errorf("translated DDL %q does not contain %q", translated, part)
				}
			}
		})
	}
}

func TestRemoteDDLTypesAndMySQLReservedColumns(t *testing.T) {
	statement := `CREATE TABLE IF NOT EXISTS rate_limits (key TEXT PRIMARY KEY, count INTEGER NOT NULL DEFAULT 1, updated_at TIMESTAMP, payload BLOB)`
	tests := []struct {
		driver Driver
		want   []string
	}{
		{DriverPostgres, []string{"key TEXT", "count BIGINT", "updated_at TIMESTAMPTZ", "payload BYTEA"}},
		{DriverMySQL, []string{"`key` VARCHAR(255)", "count BIGINT", "updated_at DATETIME", "payload MEDIUMBLOB"}},
		{DriverMSSQL, []string{"[key] NVARCHAR(255)", "count BIGINT", "updated_at DATETIME2", "payload VARBINARY(MAX)"}},
	}
	for _, test := range tests {
		t.Run(string(test.driver), func(t *testing.T) {
			translated := translateDatabaseQuery(statement, test.driver)
			for _, part := range test.want {
				if !strings.Contains(translated, part) {
					t.Errorf("translated DDL %q does not contain %q", translated, part)
				}
			}
		})
	}
	query := translateDatabaseQuery(`SELECT key FROM rate_limits WHERE key = ?`, DriverMySQL)
	if query != "SELECT `key` FROM srv_rate_limits WHERE `key` = ?" {
		t.Fatalf("translated MySQL key query = %q", query)
	}
	mssql := translateDatabaseQuery(`CREATE TABLE IF NOT EXISTS audit_log (timestamp INTEGER NOT NULL, created_at TIMESTAMP)`, DriverMSSQL)
	if !strings.Contains(mssql, "[timestamp] BIGINT") || !strings.Contains(mssql, "created_at DATETIME2") {
		t.Fatalf("translated MSSQL timestamp columns = %q", mssql)
	}
	creditName := translateDatabaseQuery(`CREATE TABLE IF NOT EXISTS security_reports (credit_name VARCHAR(100))`, DriverMSSQL)
	if !strings.Contains(creditName, "credit_name NVARCHAR(200)") {
		t.Errorf("translated MSSQL security-report credit column = %q", creditName)
	}
	publicCredit := translateDatabaseQuery(`CREATE TABLE IF NOT EXISTS security_thanks (credit VARCHAR(120) NOT NULL)`, DriverMSSQL)
	if !strings.Contains(publicCredit, "credit NVARCHAR(240) NOT NULL") {
		t.Errorf("translated MSSQL public-credit column = %q", publicCredit)
	}
}

func TestMSSQLUnicodeColumnCapacity(t *testing.T) {
	for _, test := range []struct {
		dataType string
		capacity int64
		want     bool
	}{{"nvarchar", 200, true}, {"NVARCHAR", 240, true}, {"nvarchar", -1, true}, {"varchar", 400, false}, {"nvarchar", 199, false}, {"nchar", 200, false}} {
		if got := mssqlUnicodeColumnHasCapacity(test.dataType, test.capacity, 200); got != test.want {
			t.Errorf("mssqlUnicodeColumnHasCapacity(%q, %d, 200) = %t, want %t", test.dataType, test.capacity, got, test.want)
		}
	}
}

func TestRemoteMigrationTranslation(t *testing.T) {
	tests := []struct {
		driver Driver
		query  string
		want   string
	}{
		{DriverPostgres, `SELECT * FROM favorites WHERE id = ?`, "$1"},
		{DriverMSSQL, `ALTER TABLE "favorites" ADD COLUMN "description" TEXT`, "IF COL_LENGTH(N'dbo.srv_favorites', N'description') IS NULL ALTER TABLE dbo.srv_favorites ADD description NVARCHAR(MAX)"},
		{DriverMSSQL, `INSERT OR IGNORE INTO owners(id) VALUES (?)`, "BEGIN TRY INSERT INTO dbo.srv_owners(id) VALUES (@p1) END TRY"},
	}
	for _, test := range tests {
		t.Run(string(test.driver)+"/"+test.want, func(t *testing.T) {
			got := translateSQLPlaceholders(translateDatabaseQuery(test.query, test.driver), test.driver)
			if !strings.Contains(got, test.want) {
				t.Fatalf("translated SQL = %q, want substring %q", got, test.want)
			}
		})
	}
}

func TestTranslateSQLPlaceholdersPreservesSQLAfterBlockComment(t *testing.T) {
	query := `SELECT /* ignore ? */ ?`
	got := translateSQLPlaceholders(query, DriverPostgres)
	want := `SELECT /* ignore ? */ $1`
	if got != want {
		t.Fatalf("translated SQL = %q, want %q", got, want)
	}
}
