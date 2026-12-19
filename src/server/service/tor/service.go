// SPDX-License-Identifier: MIT
// AI.md PART 31: Dedicated Tor process with bine control protocol support
package tor

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"crypto/sha3"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/cretz/bine/control"
	"github.com/pires/go-proxyproto"
	"golang.org/x/net/proxy"
)

// TorService represents the dedicated Tor hidden service per AI.md PART 31
// The server owns the Tor child process and uses bine only for control protocol.
// Supports both hidden service hosting AND outbound network routing
type TorService struct {
	cfg *TorServiceConfig
	// Full config from server.yml
	torConfig *config.TorConfig
	dataDir   string
	// {config_dir}/tor/ — for torrc file storage
	configDir string
	// {log_dir} — Tor writes its notice log to {log_dir}/tor.log
	logDir string
	logger *logging.AppLogger

	// The server owns the dedicated Tor child and its authenticated control connection.
	torProcess *torProcess
	torControl *control.Conn

	// Outbound Tor dialer per PART 31
	// Used when the server-wide UseNetwork setting routes engine queries through Tor
	dialer proxy.ContextDialer

	// Hidden service state — the .onion key/hostname are generated and
	// persisted by Tor itself under {data_dir}/tor/site (HiddenServiceDir);
	// privateKey/publicKey are loaded read-only from that directory for display.
	onionAddress string
	privateKey   ed25519.PrivateKey
	publicKey    ed25519.PublicKey

	// torBackendPort is the dedicated PROXY-protocol-aware loopback port the
	// hidden service forwards to (torrc HiddenServicePort). Never persisted —
	// a fresh random 64000-64999 port is allocated on every process start.
	torBackendPort int
	// proxyListener is the PROXY-protocol-aware net.Listener bound to
	// 127.0.0.1:{torBackendPort}, served through the same handler chain as
	// clearnet traffic via GetProxyListener().
	proxyListener net.Listener

	// serverPort is the HTTP server's listening port (clearnet); unrelated to
	// the Tor backend port, kept for informational/logging purposes.
	serverPort int

	// Status tracking
	status           TorServiceStatus
	startTime        time.Time
	bootstrapPercent int
	mu               sync.RWMutex

	// Vanity generation
	vanityCtx    context.Context
	vanityCancel context.CancelFunc
	vanityStatus *VanityStatus

	// Process monitoring per PART 31
	monitorCtx    context.Context
	monitorCancel context.CancelFunc
	restartCancel context.CancelFunc
}

// TorServiceConfig holds Tor service configuration per AI.md PART 31
type TorServiceConfig struct {
	// Set from paths.GetDataDir() + "/tor"
	DataDir string `yaml:"-"`
}

// TorServiceStatus represents Tor service status
type TorServiceStatus string

const (
	TorServiceStatusDisabled     TorServiceStatus = "disabled"
	TorServiceStatusStarting     TorServiceStatus = "starting"
	TorServiceStatusConnected    TorServiceStatus = "connected"
	TorServiceStatusDisconnected TorServiceStatus = "disconnected"
	TorServiceStatusError        TorServiceStatus = "error"
	// Tor binary not found
	TorServiceStatusNoTorBinary TorServiceStatus = "no_tor_binary"
)

const (
	torMaxCircuits            = 32
	torStartupTimeout         = 60
	torCircuitTimeout         = 60
	torBootstrapTimeout       = 180
	torSafeLogging            = "1"
	torMaxStreamsPerCircuit   = 100
	torMaxStreamsCloseCircuit = 1
	torBandwidthRate          = "1 MB"
	torBandwidthBurst         = "2 MB"
	torMaxMonthlyBandwidth    = "100 GB"
	torNumIntroPoints         = 3
	torVirtualPort            = 80
)

// VanityStatus tracks vanity address generation progress
type VanityStatus struct {
	Active         bool      `json:"active"`
	Prefix         string    `json:"prefix"`
	StartTime      time.Time `json:"start_time"`
	Attempts       int64     `json:"attempts"`
	ElapsedTime    string    `json:"elapsed_time"`
	Workers        int       `json:"workers"`
	Rate           float64   `json:"rate"`
	ElapsedSeconds float64   `json:"elapsed_seconds"`
}

// NewTorService creates a Tor service instance.
// PART 31 defaults tor.enabled to true; SetConfig supplies the resolved value.
func NewTorService(dataDir string, logger *logging.AppLogger) *TorService {
	return &TorService{
		cfg: &TorServiceConfig{
			DataDir: filepath.Join(dataDir, "tor"),
		},
		dataDir: filepath.Join(dataDir, "tor"),
		status:  TorServiceStatusDisabled,
		logger:  logger,
	}
}

// SetConfig sets the Tor configuration from server.yml
// Must be called before Start() to enable outbound network routing
func (s *TorService) SetConfig(cfg *config.TorConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.torConfig = cfg
}

// SetConfigDir sets the configuration directory for Tor (torrc storage)
// Should be called with {config_dir}/tor before Start()
func (s *TorService) SetConfigDir(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configDir = dir
}

// SetLogDir sets the log directory for Tor (per PART 31: {log_dir}/tor.log)
// Should be called with {log_dir} before Start()
func (s *TorService) SetLogDir(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logDir = dir
}

// GetHTTPClient returns an HTTP client, optionally routed through Tor
// Per PART 31: Use this for engine queries when UseNetwork is enabled
// useTor: true = route through Tor SOCKS5 proxy, false = direct connection
func (s *TorService) GetHTTPClient(useTor bool) *http.Client {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if !useTor || s.dialer == nil {
		// Direct connection - standard HTTP client
		return &http.Client{
			Timeout: 30 * time.Second,
		}
	}

	// Route through Tor network via SOCKS5 proxy
	return &http.Client{
		// Tor is slower, use longer timeout
		Timeout: 60 * time.Second,
		Transport: &http.Transport{
			DialContext: s.dialer.DialContext,
		},
	}
}

// OutboundEnabled returns true if Tor outbound connections are available
// Per PART 31: This is true when UseNetwork is enabled and Tor is running
func (s *TorService) OutboundEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dialer != nil
}

// UseNetworkEnabled returns true if Tor network routing is configured
func (s *TorService) UseNetworkEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.torConfig != nil && s.torConfig.UseNetwork
}

// Start initializes the Tor hidden service using its own dedicated process.
// Per AI.md PART 31: bine is used only for the Tor control protocol.
// Auto-enabled if tor binary is found - no enable flag needed
func (s *TorService) Start(ctx context.Context, serverPort int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serverPort = serverPort
	if s.status == TorServiceStatusConnected && s.torProcess != nil {
		select {
		case <-s.torProcess.done:
		default:
			return nil
		}
	}
	if s.torConfig != nil && !s.torConfig.Enabled {
		s.status = TorServiceStatusDisabled
		if s.logger != nil {
			s.logger.Info("Tor hidden service disabled by configuration", nil)
		}
		return nil
	}
	torPath := findTorBinary(s.torConfig)
	if torPath == "" {
		s.status = TorServiceStatusNoTorBinary
		s.logger.Info("Tor binary not found, hidden service disabled", nil)
		return nil
	}
	s.status = TorServiceStatusStarting
	s.startTime = time.Now()
	s.bootstrapPercent = 0
	if err := s.prepareTorDirectories(); err != nil {
		s.status = TorServiceStatusError
		return err
	}
	s.logger.Info("Found Tor binary", map[string]interface{}{"path": torPath})
	proxyLn, torBackendPort, err := newTorBackendListener()
	if err != nil {
		s.status = TorServiceStatusError
		return fmt.Errorf("failed to allocate tor backend listener: %w", err)
	}
	return s.startTorWithListener(ctx, torPath, proxyLn, torBackendPort)
}

