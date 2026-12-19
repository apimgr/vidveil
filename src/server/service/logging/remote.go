// SPDX-License-Identifier: MIT
package logging

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/vidveil/src/common/urlutil"
	"github.com/apimgr/vidveil/src/config"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var remoteDroppedEvents = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "vidveil_remote_log_dropped_events_total",
	Help: "Remote log events dropped because a bounded delivery queue was full.",
}, []string{"sink"})

var remoteLabelName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

type remoteLogEvent struct {
	timestamp time.Time
	level     string
	category  string
	message   string
	fields    map[string]interface{}
}

type remotePipeline struct {
	queueMu     sync.RWMutex
	statusMu    sync.RWMutex
	sink        string
	queue       chan remoteLogEvent
	batchSize   int
	flushEvery  time.Duration
	send        func([]remoteLogEvent) error
	done        chan struct{}
	lastWarn    atomic.Int64
	state       atomic.Value
	lastSuccess atomic.Int64
	lastFailure atomic.Value
}

func newRemotePipeline(sink string, capacity, batchSize int, flushEvery time.Duration, send func([]remoteLogEvent) error) *remotePipeline {
	p := &remotePipeline{sink: sink, queue: make(chan remoteLogEvent, capacity), batchSize: batchSize, flushEvery: flushEvery, send: send, done: make(chan struct{})}
	p.state.Store("idle")
	p.lastFailure.Store("")
	go p.run()
	return p
}

func (p *remotePipeline) enqueue(event remoteLogEvent) {
	p.queueMu.RLock()
	defer p.queueMu.RUnlock()
	select {
	case p.queue <- event:
	default:
		remoteDroppedEvents.WithLabelValues(p.sink).Inc()
		p.warn("WARN remote_log.queue_full sink=%s dropped_newest=true\n", p.sink)
	}
}

func (p *remotePipeline) deliveryStatus() (string, int, time.Time, string) {
	p.statusMu.RLock()
	defer p.statusMu.RUnlock()
	state, _ := p.state.Load().(string)
	failure, _ := p.lastFailure.Load().(string)
	var succeeded time.Time
	if stamp := p.lastSuccess.Load(); stamp > 0 {
		succeeded = time.Unix(0, stamp).UTC()
	}
	return state, len(p.queue), succeeded, failure
}

func (p *remotePipeline) markSending() {
	p.statusMu.Lock()
	p.state.Store("sending")
	p.statusMu.Unlock()
}

func (p *remotePipeline) markFailure(err error) {
	failure := remoteFailureCode(err)
	p.statusMu.Lock()
	p.lastFailure.Store(failure)
	p.state.Store("error")
	p.statusMu.Unlock()
}

func (p *remotePipeline) markSuccess() {
	success := time.Now().UTC().UnixNano()
	p.statusMu.Lock()
	p.lastFailure.Store("")
	p.lastSuccess.Store(success)
	p.state.Store("idle")
	p.statusMu.Unlock()
}

func (p *remotePipeline) warn(format string, values ...interface{}) {
	now := time.Now().UnixNano()
	last := p.lastWarn.Load()
	if now-last >= int64(time.Minute) && p.lastWarn.CompareAndSwap(last, now) {
		fmt.Fprintf(os.Stderr, format, values...)
	}
}

func (p *remotePipeline) close() {
	p.queueMu.Lock()
	close(p.queue)
	p.queueMu.Unlock()
	<-p.done
}

func closeRemotePipelines(lokiSink, syslogSink *remotePipeline) {
	if lokiSink != nil {
		lokiSink.close()
	}
	if syslogSink != nil {
		syslogSink.close()
	}
}

func (p *remotePipeline) run() {
	defer close(p.done)
	ticker := time.NewTicker(p.flushEvery)
	defer ticker.Stop()
	batch := make([]remoteLogEvent, 0, p.batchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		p.markSending()
		if err := retryRemoteSend(p.send, batch); err != nil {
			p.markFailure(err)
			p.warn("WARN remote_log.delivery_failed sink=%s error=%q\n", p.sink, sanitizeLogText(err.Error()))
		} else {
			p.markSuccess()
		}
		batch = batch[:0]
	}
	for {
		select {
		case event, ok := <-p.queue:
			if !ok {
				for {
					select {
					case event, ok := <-p.queue:
						if !ok {
							flush()
							return
						}
						batch = append(batch, event)
						if len(batch) >= p.batchSize {
							flush()
						}
					default:
						flush()
						return
					}
				}
			}
			batch = append(batch, event)
			if len(batch) >= p.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func remoteFailureCode(err error) string {
	var status remoteHTTPStatusError
	if errors.As(err, &status) {
		switch {
		case status.statusCode == http.StatusTooManyRequests:
			return "http_429"
		case status.statusCode >= 500:
			return "http_5xx"
		default:
			return "http_4xx"
		}
	}
	return "transport_error"
}

func retryRemoteSend(send func([]remoteLogEvent) error, batch []remoteLogEvent) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if err = send(batch); err == nil {
			return nil
		}
		var statusErr remoteHTTPStatusError
		if errors.As(err, &statusErr) && !statusErr.retryable() {
			return err
		}
		if attempt < 4 {
			time.Sleep(100 * time.Millisecond * time.Duration(1<<attempt))
		}
	}
	return err
}

func (l *AppLogger) startRemoteSinks() error {
	return l.ReloadRemoteSinks(l.appConfig)
}

func (l *AppLogger) ReloadRemoteSinks(appConfig *config.AppConfig) error {
	if appConfig == nil {
		return nil
	}
	remote := appConfig.Server.Logs.Remote
	l.remoteMu.RLock()
	unchanged := reflect.DeepEqual(l.remoteConfig, remote)
	closed := l.remoteClosed
	l.remoteMu.RUnlock()
	if unchanged || closed {
		return nil
	}
	var lokiSink, syslogSink *remotePipeline
	if remote.Loki.Enabled {
		cfg := remote.Loki
		if err := validateRemoteLokiConfig(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: invalid metrics.loki setting; remote sink disabled: %v\n", err)
		} else {
			interval, _ := time.ParseDuration(cfg.FlushInterval)
			lokiSink = newRemotePipeline("loki", cfg.QueueCapacity, cfg.BatchSize, interval, func(batch []remoteLogEvent) error {
				return sendLokiBatch(cfg, batch)
			})
		}
	}
	if remote.Syslog.Enabled {
		cfg := remote.Syslog
		transport, err := newRemoteSyslogTransport(cfg, appConfig.Runtime.ConfigDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: invalid log.syslog setting; remote sink disabled: %v\n", err)
		} else {
			syslogSink = newRemotePipeline("syslog", 10000, 100, time.Second, func(batch []remoteLogEvent) error {
				return transport.send(batch)
			})
		}
	}
	l.remoteMu.Lock()
	if l.remoteClosed {
		l.remoteMu.Unlock()
		closeRemotePipelines(lokiSink, syslogSink)
		return nil
	}
	oldLokiSink, oldSyslogSink := l.lokiSink, l.syslogSink
	l.lokiSink, l.syslogSink = lokiSink, syslogSink
	l.remoteConfig = remote
	l.remoteMu.Unlock()
	closeRemotePipelines(oldLokiSink, oldSyslogSink)
	return nil
}

func (l *AppLogger) enqueueRemote(level Level, output, message string, fields map[string]interface{}, timestamp time.Time) {
	l.remoteMu.RLock()
	lokiSink, syslogSink := l.lokiSink, l.syslogSink
	appConfig := l.appConfig
	l.remoteMu.RUnlock()
	if lokiSink == nil && syslogSink == nil {
		return
	}
	category := output
	if output == "server" && level >= LevelError {
		category = "error"
	}
	event := remoteLogEvent{
		timestamp: timestamp,
		level:     strings.ToLower(level.String()),
		category:  category,
		message:   redactRemoteSecrets(message, appConfig),
		fields:    redactRemoteFields(fields, appConfig),
	}
	remote := config.RemoteLogsConfig{}
	if appConfig != nil {
		remote = appConfig.Server.Logs.Remote
	}
	if lokiSink != nil && remoteCategoryAllowed(category, remote.Loki.ForwardDebug) {
		lokiSink.enqueue(event)
	}
	if syslogSink != nil && remoteCategoryAllowed(category, remote.Syslog.ForwardDebug) {
		syslogSink.enqueue(event)
	}
}

func remoteCategoryAllowed(category string, forwardDebug bool) bool {
	switch category {
	case "access", "server", "error", "audit", "security":
		return true
	case "debug":
		return forwardDebug
	default:
		return false
	}
}

// LokiDeliveryStatus exposes only low-risk local delivery state for PART 20.
func (l *AppLogger) LokiDeliveryStatus() (bool, string, int, time.Time, string) {
	if l == nil {
		return false, "disabled", 0, time.Time{}, ""
	}
	l.remoteMu.RLock()
	pipeline := l.lokiSink
	enabled := l.remoteConfig.Loki.Enabled
	l.remoteMu.RUnlock()
	if pipeline == nil || !enabled {
		return false, "disabled", 0, time.Time{}, ""
	}
	state, depth, success, failure := pipeline.deliveryStatus()
	return true, state, depth, success, failure
}

func redactRemoteFields(fields map[string]interface{}, cfg *config.AppConfig) map[string]interface{} {
	cleaned := SanitizeLogFields(fields)
	if cleaned == nil {
		return nil
	}
	return redactRemoteValue(cleaned, configuredRemoteSecrets(cfg)).(map[string]interface{})
}

func redactRemoteValue(value interface{}, secrets []string) interface{} {
	switch typed := value.(type) {
	case string:
		return redactConfiguredValues(typed, secrets)
	case map[string]interface{}:
		for key, nested := range typed {
			typed[key] = redactRemoteValue(nested, secrets)
		}
	case []interface{}:
		for index, nested := range typed {
			typed[index] = redactRemoteValue(nested, secrets)
		}
	case []string:
		for index, nested := range typed {
			typed[index] = redactConfiguredValues(nested, secrets)
		}
	case map[string]string:
		for key, nested := range typed {
			typed[key] = redactConfiguredValues(nested, secrets)
		}
	}
	return value
}

func redactRemoteSecrets(message string, cfg *config.AppConfig) string {
	return redactConfiguredValues(sanitizeLogText(message), configuredRemoteSecrets(cfg))
}

func configuredRemoteSecrets(cfg *config.AppConfig) []string {
	if cfg == nil {
		return nil
	}
	values := []string{
		cfg.Server.Token,
		cfg.Server.Security.EncryptionKey,
		cfg.Server.Notifications.Email.SMTP.Password,
		cfg.Server.Cache.Password,
		cfg.Server.Database.Token,
		cfg.Server.Pages.Contact.CaptchaSecretKey,
		cfg.Server.Backup.EncryptionPassword,
		cfg.Data.CVE.APIKey,
		cfg.Server.Metrics.Auth.Tokens.Prometheus,
		cfg.Server.Metrics.Auth.Tokens.Grafana,
		cfg.Server.Metrics.Auth.Tokens.Loki,
		cfg.Server.Logs.Remote.Loki.Auth.BearerToken,
		cfg.Server.Logs.Remote.Loki.Auth.Username,
		cfg.Server.Logs.Remote.Loki.Auth.Password,
	}
	for _, credential := range cfg.Server.SSL.LetsEncrypt.DNSCredentials {
		values = append(values, credential)
	}
	for _, rawURL := range []string{cfg.Server.Database.URL, cfg.Server.Cache.URL} {
		if parsed, err := url.Parse(rawURL); err == nil && parsed.User != nil {
			values = append(values, parsed.User.Username())
			if password, ok := parsed.User.Password(); ok {
				values = append(values, password)
			}
		}
	}
	for _, role := range []map[string]string{
		cfg.Server.Contact.Admin.Webhooks, cfg.Server.Contact.Security.Webhooks,
		cfg.Server.Contact.Abuse.Webhooks, cfg.Server.Contact.General.Webhooks,
	} {
		for key, value := range role {
			if strings.HasSuffix(key, "_secret") || strings.Contains(strings.ToLower(key), "webhook") {
				values = append(values, value)
			}
		}
	}
	return values
}

func redactConfiguredValues(text string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[REDACTED]")
		}
	}
	return text
}