func (s *TorService) prepareTorDirectories() error {
	torDataDir := s.dataDir
	siteDir := filepath.Join(s.dataDir, "site")
	if err := os.MkdirAll(torDataDir, 0700); err != nil {
		return fmt.Errorf("failed to create tor data directory: %w", err)
	}
	if err := os.MkdirAll(siteDir, 0700); err != nil {
		return fmt.Errorf("failed to create tor site directory: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := enforceTorDirectoryOwnership(torDataDir, siteDir); err != nil {
			return err
		}
	}
	return nil
}

func enforceTorDirectoryOwnership(directories ...string) error {
	for _, dir := range directories {
		err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing Tor symlink path %s", path)
			}
			if err := os.Chown(path, os.Getuid(), os.Getgid()); err != nil {
				return err
			}
			return enforceTorPrivatePath(path, entry.IsDir())
		})
		if err != nil {
			return fmt.Errorf("chown tor dir %s: %w", dir, err)
		}
		if err := os.Chmod(dir, 0700); err != nil {
			return fmt.Errorf("chmod tor dir %s: %w", dir, err)
		}
	}
	return nil
}

func (s *TorService) startTorWithListener(ctx context.Context, torPath string, proxyLn net.Listener, backendPort int) error {
	process, controlConn, eventControl, err := s.startTorProcess(ctx, torPath, backendPort)
	if err != nil {
		_ = proxyLn.Close()
		s.status = TorServiceStatusError
		return err
	}
	s.torProcess, s.torControl = process, controlConn
	events, dialCtx, cancel, err := s.bootstrapTorProcess(ctx, process, controlConn, eventControl)
	if err != nil {
		s.failTorStart(process, proxyLn)
		return err
	}
	defer cancel()
	onionAddress, err := s.loadTorHiddenService(dialCtx, events)
	if err != nil {
		s.failTorStart(process, proxyLn)
		return err
	}
	if err := s.finishTorStartup(process, controlConn, proxyLn, backendPort, onionAddress); err != nil {
		s.failTorStart(process, proxyLn)
		return err
	}
	return nil
}

func (s *TorService) startTorProcess(ctx context.Context, torPath string, backendPort int) (*torProcess, *control.Conn, *control.Conn, error) {
	torrcFile, err := s.writeTorConfiguration(backendPort)
	if err != nil {
		return nil, nil, nil, err
	}
	s.logger.Info("Starting dedicated Tor process...", nil)
	process, controlConn, eventControl, err := startTorProcess(ctx, torPath, torrcFile, s.dataDir, torStartupTimeout*time.Second)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to start dedicated tor: %w", err)
	}
	return process, controlConn, eventControl, nil
}

func (s *TorService) writeTorConfiguration(backendPort int) (string, error) {
	if s.configDir == "" {
		return "", fmt.Errorf("tor config directory not set, cannot write torrc")
	}
	siteDir := filepath.Join(s.dataDir, "site")
	torrcFile := filepath.Join(s.configDir, "torrc")
	torLogFile := ""
	if s.logDir != "" {
		torLogFile = filepath.Join(s.logDir, "tor.log")
		if err := ensureTorLog(torLogFile); err != nil {
			return "", fmt.Errorf("failed to secure tor log file: %w", err)
		}
	}
	torrcContent := buildTorrc(s.torConfig, siteDir, backendPort, torLogFile)
	if _, err := ensureTorrc(torrcFile, torrcContent); err != nil {
		return "", fmt.Errorf("failed to write torrc: %w", err)
	}
	s.logger.Info("Regenerated torrc", map[string]interface{}{"path": torrcFile, "backend_port": backendPort})
	return torrcFile, nil
}

func (s *TorService) bootstrapTorProcess(ctx context.Context, process *torProcess, controlConn, eventControl *control.Conn) (<-chan control.Event, context.Context, context.CancelFunc, error) {
	s.logger.Info("Waiting for Tor to bootstrap...", nil)
	dialCtx, cancel := context.WithTimeout(ctx, torBootstrapTimeout*time.Second)
	events, eventCancel, err := bootstrapTor(controlConn, eventControl)
	process.eventCancel = eventCancel
	if err == nil {
		err = waitBootstrapProgress(dialCtx, controlConn, events, func(reason string) {
			s.logger.Debug("Tor bootstrap reported a warning", map[string]interface{}{"reason": reason})
		}, func(progress int) {
			s.bootstrapPercent = progress
		})
	}
	if err != nil {
		cancel()
		return nil, nil, nil, fmt.Errorf("failed to bootstrap tor: %w: %s", err, process.output.String())
	}
	return events, dialCtx, cancel, nil
}

func (s *TorService) loadTorHiddenService(ctx context.Context, events <-chan control.Event) (string, error) {
	siteDir := filepath.Join(s.dataDir, "site")
	onionAddress, err := waitHostname(ctx, filepath.Join(siteDir, "hostname"))
	if err != nil {
		return "", fmt.Errorf("failed waiting for onion hostname: %w: %s", err, s.torProcess.output.String())
	}
	s.onionAddress = onionAddress
	if runtime.GOOS != "windows" {
		if err := secureTorSiteFiles(siteDir); err != nil {
			return "", fmt.Errorf("secure Tor site files: %w", err)
		}
	}
	s.waitTorDescriptorUpload(ctx, events, onionAddress)
	if err := s.loadKeysFromDisk(siteDir); err != nil {
		s.logger.Warn("Failed to load Tor-generated key pair for display", map[string]interface{}{"error": err.Error()})
	}
	return onionAddress, nil
}

func secureTorSiteFiles(siteDir string) error {
	return filepath.WalkDir(siteDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		return enforceTorPrivatePath(path, entry.IsDir())
	})
}

func (s *TorService) waitTorDescriptorUpload(ctx context.Context, events <-chan control.Event, onionAddress string) {
	uploadCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	err := waitDescriptorUpload(uploadCtx, events, onionAddress, func(reason string) {
		s.logger.Warn("Tor hidden service descriptor upload failed", map[string]interface{}{"reason": reason})
	})
	cancel()
	if err != nil {
		s.logger.Warn("Tor hidden service descriptor upload was not confirmed", map[string]interface{}{"error": err.Error()})
	}
}

func (s *TorService) finishTorStartup(process *torProcess, controlConn *control.Conn, proxyLn net.Listener, backendPort int, onionAddress string) error {
	s.torBackendPort, s.proxyListener = backendPort, proxyLn
	s.status = TorServiceStatusConnected
	s.logger.Info("Hidden service started", map[string]interface{}{
		"onion_address": onionAddress,
		"target":        fmt.Sprintf("127.0.0.1:%d", backendPort),
	})
	if err := s.writePIDFile(process.cmd.Process.Pid); err != nil {
		return fmt.Errorf("write Tor pid file: %w", err)
	}
	s.initializeTorOutbound(controlConn)
	s.monitorCtx, s.monitorCancel = context.WithCancel(context.Background())
	go s.monitorProcess()
	return nil
}

func (s *TorService) initializeTorOutbound(controlConn *control.Conn) {
	if s.torConfig == nil || !s.torConfig.UseNetwork {
		return
	}
	socksAddress, err := socksListener(controlConn)
	var dialer proxy.Dialer
	if err == nil {
		dialer, err = proxy.SOCKS5("tcp", socksAddress, nil, proxy.Direct)
	}
	if err != nil {
		s.logger.Warn("Failed to create Tor dialer for outbound connections", map[string]interface{}{"error": err.Error()})
		return
	}
	if contextDialer, ok := dialer.(proxy.ContextDialer); ok {
		s.dialer = contextDialer
	}
	s.logger.Info("Tor outbound network enabled - engine queries will be anonymized", nil)
}

func (s *TorService) failTorStart(process *torProcess, proxyLn net.Listener) {
	if process != nil {
		_ = stopTor(process)
	}
	s.torProcess = nil
	s.torControl = nil
	_ = proxyLn.Close()
	s.status = TorServiceStatusError
}

// writePIDFile queries the Tor control port for the process PID and writes it
// to {data_dir}/tor/tor.pid per AI.md PART 31 file table (permissions 0600)
func (s *TorService) writePIDFile(pid int) error {
	pidPath := filepath.Join(s.dataDir, "tor.pid")
	if err := os.WriteFile(pidPath, []byte(fmt.Sprintf("%d\n", pid)), 0600); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chown(pidPath, os.Getuid(), os.Getgid()); err != nil {
			return err
		}
	}
	if err := os.Chmod(pidPath, 0600); err != nil {
		return err
	}
	return nil
}

// monitorProcess monitors Tor and restarts if it crashes per PART 31
func (s *TorService) monitorProcess() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-s.monitorCtx.Done():
			return
		case <-ticker.C:
			s.mu.RLock()
			controlConn := s.torControl
			process := s.torProcess
			status := s.status
			s.mu.RUnlock()

			if process == nil || controlConn == nil || status != TorServiceStatusConnected {
				continue
			}

			// Check if Tor is still responsive via control connection
			if _, err := controlConn.GetInfo("version"); err != nil {
				s.logger.Warn("Tor control connection lost, restarting", map[string]interface{}{"error": err.Error()})
				s.mu.Lock()
				serverPort := s.serverPort
				restartCtx, restartCancel := context.WithCancel(context.Background())
				s.restartCancel = restartCancel
				s.mu.Unlock()
				go s.restartAfterControlLoss(restartCtx, serverPort)
				return
			}
		}
	}
}

var torControlRestartDelays = [...]time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second}

// restartAfterControlLoss retries a lost Tor control connection with the
// bounded delays required by PART 31. A successful Start creates the next
// monitor; after three failed starts the service remains unavailable until a
// separate restart trigger or server restart.
func (s *TorService) restartAfterControlLoss(ctx context.Context, serverPort int) {
	if err := s.stop(true); err != nil {
		s.logger.Warn("Error stopping Tor after control connection loss", map[string]interface{}{"error": err.Error()})
	}

	for attempt, delay := range torControlRestartDelays {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			s.clearRestartCancel()
			return
		case <-timer.C:
		}

		if err := s.Start(ctx, serverPort); err == nil {
			s.clearRestartCancel()
			s.logger.Info("Tor restarted successfully", map[string]interface{}{"attempt": attempt + 1})
			return
		} else {
			s.logger.Warn("Failed to restart Tor", map[string]interface{}{"attempt": attempt + 1, "error": err.Error()})
		}
	}

	s.mu.Lock()
	s.status = TorServiceStatusDisconnected
	s.mu.Unlock()
	s.clearRestartCancel()
}

func (s *TorService) clearRestartCancel() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.restartCancel != nil {
		s.restartCancel()
		s.restartCancel = nil
	}
}

// Stop shuts down the Tor service
func (s *TorService) Stop() error {
	return s.stop(false)
}

func (s *TorService) stop(preserveRestart bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !preserveRestart && s.restartCancel != nil {
		s.restartCancel()
		s.restartCancel = nil
	}

	// Cancel process monitoring per PART 31
	if s.monitorCancel != nil {
		s.monitorCancel()
		s.monitorCancel = nil
	}

	// Cancel any vanity generation
	if s.vanityCancel != nil {
		s.vanityCancel()
	}

	// Close dedicated Tor process (also tears down the hidden service)
	if s.torProcess != nil {
		s.logger.Info("Shutting down dedicated Tor process...", nil)
		if err := stopTor(s.torProcess); err != nil {
			s.logger.Warn("Error closing Tor", map[string]interface{}{"error": err.Error()})
		}
		s.torProcess = nil
		s.torControl = nil
	}
	s.dialer = nil

	// Close the dedicated PROXY-protocol loopback listener the hidden service
	// forwarded to; never persisted, so it is fully torn down on every stop.
	if s.proxyListener != nil {
		if err := s.proxyListener.Close(); err != nil {
			s.logger.Warn("Error closing tor proxy listener", map[string]interface{}{"error": err.Error()})
		}
		s.proxyListener = nil
	}
	s.torBackendPort = 0

	// Per AI.md PART 31: remove tor.pid when the Tor process is stopped
	_ = os.Remove(filepath.Join(s.dataDir, "tor.pid"))

	s.status = TorServiceStatusDisconnected
	return nil
}

// loadKeysFromDisk loads the Tor-generated v3 ed25519 hidden-service key pair
// from siteDir purely for read-only display (GetPublicKeyHex). Unlike
// loadOrGenerateKeys, this never generates or writes keys — Tor itself owns
// key generation for the torrc-declared hidden service.
func (s *TorService) loadKeysFromDisk(siteDir string) error {
	secretKeyPath := filepath.Join(siteDir, "hs_ed25519_secret_key")
	secretData, err := os.ReadFile(secretKeyPath)
	if err != nil {
		return fmt.Errorf("failed to read secret key: %w", err)
	}

	// Tor stores keys with a header "== ed25519v1-secret: type0 ==" (32 bytes) + expanded key
	var seed []byte
	if len(secretData) == 64 {
		seed = secretData[:32]
	} else if len(secretData) >= 96 {
		// Standard Tor format with header
		seed = secretData[32:64]
	} else {
		return fmt.Errorf("invalid secret key format")
	}

	s.privateKey = ed25519.NewKeyFromSeed(seed)
	s.publicKey = s.privateKey.Public().(ed25519.PublicKey)
	return nil
}