func validateRemoteLokiConfig(cfg config.RemoteLokiConfig) error {
	parsed, err := url.Parse(strings.TrimSpace(cfg.PushURL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || !strings.HasSuffix(parsed.Path, "/loki/api/v1/push") {
		return errors.New("push_url must be an http(s) URL ending in /loki/api/v1/push and must not contain credentials")
	}
	for key := range parsed.Query() {
		lowerKey := strings.ToLower(key)
		if strings.Contains(lowerKey, "token") || strings.Contains(lowerKey, "password") || strings.Contains(lowerKey, "secret") || strings.Contains(lowerKey, "key") || strings.Contains(lowerKey, "auth") {
			return errors.New("push_url must not contain credential query parameters")
		}
	}
	if strings.ContainsAny(cfg.TenantID, "\r\n") || len(cfg.TenantID) > 128 {
		return errors.New("tenant_id must be a single-line value of at most 128 characters")
	}
	if cfg.BatchSize < 1 || cfg.BatchSize > 10000 || cfg.QueueCapacity < cfg.BatchSize || cfg.QueueCapacity > 100000 {
		return errors.New("batch_size and queue_capacity are outside the supported bounds")
	}
	interval, err := time.ParseDuration(cfg.FlushInterval)
	if err != nil || interval < 100*time.Millisecond || interval > time.Minute {
		return errors.New("flush_interval must be between 100ms and 1m")
	}
	switch cfg.Auth.Type {
	case "", "none":
	case "bearer":
		if cfg.Auth.BearerToken == "" || strings.ContainsAny(cfg.Auth.BearerToken, "\r\n") {
			return errors.New("bearer auth requires bearer_token in secrets.yml")
		}
	case "basic":
		if cfg.Auth.Username == "" || cfg.Auth.Password == "" || strings.ContainsAny(cfg.Auth.Username+cfg.Auth.Password, "\r\n") {
			return errors.New("basic auth requires username and password in secrets.yml")
		}
	default:
		return errors.New("auth.type must be none, bearer, or basic")
	}
	for key, value := range cfg.Labels {
		if !remoteLabelName.MatchString(key) || (key != "service" && key != "environment") || len(value) > 128 || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("label %q is not an allowed low-cardinality service or environment label", key)
		}
	}
	return nil
}

type remoteHTTPStatusError struct {
	statusCode int
}

func (e remoteHTTPStatusError) Error() string {
	return fmt.Sprintf("loki push returned HTTP %d", e.statusCode)
}

func (e remoteHTTPStatusError) retryable() bool {
	return e.statusCode == http.StatusTooManyRequests || e.statusCode >= http.StatusInternalServerError
}

type lokiPushRequest struct {
	Streams []lokiPushStream `json:"streams"`
}

type lokiPushStream struct {
	Stream map[string]string `json:"stream"`
	Values [][2]string       `json:"values"`
}

func sendLokiBatch(cfg config.RemoteLokiConfig, events []remoteLogEvent) error {
	return sendLokiBatchWithResolver(cfg, events, defaultLokiIPLookup)
}

type lokiIPLookup func(context.Context, string) ([]netip.Addr, error)

func defaultLokiIPLookup(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func sendLokiBatchWithResolver(cfg config.RemoteLokiConfig, events []remoteLogEvent, lookup lokiIPLookup) error {
	body, err := encodeLokiBatchPayload(cfg, events)
	if err != nil {
		return err
	}
	request, err := newLokiPushRequest(cfg, body)
	if err != nil {
		return err
	}
	client, err := newLokiPushHTTPClient(cfg.PushURL, lookup)
	if err != nil {
		return fmt.Errorf("configure loki push transport: %w", err)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("send loki push request: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return remoteHTTPStatusError{statusCode: response.StatusCode}
	}
	return nil
}

func encodeLokiBatchPayload(cfg config.RemoteLokiConfig, events []remoteLogEvent) ([]byte, error) {
	grouped := make(map[string]*lokiPushStream)
	for _, event := range events {
		labels := make(map[string]string, len(cfg.Labels)+1)
		for key, value := range cfg.Labels {
			labels[key] = value
		}
		labels["level"] = event.level
		keyData, _ := json.Marshal(labels)
		key := string(keyData)
		stream := grouped[key]
		if stream == nil {
			stream = &lokiPushStream{Stream: labels}
			grouped[key] = stream
		}
		line, err := json.Marshal(struct {
			Category string                 `json:"category"`
			Message  string                 `json:"message"`
			Fields   map[string]interface{} `json:"fields,omitempty"`
		}{event.category, event.message, event.fields})
		if err != nil {
			return nil, fmt.Errorf("encode loki log event: %w", err)
		}
		stream.Values = append(stream.Values, [2]string{strconv.FormatInt(event.timestamp.UnixNano(), 10), string(line)})
	}
	payload := lokiPushRequest{Streams: make([]lokiPushStream, 0, len(grouped))}
	for _, stream := range grouped {
		payload.Streams = append(payload.Streams, *stream)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode loki batch: %w", err)
	}
	return body, nil
}

func newLokiPushRequest(cfg config.RemoteLokiConfig, body []byte) (*http.Request, error) {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, cfg.PushURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create loki push request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if cfg.TenantID != "" {
		request.Header.Set("X-Scope-OrgID", cfg.TenantID)
	}
	switch cfg.Auth.Type {
	case "bearer":
		request.Header.Set("Authorization", "Bearer "+cfg.Auth.BearerToken)
	case "basic":
		request.SetBasicAuth(cfg.Auth.Username, cfg.Auth.Password)
	}
	return request, nil
}

func newLokiPushHTTPClient(pushURL string, lookup lokiIPLookup) (*http.Client, error) {
	parsed, err := url.Parse(pushURL)
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("invalid Loki push URL")
	}
	if lookup == nil {
		lookup = defaultLokiIPLookup
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, splitErr := net.SplitHostPort(address)
			if splitErr != nil || !strings.EqualFold(strings.TrimSuffix(host, "."), strings.TrimSuffix(parsed.Hostname(), ".")) {
				return nil, errors.New("loki push attempted an unexpected destination")
			}
			addresses, lookupErr := resolveLokiPushHost(ctx, parsed.Hostname(), parsed.Scheme, lookup)
			if lookupErr != nil {
				return nil, lookupErr
			}
			var lastErr error
			for _, ip := range addresses {
				connection, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if dialErr == nil {
					return connection, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func resolveLokiPushHost(ctx context.Context, host, scheme string, lookup lokiIPLookup) ([]netip.Addr, error) {
	addresses, err := netip.ParseAddr(host)
	if err == nil {
		resolved := []netip.Addr{addresses.Unmap()}
		if err := validateLokiPushAddresses(resolved, scheme); err != nil {
			return nil, err
		}
		return resolved, nil
	}
	resolved, err := lookup(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve Loki push host: %w", err)
	}
	for index := range resolved {
		resolved[index] = resolved[index].Unmap()
	}
	if err := validateLokiPushAddresses(resolved, scheme); err != nil {
		return nil, err
	}
	return resolved, nil
}

func validateLokiPushAddresses(addresses []netip.Addr, scheme string) error {
	if len(addresses) == 0 {
		return errors.New("loki push host resolved to no addresses")
	}
	for _, address := range addresses {
		allowed := urlutil.IsPublicIP(address)
		if scheme == "http" {
			allowed = address.IsPrivate() || address.IsLoopback()
		}
		if !allowed {
			return errors.New("loki push host resolved to an address prohibited by the configured scheme")
		}
	}
	return nil
}

type remoteSyslogTransport struct {
	cfg       config.RemoteSyslogConfig
	address   string
	tlsConfig *tls.Config
}

func newRemoteSyslogTransport(cfg config.RemoteSyslogConfig, configDir string) (*remoteSyslogTransport, error) {
	if strings.TrimSpace(cfg.Address) == "" {
		return nil, errors.New("address is required when enabled")
	}
	if strings.HasPrefix(cfg.Address, "/") {
		if err := validateUnixSyslogConfig(cfg); err != nil {
			return nil, err
		}
		return &remoteSyslogTransport{cfg: cfg, address: cfg.Address}, nil
	}
	address, err := normalizeSyslogNetworkAddress(cfg.Address, cfg.Transport)
	if err != nil {
		return nil, err
	}
	cfg.Address = address
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		return nil, errors.New("address must contain a valid host and port")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return nil, errors.New("address port must be between 1 and 65535")
	}
	switch cfg.Transport {
	case "udp", "tcp", "tls":
	default:
		return nil, errors.New("transport must be udp, tcp, or tls")
	}
	if err := validateRemoteSyslogMessageConfig(cfg); err != nil {
		return nil, err
	}
	transport := &remoteSyslogTransport{cfg: cfg, address: cfg.Address}
	if cfg.Transport == "tls" {
		tlsConfig, err := buildRemoteSyslogTLS(cfg.TLS, configDir, cfg.Address)
		if err != nil {
			return nil, err
		}
		transport.tlsConfig = tlsConfig
	}
	return transport, nil
}

func normalizeSyslogNetworkAddress(address, transport string) (string, error) {
	if _, _, err := net.SplitHostPort(address); err == nil {
		return address, nil
	}
	port := map[string]string{"udp": "514", "tcp": "514", "tls": "6514"}[transport]
	if port == "" {
		return "", errors.New("address must include a valid host and port")
	}
	trimmed := strings.Trim(address, "[]")
	if net.ParseIP(trimmed) != nil {
		return net.JoinHostPort(trimmed, port), nil
	}
	if !strings.Contains(address, ":") {
		return net.JoinHostPort(address, port), nil
	}
	_, _, err := net.SplitHostPort(address)
	return "", fmt.Errorf("address must include a valid host and port: %w", err)
}

func validateUnixSyslogConfig(cfg config.RemoteSyslogConfig) error {
	if cfg.Transport == "tls" {
		return errors.New("tls transport does not support Unix socket paths")
	}
	if cfg.Transport != "udp" && cfg.Transport != "tcp" {
		return errors.New("transport must be udp, tcp, or tls")
	}
	if strings.ContainsAny(cfg.Address, "\r\n") || strings.ContainsRune(cfg.Address, 0) {
		return errors.New("unix socket path contains an invalid character")
	}
	return validateRemoteSyslogMessageConfig(cfg)
}

func validateRemoteSyslogMessageConfig(cfg config.RemoteSyslogConfig) error {
	if !validRFC5424AppName(cfg.AppName) {
		return errors.New("app_name must be 1 to 48 printable RFC 5424 characters")
	}
	if _, ok := syslogFacilities[cfg.Facility]; !ok {
		return errors.New("facility must be a recognized syslog facility")
	}
	return nil
}

func validRFC5424AppName(value string) bool {
	if len(value) == 0 || len(value) > 48 {
		return false
	}
	for _, char := range value {
		if char < 33 || char > 126 || strings.ContainsRune("<>\"[]{}", char) {
			return false
		}
	}
	return true
}

var syslogFacilities = map[string]int{"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4, "syslog": 5, "lpr": 6, "news": 7, "uucp": 8, "clock": 9, "authpriv": 10, "ftp": 11, "ntp": 12, "audit": 13, "alert": 14, "clock2": 15, "local0": 16, "local1": 17, "local2": 18, "local3": 19, "local4": 20, "local5": 21, "local6": 22, "local7": 23}

func buildRemoteSyslogTLS(cfg config.RemoteSyslogTLS, configDir, address string) (*tls.Config, error) {
	if configDir == "" {
		configDir = config.GetAppPaths("", "").Config
	}
	sslDir := filepath.Join(configDir, "ssl")
	verifyPeer := cfg.VerifyPeer == nil || *cfg.VerifyPeer
	parsedHost, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("parse tls host: %w", err)
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: parsedHost, InsecureSkipVerify: !verifyPeer} // #nosec G402 -- explicit operator opt-out is supported by AI.md.
	if cfg.CAFile != "" {
		pool, err := loadSyslogRootCAs(sslDir, cfg.CAFile)
		if err != nil {
			return nil, err
		}
		tlsCfg.RootCAs = pool
	}
	if cfg.ClientCertFile != "" || cfg.ClientKeyFile != "" {
		certificate, err := loadSyslogClientCertificate(sslDir, cfg.ClientCertFile, cfg.ClientKeyFile)
		if err != nil {
			return nil, err
		}
		tlsCfg.Certificates = []tls.Certificate{certificate}
	}
	return tlsCfg, nil
}

func loadSyslogRootCAs(sslDir, caFile string) (*x509.CertPool, error) {
	path, err := resolveSyslogTLSFile(sslDir, caFile, false)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read custom CA: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(data) {
		return nil, errors.New("custom CA file contains no valid certificates")
	}
	return pool, nil
}

func loadSyslogClientCertificate(sslDir, certFile, keyFile string) (tls.Certificate, error) {
	if certFile == "" || keyFile == "" {
		return tls.Certificate{}, errors.New("client_cert_file and client_key_file must be configured together")
	}
	certPath, err := resolveSyslogTLSFile(sslDir, certFile, false)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPath, err := resolveSyslogTLSFile(sslDir, keyFile, true)
	if err != nil {
		return tls.Certificate{}, err
	}
	if err := os.Chmod(keyPath, 0600); err != nil {
		return tls.Certificate{}, fmt.Errorf("secure client private key: %w", err)
	}
	certificate, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("load client certificate and key: %w", err)
	}
	return certificate, nil
}

func resolveSyslogTLSFile(sslDir, configured string, private bool) (string, error) {
	if strings.ContainsRune(configured, 0) {
		return "", errors.New("tls file path contains a null byte")
	}
	configured = strings.ReplaceAll(configured, "{config_dir}", filepath.Dir(sslDir))
	path := filepath.Clean(configured)
	if !filepath.IsAbs(path) {
		path = filepath.Join(sslDir, path)
	}
	relative, err := filepath.Rel(sslDir, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("tls file path escapes {config_dir}/ssl")
	}
	rootInfo, err := os.Lstat(sslDir)
	if err != nil {
		return "", fmt.Errorf("inspect ssl directory: %w", err)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return "", errors.New("ssl directory must be a real directory")
	}
	rootPath, err := filepath.EvalSymlinks(sslDir)
	if err != nil {
		return "", fmt.Errorf("resolve ssl directory: %w", err)
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve tls file: %w", err)
	}
	relative, err = filepath.Rel(rootPath, resolvedPath)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("tls file resolves outside {config_dir}/ssl")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("inspect tls file: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", errors.New("tls files must be regular files, not symbolic links")
	}
	if private && info.Mode().Perm() != 0600 {
		if err := os.Chmod(path, 0600); err != nil {
			return "", fmt.Errorf("set client key mode 0600: %w", err)
		}
	}
	return path, nil
}

func (s *remoteSyslogTransport) send(events []remoteLogEvent) (retErr error) {
	if len(events) == 0 {
		return nil
	}
	var connection net.Conn
	var err error
	if s.cfg.Transport == "tls" {
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		connection, err = tls.DialWithDialer(dialer, "tcp", s.address, s.tlsConfig)
	} else {
		network := s.cfg.Transport
		if strings.HasPrefix(s.address, "/") {
			network = map[string]string{"udp": "unixgram", "tcp": "unix"}[s.cfg.Transport]
		}
		connection, err = net.DialTimeout(network, s.address, 5*time.Second)
	}
	if err != nil {
		return fmt.Errorf("connect remote syslog: %w", err)
	}
	defer func() {
		if err := connection.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close remote syslog connection: %w", err))
		}
	}()
	if err := connection.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return fmt.Errorf("set remote syslog write deadline: %w", err)
	}
	for _, event := range events {
		message := formatRFC5424(s.cfg, event)
		if s.cfg.Transport == "udp" {
			if _, err := connection.Write([]byte(message)); err != nil {
				return fmt.Errorf("write udp syslog message: %w", err)
			}
			continue
		}
		frame := strconv.Itoa(len(message)) + " " + message
		if _, err := io.WriteString(connection, frame); err != nil {
			return fmt.Errorf("write framed syslog message: %w", err)
		}
	}
	return nil
}

func formatRFC5424(cfg config.RemoteSyslogConfig, event remoteLogEvent) string {
	facility := syslogFacilities[cfg.Facility]
	severity := map[string]int{"error": 3, "warn": 4, "info": 6, "debug": 7, "trace": 7}[event.level]
	if event.category == "security" && strings.Contains(strings.ToLower(event.message), "brute_force") {
		severity = 2
	}
	hostname, err := os.Hostname()
	if err != nil || hostname == "" || strings.ContainsAny(hostname, " <>\"[]") {
		hostname = "-"
	}
	structured := fmt.Sprintf(`[vidveil category=%q level=%q]`, escapeStructuredValue(event.category), escapeStructuredValue(event.level))
	message := event.message
	if len(event.fields) > 0 {
		if encoded, err := json.Marshal(map[string]interface{}{"message": message, "fields": event.fields}); err == nil {
			message = string(encoded)
		}
	}
	line := fmt.Sprintf("<%d>1 %s %s %s %d %s %s %s", facility*8+severity, event.timestamp.UTC().Format(time.RFC3339Nano), hostname, cfg.AppName, os.Getpid(), syslogMessageID(event.category), structured, stripLogControl(message))
	return strings.ReplaceAll(strings.ReplaceAll(line, "\r", " "), "\n", " ")
}

func escapeStructuredValue(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return strings.ReplaceAll(value, "]", `\]`)
}

func syslogMessageID(category string) string {
	if category == "" {
		return "VIDVEIL"
	}
	return strings.ToUpper(strings.ReplaceAll(category, "-", "_"))
}