// loadOrGenerateKeys loads existing keys or generates new ones
func (s *TorService) loadOrGenerateKeys() error {
	siteDir := filepath.Join(s.dataDir, "site")
	secretKeyPath := filepath.Join(siteDir, "hs_ed25519_secret_key")
	publicKeyPath := filepath.Join(siteDir, "hs_ed25519_public_key")
	if err := s.loadExistingKeys(secretKeyPath); err != nil {
		return err
	}
	if len(s.privateKey) != 0 {
		return nil
	}

	// Generate new keys
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("failed to generate keys: %w", err)
	}

	s.privateKey = priv
	s.publicKey = pub

	// Save keys in Tor format
	// Secret key: "== ed25519v1-secret: type0 ==" header + expanded key
	header := []byte("== ed25519v1-secret: type0 ==\x00\x00\x00")
	secretData := append(header, priv.Seed()...)
	secretData = append(secretData, priv[32:]...)

	if err := os.WriteFile(secretKeyPath, secretData, 0600); err != nil {
		return fmt.Errorf("failed to write secret key: %w", err)
	}

	// Public key: "== ed25519v1-public: type0 ==" header + public key
	pubHeader := []byte("== ed25519v1-public: type0 ==\x00\x00\x00")
	pubData := append(pubHeader, pub...)
	if err := os.WriteFile(publicKeyPath, pubData, 0600); err != nil {
		return fmt.Errorf("failed to write public key: %w", err)
	}

	// Write hostname file
	hostname := s.generateOnionAddress() + "\n"
	hostnamePath := filepath.Join(siteDir, "hostname")
	if err := os.WriteFile(hostnamePath, []byte(hostname), 0600); err != nil {
		return fmt.Errorf("failed to write hostname: %w", err)
	}

	return nil
}

func (s *TorService) loadExistingKeys(secretKeyPath string) error {
	if _, err := os.Stat(secretKeyPath); err != nil {
		return nil
	}
	secretData, err := os.ReadFile(secretKeyPath)
	if err != nil {
		return fmt.Errorf("failed to read secret key: %w", err)
	}
	if len(secretData) < 64 {
		return nil
	}
	seed, err := torSecretKeySeed(secretData)
	if err != nil {
		return err
	}
	s.privateKey = ed25519.NewKeyFromSeed(seed)
	s.publicKey = s.privateKey.Public().(ed25519.PublicKey)
	return nil
}

func torSecretKeySeed(secretData []byte) ([]byte, error) {
	if len(secretData) == 64 {
		return secretData[:32], nil
	}
	if len(secretData) >= 96 {
		return secretData[32:64], nil
	}
	return nil, fmt.Errorf("invalid secret key format")
}

// generateOnionAddress generates .onion address from public key
// This implements the Tor v3 onion address format
func (s *TorService) generateOnionAddress() string {
	// Tor v3 address = base32(pubkey || checksum || version)
	// checksum = SHA3-256(".onion checksum" || pubkey || version)[:2]
	// version = 0x03

	version := byte(0x03)

	// Calculate checksum
	checksumInput := append([]byte(".onion checksum"), s.publicKey...)
	checksumInput = append(checksumInput, version)

	checksumSum := sha3.Sum256(checksumInput)
	checksum := checksumSum[:2]

	// Build address bytes
	addressBytes := append([]byte{}, s.publicKey...)
	addressBytes = append(addressBytes, checksum...)
	addressBytes = append(addressBytes, version)

	// Base32 encode (lowercase, no padding)
	address := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(addressBytes))

	return address + ".onion"
}

// GetOnionAddress returns the current .onion address
func (s *TorService) GetOnionAddress() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.onionAddress
}

// GetProxyListener returns the dedicated PROXY-protocol-aware loopback
// listener the hidden service forwards to (torrc HiddenServicePort), for the
// caller to serve through the same handler chain as clearnet traffic. Nil
// when Tor is not running (no binary found, or Start has not succeeded).
func (s *TorService) GetProxyListener() net.Listener {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.proxyListener
}

// GetStatus returns the current service status
func (s *TorService) GetStatus() TorServiceStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status
}

// GetUptime returns the service uptime as a string
func (s *TorService) GetUptime() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.uptimeLocked(time.Now())
}

func (s *TorService) uptimeLocked(now time.Time) string {
	if s.status != TorServiceStatusConnected {
		return "0s"
	}

	uptime := now.Sub(s.startTime)
	hours := int(uptime.Hours())
	minutes := int(uptime.Minutes()) % 60
	seconds := int(uptime.Seconds()) % 60

	if hours >= 24 {
		days := hours / 24
		hours = hours % 24
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	}
	return fmt.Sprintf("%dh %dm %ds", hours, minutes, seconds)
}

// IsEnabled reports whether Tor is configured and a Tor executable is available.
// It is independent of the asynchronous startup state.
func (s *TorService) IsEnabled() bool {
	s.mu.RLock()
	cfg := s.torConfig
	s.mu.RUnlock()
	return cfg != nil && cfg.Enabled && findTorBinary(cfg) != ""
}

// IsAvailable reports whether a Tor executable can be found for this service.
func (s *TorService) IsAvailable() bool {
	s.mu.RLock()
	cfg := s.torConfig
	s.mu.RUnlock()
	return findTorBinary(cfg) != ""
}

// IsRunning returns whether Tor process is actually running
func (s *TorService) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.torProcess != nil && s.status == TorServiceStatusConnected
}

// IsStarting returns whether Tor is still bootstrapping (not yet connected)
func (s *TorService) IsStarting() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status == TorServiceStatusStarting
}

// GetStatusString returns a human-readable status string for display
func (s *TorService) GetStatusString() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	switch s.status {
	case TorServiceStatusConnected:
		return "connected"
	case TorServiceStatusStarting:
		return "starting"
	case TorServiceStatusError:
		return "error"
	case TorServiceStatusNoTorBinary:
		return "no-binary"
	default:
		return "disconnected"
	}
}

// RegenerateAddress generates a new random .onion address
// This deletes existing keys and generates new ones
func (s *TorService) RegenerateAddress() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	siteDir := filepath.Join(s.dataDir, "site")

	// Delete existing keys
	_ = os.Remove(filepath.Join(siteDir, "hs_ed25519_secret_key"))
	_ = os.Remove(filepath.Join(siteDir, "hs_ed25519_public_key"))
	_ = os.Remove(filepath.Join(siteDir, "hostname"))

	// Generate new keys
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("failed to generate new keys: %w", err)
	}

	s.privateKey = priv
	s.publicKey = pub

	// Save new keys
	header := []byte("== ed25519v1-secret: type0 ==\x00\x00\x00")
	secretData := append(header, priv.Seed()...)
	secretData = append(secretData, priv[32:]...)

	if err := os.WriteFile(filepath.Join(siteDir, "hs_ed25519_secret_key"), secretData, 0600); err != nil {
		return fmt.Errorf("failed to write new secret key: %w", err)
	}

	pubHeader := []byte("== ed25519v1-public: type0 ==\x00\x00\x00")
	pubData := append(pubHeader, pub...)
	if err := os.WriteFile(filepath.Join(siteDir, "hs_ed25519_public_key"), pubData, 0600); err != nil {
		return fmt.Errorf("failed to write new public key: %w", err)
	}

	// Update onion address
	s.onionAddress = s.generateOnionAddress()

	// Write new hostname
	hostname := s.onionAddress + "\n"
	if err := os.WriteFile(filepath.Join(siteDir, "hostname"), []byte(hostname), 0600); err != nil {
		return fmt.Errorf("failed to write new hostname: %w", err)
	}

	return nil
}

// GenerateVanityAddress starts background generation of a vanity address
// maxPrefixLength is limited to 6 characters per AI.md PART 31
func (s *TorService) GenerateVanityAddress(prefix string, requestedWorkers ...int) error {
	prefix, workers, err := validateVanityGeneration(prefix, requestedWorkers)
	if err != nil {
		return err
	}
	return s.startVanityGeneration(prefix, workers)
}

func validateVanityGeneration(prefix string, requestedWorkers []int) (string, int, error) {
	prefix = strings.ToLower(prefix)
	if len(prefix) == 0 {
		return "", 0, fmt.Errorf("prefix is required")
	}
	if len(prefix) > 6 {
		return "", 0, fmt.Errorf("prefix too long (max 6 characters for built-in generation)")
	}
	for _, c := range prefix {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz234567", c) {
			return "", 0, fmt.Errorf("invalid character '%c' in prefix (must be a-z or 2-7)", c)
		}
	}
	workers := runtime.NumCPU() - 1
	if workers < 1 {
		workers = 1
	}
	if len(requestedWorkers) > 0 && requestedWorkers[0] > 0 {
		workers = requestedWorkers[0]
	} else if len(requestedWorkers) > 0 && requestedWorkers[0] < 0 {
		return "", 0, fmt.Errorf("workers must be between 1 and %d", runtime.NumCPU())
	}
	if workers > runtime.NumCPU() {
		return "", 0, fmt.Errorf("workers must be between 1 and %d", runtime.NumCPU())
	}
	return prefix, workers, nil
}

func (s *TorService) startVanityGeneration(prefix string, workers int) error {
	s.mu.Lock()
	if s.vanityStatus != nil && s.vanityStatus.Active {
		activePrefix := s.vanityStatus.Prefix
		s.mu.Unlock()
		return fmt.Errorf("vanity search already running for prefix %q", activePrefix)
	}

	s.vanityCtx, s.vanityCancel = context.WithCancel(context.Background())
	s.vanityStatus = &VanityStatus{
		Active:    true,
		Prefix:    prefix,
		StartTime: time.Now(),
		Attempts:  0,
		Workers:   workers,
	}

	ctx := s.vanityCtx
	s.mu.Unlock()

	// Start background generation
	for worker := 0; worker < workers; worker++ {
		go s.runVanityGeneration(ctx, prefix)
	}

	return nil
}

// runVanityGeneration runs the vanity address generation in background
func (s *TorService) runVanityGeneration(ctx context.Context, prefix string) {
	var attempts int64
	for {
		select {
		case <-ctx.Done():
			s.finishVanityGeneration(0)
			return
		default:
			pub, priv, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				continue
			}
			address := vanityAddress(pub)
			attempts++
			if attempts%10000 == 0 {
				s.updateVanityProgress(10000)
			}
			if strings.HasPrefix(address, prefix) && s.saveVanityCandidate(address, pub, priv, attempts) {
				return
			}
		}
	}
}

func vanityAddress(publicKey ed25519.PublicKey) string {
	version := byte(0x03)
	checksumInput := append([]byte(".onion checksum"), publicKey...)
	checksumSum := sha3.Sum256(append(checksumInput, version))
	addressBytes := append([]byte{}, publicKey...)
	addressBytes = append(addressBytes, checksumSum[:2]...)
	addressBytes = append(addressBytes, version)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(addressBytes))
}

func (s *TorService) updateVanityProgress(attempts int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vanityStatus == nil {
		return
	}
	elapsed := time.Since(s.vanityStatus.StartTime).Seconds()
	s.vanityStatus.Attempts += attempts
	s.vanityStatus.ElapsedTime = time.Duration(elapsed * float64(time.Second)).Round(time.Second).String()
	s.vanityStatus.ElapsedSeconds = elapsed
	if elapsed > 0 {
		s.vanityStatus.Rate = float64(s.vanityStatus.Attempts) / elapsed
	}
}

func (s *TorService) saveVanityCandidate(address string, publicKey ed25519.PublicKey, privateKey ed25519.PrivateKey, attempts int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vanityStatus == nil || !s.vanityStatus.Active {
		return true
	}
	if err := writeVanityCandidate(s.dataDir, address, publicKey, privateKey); err != nil {
		return false
	}
	s.finishVanityGenerationLocked(attempts % 10000)
	return true
}

func writeVanityCandidate(dataDir, address string, publicKey ed25519.PublicKey, privateKey ed25519.PrivateKey) error {
	candidateRoot := filepath.Join(dataDir, "vanity")
	if err := os.MkdirAll(candidateRoot, 0700); err != nil {
		return err
	}
	candidateDir, err := os.MkdirTemp(candidateRoot, ".candidate-")
	if err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(candidateDir)
		}
	}()
	if err := os.Chmod(candidateDir, 0700); err != nil {
		return err
	}
	if err := writeVanityKeyFiles(candidateDir, address, publicKey, privateKey); err != nil {
		return err
	}
	if err := os.Rename(candidateDir, filepath.Join(candidateRoot, address+".onion")); err != nil {
		return err
	}
	published = true
	return nil
}

func writeVanityKeyFiles(directory, address string, publicKey ed25519.PublicKey, privateKey ed25519.PrivateKey) error {
	secretData := append([]byte("== ed25519v1-secret: type0 ==\x00\x00\x00"), privateKey.Seed()...)
	secretData = append(secretData, privateKey[32:]...)
	if err := os.WriteFile(filepath.Join(directory, "hs_ed25519_secret_key"), secretData, 0600); err != nil {
		return err
	}
	publicData := append([]byte("== ed25519v1-public: type0 ==\x00\x00\x00"), publicKey...)
	if err := os.WriteFile(filepath.Join(directory, "hs_ed25519_public_key"), publicData, 0600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "hostname"), []byte(address+".onion\n"), 0600)
}

func (s *TorService) finishVanityGeneration(attempts int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishVanityGenerationLocked(attempts)
}

func (s *TorService) finishVanityGenerationLocked(attempts int64) {
	if s.vanityStatus == nil {
		return
	}
	s.vanityStatus.Active = false
	s.vanityStatus.Attempts += attempts
	elapsed := time.Since(s.vanityStatus.StartTime).Seconds()
	s.vanityStatus.ElapsedTime = time.Duration(elapsed * float64(time.Second)).Round(time.Second).String()
	s.vanityStatus.ElapsedSeconds = elapsed
	if elapsed > 0 {
		s.vanityStatus.Rate = float64(s.vanityStatus.Attempts) / elapsed
	}
	if s.vanityCancel != nil {
		s.vanityCancel()
	}
}

// CancelVanityGeneration cancels any in-progress vanity generation
func (s *TorService) CancelVanityGeneration() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.vanityCancel != nil {
		s.vanityCancel()
		s.vanityCancel = nil
	}
}

// GetVanityStatus returns the current vanity generation status
func (s *TorService) GetVanityStatus() *VanityStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.vanityStatus == nil {
		return nil
	}

	// Return a copy
	return &VanityStatus{
		Active:         s.vanityStatus.Active,
		Prefix:         s.vanityStatus.Prefix,
		StartTime:      s.vanityStatus.StartTime,
		Attempts:       s.vanityStatus.Attempts,
		ElapsedTime:    s.vanityStatus.ElapsedTime,
		Workers:        s.vanityStatus.Workers,
		Rate:           s.vanityStatus.Rate,
		ElapsedSeconds: s.vanityStatus.ElapsedSeconds,
	}
}

// GetVanityCandidates returns persisted vanity hostnames waiting to be applied.
func (s *TorService) GetVanityCandidates() []string {
	candidates := make([]string, 0)
	appendHostname := func(hostnamePath string) {
		data, err := os.ReadFile(hostnamePath)
		if err == nil {
			if address := strings.TrimSpace(string(data)); address != "" {
				candidates = append(candidates, address)
			}
		}
	}
	appendHostname(filepath.Join(s.dataDir, "vanity_pending", "hostname"))
	entries, err := os.ReadDir(filepath.Join(s.dataDir, "vanity"))
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				appendHostname(filepath.Join(s.dataDir, "vanity", entry.Name(), "hostname"))
			}
		}
	}
	return candidates
}

// GetControlStatus returns the canonical internal Tor status payload.
func (s *TorService) GetControlStatus() map[string]interface{} {
	s.mu.RLock()
	process := s.torProcess
	connection := s.torControl
	status := s.status
	bootstrap := s.bootstrapPercent
	address := s.onionAddress
	var vanity *VanityStatus
	if s.vanityStatus != nil {
		copy := *s.vanityStatus
		vanity = &copy
	}
	s.mu.RUnlock()

	result := newTorControlStatus(process, status, bootstrap, address)
	addTorControlConnectionStatus(result, connection)
	addTorVanityStatus(result, vanity, s.GetVanityCandidates)
	return result
}

func newTorControlStatus(process *torProcess, status TorServiceStatus, bootstrap int, address string) map[string]interface{} {
	running := process != nil && process.cmd != nil && process.cmd.Process != nil && status == TorServiceStatusConnected
	if running {
		bootstrap = 100
	}
	result := map[string]interface{}{
		"running":             running,
		"version":             "",
		"bootstrap_percent":   bootstrap,
		"circuit_established": false,
		"vanity": map[string]interface{}{
			"state": "idle",
		},
	}
	if running {
		result["pid"] = process.cmd.Process.Pid
		if address != "" {
			result["onion_address"] = address
		}
	}
	return result
}

func addTorControlConnectionStatus(result map[string]interface{}, connection *control.Conn) {
	if connection != nil {
		if versionInfo, err := connection.GetInfo("version"); err == nil {
			for _, item := range versionInfo {
				if item.Key == "version" {
					result["version"] = item.Val
					break
				}
			}
		}
		if circuitInfo, err := connection.GetInfo("circuit-status"); err == nil {
			for _, item := range circuitInfo {
				if strings.Contains(item.Val, " BUILT ") {
					result["circuit_established"] = true
					break
				}
			}
		}
	}
}

func addTorVanityStatus(result map[string]interface{}, vanity *VanityStatus, getCandidates func() []string) {
	if vanity != nil {
		state := "idle"
		if vanity.Active {
			state = "running"
		} else if len(getCandidates()) > 0 {
			state = "found"
		}
		result["vanity"] = map[string]interface{}{
			"state":           state,
			"prefix":          vanity.Prefix,
			"workers":         vanity.Workers,
			"attempts":        vanity.Attempts,
			"rate":            vanity.Rate,
			"elapsed_seconds": vanity.ElapsedSeconds,
			"candidates":      getCandidates(),
		}
	} else if candidates := getCandidates(); len(candidates) > 0 {
		result["vanity"] = map[string]interface{}{"state": "found", "candidates": candidates}
	}
}

// ApplyVanityAddress atomically activates a unique candidate address.
func (s *TorService) ApplyVanityAddress(requestedAddress ...string) error {
	candidate, sourceDir, err := s.resolveVanityCandidate(requestedAddress)
	if err != nil {
		return err
	}
	wasRunning, err := s.stopTorBeforeVanityApply()
	if err != nil {
		return err
	}
	if err := s.replaceVanityKeys(sourceDir); err != nil {
		return err
	}
	return s.restartTorWithVanityAddress(wasRunning, candidate)
}

func (s *TorService) resolveVanityCandidate(requestedAddress []string) (string, string, error) {
	candidates := s.GetVanityCandidates()
	wanted := ""
	if len(requestedAddress) > 0 {
		wanted = strings.TrimSpace(requestedAddress[0])
	}
	matches := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		bare := strings.TrimSuffix(candidate, ".onion")
		if wanted == "" || strings.HasPrefix(bare, strings.TrimSuffix(wanted, ".onion")) || strings.HasPrefix(candidate, wanted) {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 0 {
		return "", "", fmt.Errorf("no matching vanity candidate found; candidates: %s", strings.Join(candidates, ", "))
	}
	if len(matches) > 1 {
		return "", "", fmt.Errorf("vanity candidate prefix is ambiguous; candidates: %s", strings.Join(matches, ", "))
	}
	candidate := matches[0]
	sourceDir := filepath.Join(s.dataDir, "vanity", candidate)
	if _, err := os.Stat(filepath.Join(sourceDir, "hs_ed25519_secret_key")); err != nil {
		if _, legacyErr := os.Stat(filepath.Join(s.dataDir, "vanity_pending", "hs_ed25519_secret_key")); legacyErr == nil {
			sourceDir = filepath.Join(s.dataDir, "vanity_pending")
		} else {
			return "", "", fmt.Errorf("vanity candidate keys are unavailable: %w", err)
		}
	}
	return candidate, sourceDir, nil
}

func (s *TorService) stopTorBeforeVanityApply() (bool, error) {
	s.mu.RLock()
	wasRunning := s.torProcess != nil && s.serverPort > 0
	s.mu.RUnlock()
	if wasRunning {
		if err := s.Stop(); err != nil {
			return false, fmt.Errorf("stop Tor before applying vanity address: %w", err)
		}
	}
	return wasRunning, nil
}

func (s *TorService) replaceVanityKeys(sourceDir string) error {
	s.mu.Lock()
	siteDir := filepath.Join(s.dataDir, "site")
	backupDir := filepath.Join(s.dataDir, "backup_"+time.Now().Format("20060102150405"))
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("create onion key backup: %w", err)
	}
	backupSiteDir := filepath.Join(backupDir, "site")
	if err := os.Rename(siteDir, backupSiteDir); err != nil && !os.IsNotExist(err) {
		s.mu.Unlock()
		return fmt.Errorf("backup onion keys: %w", err)
	}
	if err := os.Rename(sourceDir, siteDir); err != nil {
		_ = os.Rename(backupSiteDir, siteDir)
		s.mu.Unlock()
		return fmt.Errorf("apply vanity candidate: %w", err)
	}
	if err := os.Chmod(siteDir, 0700); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("secure applied vanity directory: %w", err)
	}
	if err := s.loadOrGenerateKeys(); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("load applied vanity keys: %w", err)
	}
	s.mu.Unlock()
	return nil
}

func (s *TorService) restartTorWithVanityAddress(wasRunning bool, candidate string) error {
	if wasRunning {
		if err := s.Start(context.Background(), s.serverPort); err != nil {
			return fmt.Errorf("restart Tor after applying vanity address: %w", err)
		}
		if s.GetOnionAddress() != candidate {
			return fmt.Errorf("tor hostname mismatch after applying vanity address: expected %s, got %s", candidate, s.GetOnionAddress())
		}
	}
	return nil
}

// ImportKeys imports externally generated keys
func (s *TorService) ImportKeys(secretKey []byte) error {
	s.mu.RLock()
	wasRunning := s.torProcess != nil && s.serverPort > 0
	serverPort := s.serverPort
	s.mu.RUnlock()
	if wasRunning {
		if err := s.Stop(); err != nil {
			return fmt.Errorf("stop Tor before importing keys: %w", err)
		}
	}
	if err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		siteDir := filepath.Join(s.dataDir, "site")
		if len(secretKey) < 64 {
			return fmt.Errorf("invalid key format (too short)")
		}
		backupDir := filepath.Join(s.dataDir, "backup_"+time.Now().Format("20060102150405"))
		if err := os.MkdirAll(backupDir, 0700); err != nil {
			return fmt.Errorf("create onion key backup: %w", err)
		}
		for _, name := range []string{"hs_ed25519_secret_key", "hs_ed25519_public_key", "hostname"} {
			if err := copyFile(filepath.Join(siteDir, name), filepath.Join(backupDir, name)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("backup onion key %s: %w", name, err)
			}
		}
		if err := os.WriteFile(filepath.Join(siteDir, "hs_ed25519_secret_key"), secretKey, 0600); err != nil {
			return fmt.Errorf("failed to write secret key: %w", err)
		}
		if err := s.loadOrGenerateKeys(); err != nil {
			return err
		}
		s.onionAddress = s.generateOnionAddress()
		hostname := s.onionAddress + "\n"
		if err := os.WriteFile(filepath.Join(siteDir, "hostname"), []byte(hostname), 0600); err != nil {
			return fmt.Errorf("failed to write hostname: %w", err)
		}
		return nil
	}(); err != nil {
		return err
	}
	if wasRunning {
		if err := s.Start(context.Background(), serverPort); err != nil {
			return fmt.Errorf("restart Tor after importing keys: %w", err)
		}
	}
	return nil
}

// GetInfo returns current Tor service info for API/status
func (s *TorService) GetInfo() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.infoLocked(time.Now())
}

func (s *TorService) infoLocked(now time.Time) map[string]interface{} {
	// A generated onion key is retained for later use, but without the Tor
	// binary the hidden-service feature is disabled per AI.md PART 31.
	enabled := s.status != TorServiceStatusDisabled && s.status != TorServiceStatusNoTorBinary

	info := map[string]interface{}{
		"enabled": enabled,
		"status":  string(s.status),
	}

	if enabled {
		info["onion_address"] = s.onionAddress
		if s.status == TorServiceStatusConnected {
			info["uptime"] = s.uptimeLocked(now)
			info["process_running"] = true
		}
	}

	// Outbound network status per PART 31
	outboundConfigured := s.torConfig != nil && s.torConfig.UseNetwork
	outboundActive := s.dialer != nil
	info["outbound"] = map[string]interface{}{
		"configured": outboundConfigured,
		"active":     outboundActive,
	}
	if outboundActive {
		info["outbound"].(map[string]interface{})["note"] = "Engine queries are being anonymized through Tor"
	} else if outboundConfigured {
		info["outbound"].(map[string]interface{})["note"] = "Configured but not active (Tor not running)"
	}

	if s.vanityStatus != nil && s.vanityStatus.Active {
		info["vanity_generation"] = map[string]interface{}{
			"active":       true,
			"prefix":       s.vanityStatus.Prefix,
			"attempts":     s.vanityStatus.Attempts,
			"elapsed_time": s.vanityStatus.ElapsedTime,
		}
	}

	return info
}

// GetPublicKeyHex returns the public key as hex string
func (s *TorService) GetPublicKeyHex() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return hex.EncodeToString(s.publicKey)
}

// Restart restarts the Tor service with new configuration
func (s *TorService) Restart(ctx context.Context) error {
	serverPort := s.serverPort
	if err := s.Stop(); err != nil {
		return err
	}
	return s.Start(ctx, serverPort)
}

// TestConnectionResult holds the result of a Tor connection test
type TestConnectionResult struct {
	Connected    bool   `json:"connected"`
	OnionAddress string `json:"onion_address,omitempty"`
	Status       string `json:"status"`
	Message      string `json:"message"`
}

// TestConnection tests if the Tor hidden service is working
func (s *TorService) TestConnection() *TestConnectionResult {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := &TestConnectionResult{
		Status: string(s.status),
	}

	// Check if Tor is running
	if s.status != TorServiceStatusConnected {
		result.Message = fmt.Sprintf("Tor is not connected (status: %s)", s.status)
		return result
	}

	// Check if we have an onion address
	if s.onionAddress == "" {
		result.Message = "Tor is running but no onion address is available"
		return result
	}

	// Check if Tor instance is active
	if s.torProcess == nil {
		result.Message = "Tor process is not running"
		return result
	}

	// All checks passed
	result.Connected = true
	result.OnionAddress = s.onionAddress
	result.Message = "Tor hidden service is running and accessible"
	return result
}

// copyFile copies a file from src to dst
func copyFile(src, dst string) error {
	sourceFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = sourceFile.Close() }()

	destFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { _ = destFile.Close() }()

	_, err = io.Copy(destFile, sourceFile)
	return err
}

// findTorBinary locates the Tor executable per AI.md PART 31 in priority order:
// 1) the configured tor.binary path, 2) the PATH, 3) OS common locations.
// Returns an empty string when Tor is not found (caller falls back to key-only mode).
func findTorBinary(cfg *config.TorConfig) string {
	if cfg != nil && cfg.Binary != "" {
		if _, err := os.Stat(cfg.Binary); err == nil {
			return cfg.Binary
		}
	}
	if p, err := exec.LookPath("tor"); err == nil {
		return p
	}
	var candidates []string
	switch runtime.GOOS {
	case "linux":
		candidates = []string{"/usr/bin/tor", "/usr/sbin/tor", "/usr/local/bin/tor"}
	case "darwin":
		candidates = []string{"/usr/local/bin/tor", "/opt/homebrew/bin/tor"}
	case "windows":
		candidates = []string{`C:\Program Files\Tor\tor.exe`}
	default:
		candidates = []string{"/usr/local/bin/tor"}
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// buildTorrc generates a torrc configuration file content from TorConfig
// settings plus the hidden-service directory and dedicated backend port.
// Per PART 31: NEVER uses default ports 9050/9051.
// The hidden service itself is declared HERE via HiddenServiceDir/
// HiddenServiceVersion/HiddenServicePort/HiddenServiceExportCircuitID —
// NOT via the ADD_ONION control command. Tor generates and persists the
// v3 ed25519 key + hostname file under hsDir on its own.
// ControlPort is explicit `127.0.0.1:auto` — never a fixed/default port.
// torrcTemplate contains the fixed ordered directives required by AI.md PART 31.
const torrcTemplate = `# ============================================================
# Tor Configuration - Generated by vidveil server binary
# Per AI.md PART 31: NEVER uses default ports 9050/9051
# ControlPort uses 127.0.0.1:auto — never a fixed/default control port
# ============================================================

# Isolated runtime directory, control-port discovery and cookie authentication
DataDirectory %s
# Control port: always localhost auto, never a fixed/default port
ControlPort 127.0.0.1:auto
ControlPortWriteToFile %s
CookieAuthentication 1
DisableNetwork 1
__OwningControllerProcess %d

# SOCKS port: 0 = hidden service only; auto = also enable outbound
# NEVER uses default port 9050 — runtime detection only
%s

# Security
SafeLogging %s
%s

# Circuit management
MaxCircuitDirtiness 600
MaxClientCircuitsPending %d
LearnCircuitBuildTimeout 0
CircuitBuildTimeout %d

# Bandwidth limits (per second)
BandwidthRate %s
BandwidthBurst %s
%s

# Not a relay or exit node
ExitRelay 0
ExitPolicy reject *:*
ORPort 0
DirPort 0

# Hidden service — declared via HiddenServiceDir/HiddenServicePort, not
# ADD_ONION. Tor generates/persists the v3 ed25519 key + hostname here.
# HiddenServiceExportCircuitID prepends an HAProxy PROXY protocol v1
# header (opaque per-circuit ID, not a real client IP) to every backend
# connection, parsed by the app's dedicated loopback listener.
HiddenServiceDir %s
HiddenServiceVersion 3
HiddenServiceNumIntroductionPoints %d
HiddenServiceMaxStreams %d
HiddenServiceMaxStreamsCloseCircuit %d
HiddenServicePort %d 127.0.0.1:%d
HiddenServiceExportCircuitID haproxy
HiddenServiceSingleHopMode 0

# Lightweight vanguards protection for the hidden service (per AI.md PART 31)
VanguardsLiteEnabled 1

# Faster startup
FetchDirInfoEarly 1
FetchDirInfoExtraEarly 1

# Security hardening
DisableDebuggerAttachment 1
`

func buildTorrc(cfg *config.TorConfig, hsDir string, torBackendPort int, logFile string) string {
	if cfg == nil {
		cfg = &config.TorConfig{}
		*cfg = config.DefaultTorConfig()
	}

	// SocksPort is enabled only for server-wide outbound routing.
	// "auto" = Tor picks available high port at runtime (never saved)
	var socksConfig string
	if cfg.UseNetwork {
		socksConfig = "SocksPort 127.0.0.1:auto\nSocksPolicy accept 127.0.0.1"
	} else {
		socksConfig = "SocksPort 0"
	}

	// Tor log file per AI.md PART 31 storage table: {log_dir}/tor.log
	var logConfig string
	if logFile != "" {
		logConfig = fmt.Sprintf("\n# Tor log file — always {log_dir}/tor.log, never a hardcoded path\nLog notice file %s", logFile)
	}

	accountingConfig := fmt.Sprintf(`
# Monthly bandwidth limit
AccountingStart month 1 00:00
AccountingMax %s`, torMaxMonthlyBandwidth)

	return fmt.Sprintf(torrcTemplate,
		filepath.Dir(hsDir),
		filepath.Join(filepath.Dir(hsDir), "control_port"),
		os.Getpid(),
		socksConfig,
		torSafeLogging,
		logConfig,
		torMaxCircuits,
		torCircuitTimeout,
		torBandwidthRate,
		torBandwidthBurst,
		accountingConfig,
		hsDir,
		torNumIntroPoints,
		torMaxStreamsPerCircuit,
		torMaxStreamsCloseCircuit,
		torVirtualPort,
		torBackendPort,
	)
}

// ensureTorrc (re)writes the torrc file every startup. Unlike a persistent
// config file, torrc here is fully derived state — the .onion identity
// persists via the v3 ed25519 keys under HiddenServiceDir, not via torrc
// content, so regenerating and overwriting torrc on every start is always
// safe (and required, since the backend port changes every process start).
// Returns true if the file did not previously exist.
func ensureTorrc(torrcPath string, content string) (bool, error) {
	dir := filepath.Dir(torrcPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, fmt.Errorf("create torrc dir: %w", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return false, fmt.Errorf("secure torrc dir: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chown(dir, os.Getuid(), os.Getgid()); err != nil {
			return false, fmt.Errorf("set torrc dir ownership: %w", err)
		}
	}

	info, statErr := os.Lstat(torrcPath)
	existed := statErr == nil
	if statErr != nil && !os.IsNotExist(statErr) {
		return false, fmt.Errorf("inspect torrc: %w", statErr)
	}
	if existed && !info.Mode().IsRegular() {
		return false, fmt.Errorf("torrc path is not a regular file")
	}

	if err := os.WriteFile(torrcPath, []byte(content), 0600); err != nil {
		return false, fmt.Errorf("write torrc: %w", err)
	}

	if runtime.GOOS != "windows" {
		if err := os.Chown(torrcPath, os.Getuid(), os.Getgid()); err != nil {
			return false, fmt.Errorf("set torrc ownership: %w", err)
		}
	}
	if err := os.Chmod(torrcPath, 0600); err != nil {
		return false, fmt.Errorf("secure torrc: %w", err)
	}

	return !existed, nil
}

func ensureTorLog(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chown(path, os.Getuid(), os.Getgid()); err != nil {
			return err
		}
	}
	return os.Chmod(path, 0600)
}

func enforceTorPrivatePath(path string, directory bool) error {
	mode := os.FileMode(0600)
	if directory {
		mode = 0700
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing Tor symlink path %s", path)
	}
	if info.Mode().Perm() != mode {
		if err := os.Chmod(path, mode); err != nil {
			if info.Mode().Perm()&0077 != 0 {
				return fmt.Errorf("secure Tor path %s: %w", path, err)
			}
			if writableErr := verifyTorPathWritable(path, directory); writableErr != nil {
				return fmt.Errorf("verify already-private Tor path %s: %w", path, writableErr)
			}
		}
	}
	return verifyTorPathWritable(path, directory)
}

func verifyTorPathWritable(path string, directory bool) error {
	if directory {
		file, err := os.CreateTemp(path, ".write-check-*")
		if err != nil {
			return err
		}
		name := file.Name()
		if err := file.Close(); err != nil {
			_ = os.Remove(name)
			return err
		}
		return os.Remove(name)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	return file.Close()
}

// newTorBackendListener allocates the dedicated PROXY-protocol-aware
// loopback listener the hidden service forwards to (torrc HiddenServicePort).
// Never persisted to server.yml — a fresh random port in 64000-64999 is
// selected on every process start, matching the server's own random-port
// scheme. The returned listener parses the HAProxy PROXY protocol v1 header
// Tor prepends to every backend connection (HiddenServiceExportCircuitID).
func newTorBackendListener() (net.Listener, int, error) {
	const minPort = 64000
	const maxPort = 64999
	const maxAttempts = 50

	span := big.NewInt(int64(maxPort - minPort + 1))
	var lastErr error
	for i := 0; i < maxAttempts; i++ {
		n, err := rand.Int(rand.Reader, span)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to select random tor backend port: %w", err)
		}
		port := minPort + int(n.Int64())
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			lastErr = err
			continue
		}
		return &proxyproto.Listener{Listener: ln}, port, nil
	}
	return nil, 0, fmt.Errorf("failed to find an available tor backend port after %d attempts: %w", maxAttempts, lastErr)
}
