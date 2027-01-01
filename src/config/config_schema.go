// SPDX-License-Identifier: MIT
package config

import (
	"bytes"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

func decodeConfigMap(data []byte) (map[string]interface{}, error) {
	root := make(map[string]interface{})
	if err := yaml.NewDecoder(bytes.NewReader(data)).Decode(&root); err != nil {
		return nil, err
	}
	if root == nil {
		root = make(map[string]interface{})
	}
	return root, nil
}

var runtimeRootSections = map[string]struct{}{
	"debug": {}, "data": {}, "cli": {}, "output": {}, "web": {}, "search": {}, "engines": {}, "third_party": {}, "tracking": {},
}

var canonicalRuntimeSections = map[string]string{
	"analytics": "tracking",
	"logging":   "log",
	"metric":    "metrics",
	"terminal":  "output",
}

type canonicalLokiMetricsConfig struct {
	URL           string            `yaml:"url"`
	PushToken     string            `yaml:"push_token"`
	StatusToken   string            `yaml:"status_token"`
	Enabled       bool              `yaml:"enabled"`
	Debug         bool              `yaml:"debug"`
	Tenant        string            `yaml:"tenant"`
	Username      string            `yaml:"user"`
	Password      string            `yaml:"password"`
	Environment   string            `yaml:"environment"`
	Labels        map[string]string `yaml:"labels"`
	BatchSize     int               `yaml:"batch_size"`
	FlushInterval string            `yaml:"flush_interval"`
	QueueCapacity int               `yaml:"queue_capacity"`
}

type canonicalMetricsServiceConfig struct {
	Token string `yaml:"token"`
}

type canonicalSyslogConfig struct {
	Enabled       bool            `yaml:"enabled"`
	ForwardDebug  bool            `yaml:"forward_debug"`
	Address       string          `yaml:"address"`
	Transport     string          `yaml:"transport"`
	AppName       string          `yaml:"app_name"`
	Facility      string          `yaml:"facility"`
	TLS           RemoteSyslogTLS `yaml:"tls"`
	TLSVerifyPeer *bool           `yaml:"tls_verify_peer"`
	TLSCAFile     string          `yaml:"tls_ca_file"`
	TLSClientCert string          `yaml:"tls_client_cert_file"`
	TLSClientKey  string          `yaml:"tls_client_key_file"`
}

type canonicalDNSConfig struct {
	Provider    string            `yaml:"provider"`
	Credentials map[string]string `yaml:"credentials"`
}

type canonicalIPBlockConfig struct {
	Addresses []BlockedIPEntry `yaml:"addresses"`
}

type canonicalLimitTimeoutConfig struct {
	Read  string `yaml:"read"`
	Write string `yaml:"write"`
}

type canonicalRateLimitConfig struct {
	Read         canonicalRateLimitClassConfig `yaml:"read"`
	Write        canonicalRateLimitClassConfig `yaml:"write"`
	Health       canonicalRateLimitClassConfig `yaml:"health"`
	TokenOps     canonicalRateLimitClassConfig `yaml:"token_ops"`
	AuthFailures struct {
		PerIP int `yaml:"per_ip"`
	} `yaml:"auth_failures"`
	PerClientMax int `yaml:"per_client_max"`
}

type canonicalRateLimitClassConfig struct {
	Requests int `yaml:"requests"`
}

type canonicalUpdateMinVersionConfig struct {
	CLI string `yaml:"cli"`
}

type canonicalContactCaptchaConfig struct {
	Provider  string `yaml:"provider"`
	SiteKey   string `yaml:"site_key"`
	SecretKey string `yaml:"secret_key"`
}

func (config ServerConfig) MarshalYAML() (interface{}, error) {
	type runtimeConfig ServerConfig
	data, err := yaml.Marshal(runtimeConfig(config))
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil || len(document.Content) == 0 {
		if err == nil {
			err = fmt.Errorf("configuration document is empty")
		}
		return nil, err
	}
	canonicalizeRuntimeServerSections(document.Content[0])
	canonicalizeCacheYAMLNode(document.Content[0])
	canonicalizeLetsEncryptDNSForMarshal(document.Content[0])
	canonicalizeThirdPartyMapsYAMLNode(document.Content[0])
	flattenContactWebhooks(document.Content[0])
	canonicalizeMarshalNotifyNode(document.Content[0])
	canonicalizeMetricsYAMLKeys(document.Content[0])
	canonicalizeProxyYAMLKeys(document.Content[0])
	canonicalizeBackupYAMLKeys(document.Content[0])
	canonicalizeMarshalSections(document.Content[0])
	canonicalizeRuntimeFieldsForMarshal(document.Content[0])
	// config.dir is accepted when present, but cannot be written by the server:
	// the config file location must come from startup flags or environment.
	removeYAMLKey(yamlMapValue(document.Content[0], "config"), "dir")
	if configNode := yamlMapValue(document.Content[0], "config"); configNode != nil && len(configNode.Content) == 0 {
		removeYAMLKey(document.Content[0], "config")
	}
	return document.Content[0], nil
}

func canonicalizeRuntimeServerSections(root *yaml.Node) {
	server := yamlMapValue(root, "server")
	if server == nil {
		return
	}
	if cors := removeYAMLKey(server, "cors"); cors != nil {
		mergeYAMLSection(root, "web", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "cors"}, canonicalCORSNode(cors),
		}})
	}
	canonicalizeRuntimeLimits(root, server)
	for _, section := range canonicalSectionOrder {
		internal, ok := runtimeServerSection(section)
		if !ok {
			continue
		}
		if value := removeYAMLKey(server, internal); value != nil {
			mergeYAMLSection(root, section, value)
		}
	}
	canonicalizeRuntimeNamedKeys(root)
}

func canonicalizeRuntimeNamedKeys(root *yaml.Node) {
	canonicalizeRuntimeNetworkNamedKeys(root)
	canonicalizeRuntimeUpdateAndContactKeys(root)
	canonicalizeRuntimeComplianceKeys(root)
	if blocklists := yamlMapValue(yamlMapValue(root, "security"), "blocklists"); blocklists != nil {
		renameYAMLKey(blocklists, "reject_message", "message")
	}
}

func canonicalizeRuntimeNetworkNamedKeys(root *yaml.Node) {
	if tor := yamlMapValue(root, "tor"); tor != nil {
		renameYAMLKey(tor, "expose", "publish_address")
		renameYAMLKey(tor, "use_network", "outbound")
	}
	if i2p := yamlMapValue(root, "i2p"); i2p != nil {
		renameYAMLKey(i2p, "expose", "publish_address")
	}
	if geoip := yamlMapValue(root, "geoip"); geoip != nil {
		renameYAMLKey(geoip, "unknown_behavior", "unknown")
		renameYAMLKey(geoip, "tor_behavior", "tor")
	}
}

func canonicalizeRuntimeUpdateAndContactKeys(root *yaml.Node) {
	if update := yamlMapValue(root, "update"); update != nil {
		renameYAMLKey(update, "defer_days", "defer")
		if value := removeYAMLKey(update, "cli_min_version"); value != nil {
			setYAMLNodePath(root, []string{"update", "min_version", "cli"}, value)
		}
	}
	page := yamlMapValue(root, "page")
	contact := yamlMapValue(page, "contact")
	if contact == nil {
		return
	}
	captcha := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, item := range []struct{ source, target string }{
		{"captcha", "provider"}, {"captcha_site_key", "site_key"}, {"captcha_secret_key", "secret_key"},
	} {
		if value := removeYAMLKey(contact, item.source); value != nil {
			captcha.Content = append(captcha.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: item.target}, value)
		}
	}
	if len(captcha.Content) > 0 {
		setYAMLNodePath(root, []string{"page", "contact", "captcha"}, captcha)
	}
}

func canonicalizeRuntimeComplianceKeys(root *yaml.Node) {
	compliance := yamlMapValue(root, "compliance")
	if compliance == nil {
		return
	}
	standards := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, item := range []struct{ key, field string }{
		{"gdpr", "gdpr"}, {"ccpa", "ccpa"}, {"hipaa", "hipaa"}, {"soc2", "soc2"},
		{"pci_dss", "pci_dss"}, {"iso27001", "iso27001"}, {"fedramp", "fedramp"},
		{"lgpd", "lgpd"}, {"pipeda", "pipeda"}, {"appi", "appi"},
		{"pdpa_th", "pdpa_th"}, {"pdpa_sg", "pdpa_sg"},
	} {
		value := yamlMapValue(compliance, item.field)
		if value == nil {
			continue
		}
		var enabled bool
		if value.Decode(&enabled) == nil && enabled {
			standards.Content = append(standards.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: item.key})
		}
		removeYAMLKey(compliance, item.field)
	}
	if len(standards.Content) > 0 || len(compliance.Content) == 0 {
		setYAMLNodePath(root, []string{"compliance", "standards"}, standards)
	}
}
func canonicalizeRuntimeLimits(root, server *yaml.Node) {
	rate := yamlMapValue(server, "rate_limit")
	limits := yamlMapValue(server, "limits")
	if rate == nil && limits == nil {
		return
	}
	canonical := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	rateKeys := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if rate != nil {
		for index := 0; index+1 < len(rate.Content); index += 2 {
			key, value := rate.Content[index], rate.Content[index+1]
			removeYAMLKey(value, "window")
			switch key.Value {
			case "strict":
				key.Value = "token_ops"
			case "global_burst":
				key.Value = "per_client_max"
			case "auth_failures":
				renameYAMLKey(value, "requests", "per_ip")
				removeYAMLKey(value, "prefix_requests")
				removeYAMLKey(value, "global_requests")
			default:
			}
			rateKeys.Content = append(rateKeys.Content, key, value)
		}
	}
	if len(rateKeys.Content) > 0 {
		setYAMLNodePath(canonical, []string{"rate"}, rateKeys)
	}
	if limits != nil {
		for index := 0; index+1 < len(limits.Content); index += 2 {
			key, value := limits.Content[index], limits.Content[index+1]
			switch key.Value {
			case "read_timeout":
				setYAMLNodePath(canonical, []string{"timeout", "read"}, value)
			case "write_timeout":
				setYAMLNodePath(canonical, []string{"timeout", "write"}, value)
			case "max_body_size", "max_active_requests":
				setYAMLNodePath(canonical, []string{key.Value}, value)
			}
		}
	}
	removeYAMLKey(server, "rate_limit")
	removeYAMLKey(server, "limits")
	mergeYAMLSection(root, "limit", canonical)
}

var canonicalSectionOrder = []string{
	"server", "config", "data", "cache", "db", "logging", "metric", "log", "metrics", "ssl", "limit", "compression",
	"web", "security", "import", "restore", "proxy", "url_detection", "token", "notify", "contact",
	"scheduler", "maintenance", "backup", "cli", "update", "tor", "i2p", "geoip", "privacy",
	"compliance", "tracking", "third_party", "branding", "seo", "page", "i18n", "debug",
	"terminal", "output", "search", "engines",
}

func canonicalizeMarshalSections(root *yaml.Node) {
	if server := yamlMapValue(root, "server"); server != nil {
		if cors := removeYAMLKey(server, "cors"); cors != nil {
			mergeYAMLSection(root, "web", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Tag: "!!str", Value: "cors"}, canonicalCORSNode(cors),
			}})
		}
	}
	for _, pair := range [][2]string{{"log", "logging"}, {"metrics", "metric"}, {"output", "terminal"}} {
		if value := removeYAMLKey(root, pair[0]); value != nil {
			mergeYAMLSection(root, pair[1], value)
		}
	}
	web := yamlMapValue(root, "web")
	if web != nil {
		if cors := yamlMapValue(web, "cors"); cors != nil && cors.Kind == yaml.MappingNode {
			removeYAMLKey(web, "cors")
			mergeYAMLSection(web, "cors", canonicalCORSNode(cors))
		}
	}
	reorderYAMLMapping(root)
}

func canonicalizeRuntimeFieldsForMarshal(root *yaml.Node) {
	canonicalizeMarshalWebTokenSEO(root)
	canonicalizeMarshalNotifyAndSecurity(root)
	canonicalizeMarshalLogging(root)
}

func canonicalizeMarshalWebTokenSEO(root *yaml.Node) {
	if tracking := removeYAMLKey(root, "tracking"); tracking != nil {
		renameYAMLKey(tracking, "type", "provider")
		mergeYAMLSection(root, "analytics", tracking)
	}
	web := yamlMapValue(root, "web")
	if web != nil {
		if hsts := yamlMapValue(web, "hsts"); hsts != nil {
			renameYAMLKey(hsts, "max_age_seconds", "max_age")
		}
		if headers := yamlMapValue(web, "headers"); headers != nil {
			renameYAMLKey(headers, "honor_sec_gpc", "honor_gpc")
		}
		if security := removeYAMLKey(web, "security"); security != nil {
			mergeYAMLSection(web, "security_txt", security)
		}
		canonicalizeMarshalWebUI(root, web)
	}
	if token := yamlMapValue(root, "token"); token != nil {
		renameYAMLKey(token, "cookie_max_age", "cookie_expiry")
		renameYAMLKey(token, "idle_purge_days", "idle_retention")
	}
	seo := yamlMapValue(root, "seo")
	if seo != nil {
		renameYAMLKey(seo, "canonical", "canonical_url")
		if image := removeYAMLKey(seo, "og_image"); image != nil {
			setYAMLNodePath(root, []string{"seo", "opengraph", "image"}, image)
		}
		if handle := removeYAMLKey(seo, "twitter_handle"); handle != nil {
			setYAMLNodePath(root, []string{"seo", "twitter", "site"}, handle)
		}
	}
}

func canonicalizeMarshalWebUI(root, web *yaml.Node) {
	ui := removeYAMLKey(web, "ui")
	if ui == nil {
		return
	}
	branding := yamlMapValue(root, "branding")
	if branding == nil {
		branding = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setYAMLNodePath(root, []string{"branding"}, branding)
	}
	for _, key := range []string{"theme", "accent"} {
		if value := removeYAMLKey(ui, key); value != nil {
			setYAMLNodePath(root, []string{"branding", key}, value)
		}
	}
	if len(ui.Content) > 0 {
		mergeYAMLSection(web, "ui", ui)
	}
}

func canonicalizeMarshalNotifyAndSecurity(root *yaml.Node) {
	if email := yamlMapValue(yamlMapValue(root, "notify"), "email"); email != nil {
		canonicalizeMarshalEmailFields(root, email)
	}
	security := yamlMapValue(root, "security")
	if security != nil {
		if blocklists := yamlMapValue(security, "blocklists"); blocklists != nil {
			renameYAMLKey(blocklists, "extra_sources", "sources")
			renameYAMLKey(blocklists, "reject_message", "message")
		}
		if reports := yamlMapValue(security, "reports"); reports != nil {
			renameYAMLKey(reports, "retention_days", "retention")
		}
		if blocked := removeYAMLKey(security, "blocked_ips"); blocked != nil {
			setYAMLNodePath(root, []string{"security", "ip_block", "addresses"}, blocked)
		}
	}
	if diskLow := yamlMapValue(yamlMapValue(root, "notify"), "disk_low"); diskLow != nil {
		renameYAMLKey(diskLow, "threshold_percent", "threshold")
	}
}

func canonicalizeMarshalEmailFields(root, email *yaml.Node) {
	if smtp := yamlMapValue(email, "smtp"); smtp != nil {
		renameYAMLKey(smtp, "username", "user")
		if tls := yamlMapValue(smtp, "tls"); tls != nil && tls.Kind == yaml.ScalarNode {
			removeYAMLKey(smtp, "tls")
			setYAMLNodePath(root, []string{"notify", "email", "smtp", "tls", "mode"}, tls)
		}
	}
	if from := yamlMapValue(email, "from"); from != nil {
		renameYAMLKey(from, "email", "address")
	}
	if events := yamlMapValue(email, "events"); events != nil && events.Kind == yaml.MappingNode {
		sequence := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for index := 0; index+1 < len(events.Content); index += 2 {
			var enabled bool
			if events.Content[index+1].Decode(&enabled) == nil && enabled {
				sequence.Content = append(sequence.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: events.Content[index].Value})
			}
		}
		removeYAMLKey(email, "events")
		email.Content = append(email.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "events"}, sequence)
	}
}

func canonicalizeMarshalLogging(root *yaml.Node) {
	logging := yamlMapValue(root, "logging")
	if logging == nil {
		logging = yamlMapValue(root, "log")
	}
	if logging == nil {
		return
	}
	canonicalizeMarshalLogSections(root, logging)
	canonicalizeMarshalRemoteLogging(root, logging)
}

func canonicalizeMarshalLogSections(root, logging *yaml.Node) {
	for _, key := range []string{"access", "server", "error", "debug", "security", "audit"} {
		if section := removeYAMLKey(logging, key); section != nil {
			renameYAMLKey(section, "filename", "file")
			if key == "audit" {
				renameYAMLKey(section, "keep", "retention")
			} else {
				removeYAMLKey(section, "keep")
			}
			mergeYAMLSection(logging, key+"_log", section)
		}
	}
	if defaults := removeYAMLKey(logging, "defaults"); defaults != nil {
		for _, item := range []struct{ source, target string }{{"rotate", "rotate"}, {"keep", "retention"}} {
			if value := removeYAMLKey(defaults, item.source); value != nil {
				setYAMLNodePath(root, []string{"logging", item.target}, value)
			}
		}
		if custom := removeYAMLKey(defaults, "custom"); custom != nil {
			setYAMLNodePath(root, []string{"logging", "access_log", "pattern"}, custom)
		}
	}
}

func canonicalizeMarshalRemoteLogging(root, logging *yaml.Node) {
	remote := removeYAMLKey(logging, "remote")
	if remote == nil {
		return
	}
	if syslog := removeYAMLKey(remote, "syslog"); syslog != nil {
		renameYAMLKey(syslog, "forward_debug", "debug")
		if tls := yamlMapValue(syslog, "tls"); tls != nil {
			renameYAMLKey(tls, "verify_peer", "verify")
			renameYAMLKey(tls, "ca_file", "ca")
			renameYAMLKey(tls, "client_cert_file", "cert")
			renameYAMLKey(tls, "client_key_file", "key")
		}
		mergeYAMLSection(logging, "syslog", syslog)
	}
	if loki := removeYAMLKey(remote, "loki"); loki != nil {
		canonicalizeMarshalLoki(root, loki)
	}
}

func canonicalizeMarshalLoki(root, loki *yaml.Node) {
	renameYAMLKey(loki, "push_url", "url")
	renameYAMLKey(loki, "tenant_id", "tenant")
	if auth := removeYAMLKey(loki, "auth"); auth != nil {
		for _, item := range []struct{ source, target string }{
			{"bearer_token", "push_token"}, {"username", "user"}, {"password", "password"},
		} {
			if value := removeYAMLKey(auth, item.source); value != nil {
				setYAMLNodePath(root, []string{"metric", "loki", item.target}, value)
			}
		}
	}
	mergeYAMLSection(root, "metric", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "loki"}, loki,
	}})
}
func canonicalizeMarshalNotifyNode(root *yaml.Node) {
	email := yamlMapValue(yamlMapValue(root, "notify"), "email")
	if email == nil {
		return
	}
	smtp := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, item := range []struct{ source, target string }{
		{"smtp_host", "host"}, {"smtp_port", "port"}, {"smtp_username", "user"},
		{"smtp_password", "password"}, {"smtp_tls", "tls"},
	} {
		if value := removeYAMLKey(email, item.source); value != nil {
			if item.target == "tls" {
				value = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
					{Kind: yaml.ScalarNode, Tag: "!!str", Value: "mode"}, value,
				}}
			}
			smtp.Content = append(smtp.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: item.target}, value)
		}
	}
	if len(smtp.Content) > 0 {
		mergeYAMLSection(email, "smtp", smtp)
	}
	from := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, item := range []struct{ source, target string }{{"from_name", "name"}, {"from_email", "address"}} {
		if value := removeYAMLKey(email, item.source); value != nil {
			from.Content = append(from.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: item.target}, value)
		}
	}
	if len(from.Content) > 0 {
		mergeYAMLSection(email, "from", from)
	}
	events := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for index := 0; index+1 < len(email.Content); {
		key, value := email.Content[index], email.Content[index+1]
		if !strings.HasPrefix(key.Value, "events_") {
			index += 2
			continue
		}
		removeYAMLKey(email, key.Value)
		var enabled bool
		if value.Decode(&enabled) == nil && enabled {
			events.Content = append(events.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: strings.TrimPrefix(key.Value, "events_")})
		}
	}
	if len(events.Content) > 0 {
		sort.Slice(events.Content, func(i, j int) bool { return events.Content[i].Value < events.Content[j].Value })
		mergeYAMLSection(email, "events", events)
	}
}

func canonicalizeConfigNode(root *yaml.Node) {
	if root == nil || root.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(root.Content); {
		keyNode, valueNode := root.Content[index], root.Content[index+1]
		if keyNode.Value == "announcements" || keyNode.Value == "domains" {
			index += 2
			continue
		}
		canonical, ok := canonicalRuntimeSections[keyNode.Value]
		if ok && canonical != keyNode.Value {
			mergeYAMLSection(root, canonical, valueNode)
			removeYAMLKey(root, keyNode.Value)
			index = 0
			continue
		}
		index += 2
	}
	for _, alias := range []struct{ source, target string }{{"announcements", "announcements"}, {"domains", "custom_domains"}} {
		if value := removeYAMLKey(root, alias.source); value != nil {
			mergeYAMLSection(root, "web", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Tag: "!!str", Value: alias.target}, value,
			}})
		}
	}
	canonicalizeCanonicalYAMLKeys(root)
	reorderYAMLMapping(root)
}

// discardUnknownConfigKeys removes keys absent from the current configuration structs.
func discardUnknownConfigKeys(root *yaml.Node, _ ...string) bool {
	if root == nil || root.Kind != yaml.MappingNode {
		return false
	}
	changed := discardUnknownServerSectionKeys(root)
	for index := 0; index+1 < len(root.Content); {
		keyNode, valueNode := root.Content[index], root.Content[index+1]
		if isRuntimeSectionAlias(keyNode.Value) {
			root.Content = append(root.Content[:index], root.Content[index+2:]...)
			changed = true
			continue
		}
		fieldType, known := canonicalConfigSectionType(keyNode.Value)
		if keyNode.Value == "config" {
			fieldType, known = reflect.TypeOf(struct {
				Dir string `yaml:"dir"`
			}{}), true
		}
		if !known {
			root.Content = append(root.Content[:index], root.Content[index+2:]...)
			changed = true
			continue
		}
		if keyNode.Value == "web" && yamlMapValue(valueNode, "cors") != nil {
			// CORS is canonically represented as a scalar policy under web.cors.
			changed = removeUnknownConfigKeys(valueNode, fieldType, keyNode.Value) || changed
			index += 2
			continue
		}
		changed = removeUnknownConfigKeys(valueNode, fieldType, keyNode.Value) || changed
		index += 2
	}
	return changed
}

func isRuntimeSectionAlias(key string) bool {
	for canonical, runtime := range canonicalRuntimeSections {
		if key == runtime && runtime != canonical {
			return true
		}
	}
	return false
}

func discardUnknownServerSectionKeys(root *yaml.Node) bool {
	server := yamlMapValue(root, "server")
	if server == nil || server.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	serverType := reflect.TypeOf(ServerSettings{})
	for index := 0; index+1 < len(server.Content); {
		keyNode := server.Content[index]
		_, known := canonicalRuntimeFieldType(serverType, keyNode.Value, "server")
		if known {
			index += 2
			continue
		}
		server.Content = append(server.Content[:index], server.Content[index+2:]...)
		changed = true
	}
	return changed
}

func canonicalConfigSectionType(section string) (reflect.Type, bool) {
	if section == "announcements" {
		return reflect.TypeOf(AnnouncementsConfig{}), true
	}
	if section == "domains" {
		return reflect.TypeOf(CustomDomainsConfig{}), true
	}
	if section == "maps" {
		return reflect.TypeOf(ThirdPartyMapsConfig{}), true
	}
	if canonical, ok := canonicalRuntimeSections[section]; ok {
		section = canonical
	}
	if section == "config" {
		return reflect.TypeOf(struct {
			Dir string `yaml:"dir"`
		}{}), true
	}
	if section == "cache" {
		return reflect.TypeOf(struct {
			Dir string `yaml:"dir"`
		}{}), true
	}
	if section == "limit" {
		return reflect.TypeOf(LimitsConfig{}), true
	}
	if section == "server" {
		return reflect.TypeOf(ServerSettings{}), true
	}
	if fieldType, ok := yamlFieldType(reflect.TypeOf(ServerConfig{}), section); ok {
		return fieldType, true
	}
	internal, ok := runtimeServerSection(section)
	if !ok {
		return nil, false
	}
	return yamlFieldType(reflect.TypeOf(ServerSettings{}), internal)
}

func removeUnknownConfigKeys(node *yaml.Node, typ reflect.Type, path string) bool {
	if node == nil {
		return false
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == reflect.TypeOf(LocalizedContentBody{}) {
		return false
	}
	switch node.Kind {
	case yaml.MappingNode:
		return removeUnknownConfigMappingKeys(node, typ, path)
	case yaml.SequenceNode:
		changed := false
		if typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
			for index, child := range node.Content {
				changed = removeUnknownConfigKeys(child, typ.Elem(), fmt.Sprintf("%s[%d]", path, index)) || changed
			}
		}
		return changed
	}
	return false
}

func removeUnknownConfigMappingKeys(node *yaml.Node, typ reflect.Type, path string) bool {
	if typ.Kind() == reflect.Map {
		changed := false
		for index := 1; index < len(node.Content); index += 2 {
			changed = removeUnknownConfigKeys(node.Content[index], typ.Elem(), path+"."+node.Content[index-1].Value) || changed
		}
		return changed
	}
	if typ.Kind() != reflect.Struct {
		return false
	}
	changed := false
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		if isNonCanonicalRuntimeField(path, keyNode.Value) {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			changed = true
			continue
		}
		if typ == reflect.TypeOf(WebConfig{}) && keyNode.Value == "cors" && valueNode.Kind == yaml.ScalarNode {
			index += 2
			continue
		}
		fieldType, known := canonicalRuntimeFieldType(typ, keyNode.Value, path)
		if !known && path == "limit" {
			fieldType, known = yamlFieldType(reflect.TypeOf(RateLimitConfig{}), keyNode.Value)
		}
		if !known {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			changed = true
			continue
		}
		fieldPath := keyNode.Value
		if path != "" {
			fieldPath = path + "." + keyNode.Value
		}
		changed = removeUnknownConfigKeys(valueNode, fieldType, fieldPath) || changed
		index += 2
	}
	return changed
}

func isNonCanonicalRuntimeField(path, key string) bool {
	aliases := map[string]map[string]struct{}{
		"logging": {
			"access": {}, "server": {}, "error": {}, "debug": {}, "security": {}, "audit": {},
		},
		"logging.access_log":   {"custom": {}, "filename": {}, "keep": {}, "type": {}},
		"logging.server_log":   {"filename": {}, "keep": {}, "type": {}},
		"logging.error_log":    {"filename": {}, "keep": {}, "type": {}},
		"logging.debug_log":    {"filename": {}, "keep": {}, "type": {}},
		"logging.security_log": {"filename": {}, "keep": {}, "type": {}},
		"logging.audit_log":    {"filename": {}, "keep": {}, "type": {}},
		"logging.syslog":       {},
		"logging.syslog.tls":   {"verify_peer": {}, "ca_file": {}, "client_cert_file": {}, "client_key_file": {}},
		"logging.remote":       {"loki": {}, "syslog": {}},
		"metric.loki":          {"push_url": {}, "tenant_id": {}},
		"proxy":                {"additional": {}},
		"security.blocklists":  {"extra_sources": {}, "reject_message": {}},
		"security.reports":     {"retention_days": {}},
		"security":             {"blocked_ips": {}},
		"web.hsts":             {"max_age_seconds": {}},
		"web.headers":          {"honor_sec_gpc": {}},
		"web":                  {"ui": {}},
		"token":                {"cookie_max_age": {}, "idle_purge_days": {}},
		"seo":                  {"canonical": {}, "og_image": {}, "twitter_handle": {}},
		"notify.disk_low":      {"threshold_percent": {}},
		"notify.email.smtp":    {"username": {}},
		"notify.email.from":    {"email": {}},
		"backup":               {"encryption_password": {}},
		"tor":                  {"expose": {}, "use_network": {}},
		"i2p":                  {"expose": {}},
		"geoip":                {"unknown_behavior": {}, "tor_behavior": {}},
		"update":               {"defer_days": {}},
	}
	_, found := aliases[path][key]
	return found
}

func canonicalRuntimeFieldName(typ reflect.Type, key, path string) string {
	if target, ok := canonicalRuntimeNetworkFieldName(typ, key, path); ok {
		return target
	}
	if target, ok := canonicalRuntimeLogFieldName(typ, key); ok {
		return target
	}
	if target, ok := canonicalRuntimeNotifyFieldName(typ, key); ok {
		return target
	}
	if key == "file" {
		if _, ok := yamlFieldType(typ, "filename"); ok {
			return "filename"
		}
	}
	if key == "type" {
		if _, ok := yamlFieldType(typ, "format"); ok {
			return "format"
		}
	}
	if typ == reflect.TypeOf(RemoteLokiConfig{}) {
		if key == "url" {
			return "push_url"
		}
		if key == "tenant" {
			return "tenant_id"
		}
	}
	return key
}

func canonicalRuntimeNetworkFieldName(typ reflect.Type, key, path string) (string, bool) {
	if typ == reflect.TypeOf(BlocklistsConfig{}) && path == "security.blocklists" && key == "message" {
		return "reject_message", true
	}
	if typ == reflect.TypeOf(UpdateConfig{}) && key == "defer" {
		return "defer_days", true
	}
	if typ == reflect.TypeOf(TorConfig{}) {
		if key == "publish_address" {
			return "expose", true
		}
		if key == "outbound" {
			return "use_network", true
		}
	}
	if typ == reflect.TypeOf(I2PConfig{}) && key == "publish_address" {
		return "expose", true
	}
	if typ == reflect.TypeOf(GeoIPConfig{}) {
		if key == "unknown" {
			return "unknown_behavior", true
		}
		if key == "tor" {
			return "tor_behavior", true
		}
	}
	return "", false
}

func canonicalRuntimeLogFieldName(typ reflect.Type, key string) (string, bool) {
	if typ == reflect.TypeOf(AccessLogConfig{}) && key == "pattern" {
		return "custom", true
	}
	if typ == reflect.TypeOf(AuditLogConfig{}) && key == "retention" {
		return "keep", true
	}
	if typ == reflect.TypeOf(canonicalSyslogConfig{}) && key == "debug" {
		return "forward_debug", true
	}
	if typ == reflect.TypeOf(RemoteSyslogTLS{}) {
		if key == "verify" {
			return "verify_peer", true
		}
		if target, ok := map[string]string{"ca": "ca_file", "cert": "client_cert_file", "key": "client_key_file"}[key]; ok {
			return target, true
		}
	}
	return "", false
}

func canonicalRuntimeNotifyFieldName(typ reflect.Type, key string) (string, bool) {
	if typ == reflect.TypeOf(ServerContactPagesConfig{}) {
		if target, ok := map[string]string{"provider": "captcha", "site_key": "captcha_site_key", "secret_key": "captcha_secret_key"}[key]; ok {
			return target, true
		}
	}
	if typ == reflect.TypeOf(TrackingConfig{}) && key == "provider" {
		return "type", true
	}
	if typ == reflect.TypeOf(SMTPConfig{}) && key == "user" {
		return "username", true
	}
	if typ == reflect.TypeOf(EmailFromConfig{}) && key == "address" {
		return "email", true
	}
	if typ == reflect.TypeOf(DiskLowConfig{}) && key == "threshold" {
		return "threshold_percent", true
	}
	return canonicalRuntimeAdditionalFieldName(typ, key)
}

func canonicalRuntimeAdditionalFieldName(typ reflect.Type, key string) (string, bool) {
	if typ == reflect.TypeOf(WebHSTSConfig{}) && key == "max_age" {
		return "max_age_seconds", true
	}
	if typ == reflect.TypeOf(WebHeadersConfig{}) && key == "honor_gpc" {
		return "honor_sec_gpc", true
	}
	if typ == reflect.TypeOf(SecurityReportsConfig{}) && key == "retention" {
		return "retention_days", true
	}
	if typ == reflect.TypeOf(BlocklistsConfig{}) && key == "sources" {
		return "extra_sources", true
	}
	if typ == reflect.TypeOf(TokensConfig{}) {
		if key == "cookie_expiry" {
			return "cookie_max_age", true
		}
		if key == "idle_retention" {
			return "idle_purge_days", true
		}
	}
	if typ == reflect.TypeOf(ConsentConfig{}) && key == "message_sold" {
		return "message_if_sold", true
	}
	if typ == reflect.TypeOf(SEOConfig{}) && key == "canonical_url" {
		return "canonical", true
	}
	if typ == reflect.TypeOf(OpenGraphConfig{}) && key == "image" {
		return "og_image", true
	}
	if typ == reflect.TypeOf(TwitterCardConfig{}) && key == "site" {
		return "twitter_handle", true
	}
	return "", false
}
func canonicalRuntimeFieldType(typ reflect.Type, key, path string) (reflect.Type, bool) {
	if target, ok := canonicalRuntimeCoreFieldType(typ, key, path); ok {
		return target, true
	}
	if target, ok := canonicalRuntimeLogFieldType(typ, key, path); ok {
		return target, true
	}
	if target, ok := canonicalRuntimeNotifyFieldType(typ, key); ok {
		return target, true
	}
	fieldName := canonicalRuntimeFieldName(typ, key, path)
	return yamlFieldType(typ, fieldName)
}

func canonicalRuntimeCoreFieldType(typ reflect.Type, key, path string) (reflect.Type, bool) {
	if typ == reflect.TypeOf(LimitsConfig{}) {
		switch key {
		case "rate":
			return reflect.TypeOf(canonicalRateLimitConfig{}), true
		case "timeout":
			return reflect.TypeOf(canonicalLimitTimeoutConfig{}), true
		}
	}
	if typ == reflect.TypeOf(ServerContactPagesConfig{}) && key == "captcha" {
		return reflect.TypeOf(canonicalContactCaptchaConfig{}), true
	}
	if typ == reflect.TypeOf(UpdateConfig{}) && key == "min_version" {
		return reflect.TypeOf(canonicalUpdateMinVersionConfig{}), true
	}
	if typ == reflect.TypeOf(ComplianceConfig{}) && key == "standards" {
		return reflect.TypeOf([]string{}), true
	}
	if typ == reflect.TypeOf(RateLimitClassConfig{}) && path == "limit.rate.auth_failures" && key == "per_ip" {
		return reflect.TypeOf(0), true
	}
	if typ == reflect.TypeOf(MetricsConfig{}) && key == "allow_unauthenticated" {
		return reflect.TypeOf(true), true
	}
	if typ == reflect.TypeOf(canonicalSyslogConfig{}) && key == "debug" {
		return reflect.TypeOf(true), true
	}
	if typ == reflect.TypeOf(LetsEncryptConfig{}) && key == "dns" {
		return reflect.TypeOf(canonicalDNSConfig{}), true
	}
	if typ == reflect.TypeOf(WebConfig{}) && key == "security_txt" {
		return reflect.TypeOf(WebSecurityConfig{}), true
	}
	if typ == reflect.TypeOf(SecurityConfig{}) && key == "ip_block" {
		return reflect.TypeOf(canonicalIPBlockConfig{}), true
	}
	if typ == reflect.TypeOf(ServerBrandingConfig{}) && (key == "theme" || key == "accent") {
		return reflect.TypeOf(""), true
	}
	return canonicalRuntimeSEOFieldType(typ, key)
}

func canonicalRuntimeSEOFieldType(typ reflect.Type, key string) (reflect.Type, bool) {
	if typ == reflect.TypeOf(OpenGraphConfig{}) && key == "image" {
		return reflect.TypeOf(""), true
	}
	if typ == reflect.TypeOf(TwitterCardConfig{}) && key == "site" {
		return reflect.TypeOf(""), true
	}
	if typ == reflect.TypeOf(MetricsConfig{}) && key == "root_alias" {
		return reflect.TypeOf(true), true
	}
	if typ == reflect.TypeOf(MetricsConfig{}) && key == "allow_unauthenticated" {
		return reflect.TypeOf(true), true
	}
	if typ == reflect.TypeOf(canonicalLokiMetricsConfig{}) && (key == "push_token" || key == "status_token") {
		return reflect.TypeOf(""), true
	}
	return nil, false
}

func canonicalRuntimeLogFieldType(typ reflect.Type, key, path string) (reflect.Type, bool) {
	if typ == reflect.TypeOf(LogsConfig{}) {
		if key == "rotate" || key == "retention" {
			return reflect.TypeOf(""), true
		}
		for section, target := range map[string]reflect.Type{
			"access_log": reflect.TypeOf(AccessLogConfig{}), "server_log": reflect.TypeOf(ServerLogConfig{}),
			"error_log": reflect.TypeOf(ErrorLogConfig{}), "debug_log": reflect.TypeOf(DebugLogConfig{}),
			"security_log": reflect.TypeOf(SecurityLogConfig{}), "audit_log": reflect.TypeOf(AuditLogConfig{}),
		} {
			if key == section {
				return target, true
			}
		}
	}
	if typ == reflect.TypeOf(ScheduleConfig{}) && path == "scheduler" && key != "timezone" && key != "catch_up_window" && key != "tasks" {
		return reflect.TypeOf(ScheduleTaskConfig{}), true
	}
	if typ == reflect.TypeOf(ContactRoleConfig{}) && strings.HasPrefix(key, "webhooks_") && len(key) > len("webhooks_") {
		return reflect.TypeOf(""), true
	}
	if typ == reflect.TypeOf(LogsConfig{}) && key == "syslog" {
		return reflect.TypeOf(canonicalSyslogConfig{}), true
	}
	return canonicalRuntimeSyslogFieldType(typ, key)
}

func canonicalRuntimeSyslogFieldType(typ reflect.Type, key string) (reflect.Type, bool) {
	if typ != reflect.TypeOf(canonicalSyslogConfig{}) {
		return nil, false
	}
	if key == "tls" {
		return reflect.TypeOf(RemoteSyslogTLS{}), true
	}
	if strings.HasPrefix(key, "tls_") {
		return yamlFieldType(reflect.TypeOf(RemoteSyslogTLS{}), strings.TrimPrefix(key, "tls_"))
	}
	return yamlFieldType(typ, key)
}

func canonicalRuntimeNotifyFieldType(typ reflect.Type, key string) (reflect.Type, bool) {
	if typ == reflect.TypeOf(EmailNotificationsConfig{}) {
		for prefix, targetType := range map[string]reflect.Type{
			"smtp_": reflect.TypeOf(SMTPConfig{}), "from_": reflect.TypeOf(EmailFromConfig{}),
			"events_": reflect.TypeOf(EmailEventsConfig{}),
		} {
			if strings.HasPrefix(key, prefix) {
				return yamlFieldType(targetType, strings.TrimPrefix(key, prefix))
			}
		}
	}
	if typ == reflect.TypeOf(MetricsConfig{}) && (key == "prometheus" || key == "grafana" || key == "loki") {
		if key == "loki" {
			return reflect.TypeOf(canonicalLokiMetricsConfig{}), true
		}
		return reflect.TypeOf(canonicalMetricsServiceConfig{}), true
	}
	return nil, false
}
func canonicalizeCanonicalYAMLKeys(root *yaml.Node) {
	flattenContactWebhooks(root)
	flattenPrivacyConsent(root)
	canonicalizeAnalyticsYAMLKeys(root)
	canonicalizeWebYAMLKeys(root)
	canonicalizeTokenYAMLKeys(root)
	canonicalizeSEOYAMLKeys(root)
	canonicalizeBrandingYAMLKeys(root)
	canonicalizeSecurityYAMLKeys(root)
	logNode := yamlMapValue(root, "log")
	canonicalizeLogYAMLKeys(root, logNode)
	canonicalizeMetricsYAMLKeys(root)
	canonicalizeProxyYAMLKeys(root)
	canonicalizeBackupYAMLKeys(root)
	canonicalizeNotifyNode(root)
}

func canonicalizeAnalyticsYAMLKeys(root *yaml.Node) {
	for _, section := range []string{"analytics", "tracking"} {
		if analytics := yamlMapValue(root, section); analytics != nil {
			renameYAMLKey(analytics, "provider", "type")
		}
	}
}

func canonicalizeSecurityYAMLKeys(root *yaml.Node) {
	security := yamlMapValue(root, "security")
	if security == nil {
		return
	}
	if blocklists := yamlMapValue(security, "blocklists"); blocklists != nil {
		renameYAMLKey(blocklists, "sources", "extra_sources")
		renameYAMLKey(blocklists, "message", "reject_message")
	}
	if reports := yamlMapValue(security, "reports"); reports != nil {
		if retention := removeYAMLKey(reports, "retention"); retention != nil {
			if retention.Kind == yaml.ScalarNode && strings.HasSuffix(retention.Value, "d") {
				retention.Value = strings.TrimSuffix(retention.Value, "d")
				retention.Tag = "!!int"
			}
			setYAMLNodePath(root, []string{"security", "reports", "retention_days"}, retention)
		}
	}
	if ipBlock := yamlMapValue(security, "ip_block"); ipBlock != nil {
		if addresses := removeYAMLKey(ipBlock, "addresses"); addresses != nil {
			setYAMLNodePath(root, []string{"security", "blocked_ips"}, addresses)
		}
		removeYAMLKey(security, "ip_block")
	}
}

func canonicalizeBrandingYAMLKeys(root *yaml.Node) {
	branding := yamlMapValue(root, "branding")
	if branding == nil {
		return
	}
	ui := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, key := range []string{"theme", "accent"} {
		if value := removeYAMLKey(branding, key); value != nil {
			ui.Content = append(ui.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
		}
	}
	if len(ui.Content) > 0 {
		mergeYAMLSection(root, "web", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "ui"}, ui,
		}})
	}
}

func canonicalizeWebYAMLKeys(root *yaml.Node) {
	web := yamlMapValue(root, "web")
	if web == nil {
		return
	}
	if value := removeYAMLKey(web, "security_txt"); value != nil {
		mergeYAMLSection(web, "security", value)
	}
	if hsts := yamlMapValue(web, "hsts"); hsts != nil {
		renameYAMLKey(hsts, "max_age", "max_age_seconds")
	}
	if headers := yamlMapValue(web, "headers"); headers != nil {
		renameYAMLKey(headers, "honor_gpc", "honor_sec_gpc")
	}
}

func canonicalizeTokenYAMLKeys(root *yaml.Node) {
	token := yamlMapValue(root, "token")
	if token == nil {
		return
	}
	renameYAMLKey(token, "cookie_expiry", "cookie_max_age")
	renameYAMLKey(token, "idle_retention", "idle_purge_days")
}

func canonicalizeSEOYAMLKeys(root *yaml.Node) {
	seo := yamlMapValue(root, "seo")
	if seo == nil {
		return
	}
	renameYAMLKey(seo, "canonical_url", "canonical")
	if openGraph := yamlMapValue(seo, "opengraph"); openGraph != nil {
		if image := removeYAMLKey(openGraph, "image"); image != nil {
			setYAMLNodePath(root, []string{"seo", "og_image"}, image)
		}
	}
	if twitter := yamlMapValue(seo, "twitter"); twitter != nil {
		if site := removeYAMLKey(twitter, "site"); site != nil {
			setYAMLNodePath(root, []string{"seo", "twitter_handle"}, site)
		}
	}
}

func canonicalizeLetsEncryptDNSForMarshal(root *yaml.Node) {
	letsencrypt := yamlMapValue(yamlMapValue(root, "ssl"), "letsencrypt")
	if letsencrypt == nil {
		return
	}
	dns := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, item := range []struct{ source, target string }{{"dns_provider", "provider"}, {"dns_credentials", "credentials"}} {
		if value := removeYAMLKey(letsencrypt, item.source); value != nil {
			dns.Content = append(dns.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: item.target}, value)
		}
	}
	if len(dns.Content) > 0 {
		setYAMLNodePath(root, []string{"ssl", "letsencrypt", "dns"}, dns)
	}
}

func canonicalizeLogYAMLKeys(root, logNode *yaml.Node) {
	canonicalizeLocalLogYAMLKeys(root, logNode)
	canonicalizeLogSectionKeys(logNode)
	canonicalizeRemoteLogYAMLKeys(root, logNode)
}

func canonicalizeLocalLogYAMLKeys(root, logNode *yaml.Node) {
	if logNode == nil {
		return
	}
	for _, section := range []string{"access", "server", "error", "debug", "security", "audit"} {
		renameYAMLKey(logNode, section+"_log", section)
	}
	for _, key := range []string{"custom", "rotate", "keep"} {
		if value := removeYAMLKey(logNode, key); value != nil {
			setYAMLNodePath(root, []string{"log", "defaults", key}, value)
		}
	}
	if value := removeYAMLKey(logNode, "retention"); value != nil {
		setYAMLNodePath(root, []string{"log", "defaults", "keep"}, value)
	}
	canonicalizeLocalSyslogKeys(logNode)
}

func canonicalizeLocalSyslogKeys(logNode *yaml.Node) {
	syslog := yamlMapValue(logNode, "syslog")
	if syslog == nil {
		return
	}
	renameYAMLKey(syslog, "debug", "forward_debug")
	if tls := yamlMapValue(syslog, "tls"); tls != nil {
		renameYAMLKey(tls, "verify", "verify_peer")
		renameYAMLKey(tls, "ca", "ca_file")
		renameYAMLKey(tls, "cert", "client_cert_file")
		renameYAMLKey(tls, "key", "client_key_file")
	}
}

func canonicalizeLogSectionKeys(logNode *yaml.Node) {
	for _, kind := range []string{"access", "server", "error", "audit", "security", "auth", "app", "debug"} {
		settings := yamlMapValue(logNode, kind)
		renameYAMLKey(settings, "filename", "file")
		renameYAMLKey(settings, "format", "type")
		if kind == "access" {
			renameYAMLKey(settings, "pattern", "custom")
		}
		renameYAMLKey(settings, "retention", "keep")
	}
}

func canonicalizeRemoteLogYAMLKeys(root, logNode *yaml.Node) {
	remote := yamlMapValue(logNode, "remote")
	if remote == nil {
		return
	}
	if loki := yamlMapValue(remote, "loki"); loki != nil {
		canonicalizeRemoteLokiYAMLKeys(root, remote, loki)
	}
	if syslog := yamlMapValue(remote, "syslog"); syslog != nil {
		mergeYAMLSection(logNode, "syslog", syslog)
		removeYAMLKey(remote, "syslog")
	}
	if len(remote.Content) == 0 {
		removeYAMLKey(logNode, "remote")
	}
}

func canonicalizeRemoteLokiYAMLKeys(root, remote, loki *yaml.Node) {
	renameYAMLKey(loki, "push_url", "url")
	renameYAMLKey(loki, "tenant_id", "tenant")
	if auth := yamlMapValue(loki, "auth"); auth != nil {
		for _, key := range []string{"bearer_token", "username", "password"} {
			if value := removeYAMLKey(auth, key); value != nil {
				target := key
				if key == "bearer_token" {
					target = "push_token"
				}
				parts := strings.Split(target, ".")
				setYAMLNodePath(root, append([]string{"metrics", "loki"}, parts...), value)
			}
		}
		if len(auth.Content) == 0 {
			removeYAMLKey(loki, "auth")
		}
	}
	mergeYAMLSection(root, "metrics", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "loki"}, loki,
	}})
	removeYAMLKey(remote, "loki")
}
func canonicalizeMetricsYAMLKeys(root *yaml.Node) {
	if metrics := yamlMapValue(root, "metrics"); metrics != nil {
		if value := removeYAMLKey(yamlMapValue(metrics, "root"), "enabled"); value != nil {
			setYAMLNodePath(root, []string{"metrics", "root_alias"}, value)
		}
		if value := removeYAMLKey(yamlMapValue(metrics, "auth"), "allow_unauthenticated"); value != nil {
			setYAMLNodePath(root, []string{"metrics", "allow_unauthenticated"}, value)
		}
	}
	metrics := yamlMapValue(root, "metrics")
	if auth := yamlMapValue(metrics, "auth"); auth != nil {
		if tokens := yamlMapValue(auth, "tokens"); tokens != nil {
			for _, item := range []struct{ service, target string }{{"prometheus", "metrics.prometheus.token"}, {"grafana", "metrics.grafana.token"}, {"loki", "metrics.loki.status_token"}} {
				if value := removeYAMLKey(tokens, item.service); value != nil {
					setYAMLNodePath(root, strings.Split(item.target, "."), value)
				}
			}
			if len(tokens.Content) == 0 {
				removeYAMLKey(auth, "tokens")
			}
		}
		if len(auth.Content) == 0 {
			removeYAMLKey(metrics, "auth")
		}
	}
}

func canonicalizeProxyYAMLKeys(root *yaml.Node) {
	proxy := yamlMapValue(root, "proxy")
	renameYAMLKey(proxy, "additional", "trusted")
}

func canonicalizeBackupYAMLKeys(root *yaml.Node) {
	backup := yamlMapValue(root, "backup")
	if value := removeYAMLKey(backup, "encryption_password"); value != nil {
		encryption := yamlMapValue(backup, "encryption")
		if encryption == nil {
			encryption = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setYAMLNodePath(root, []string{"backup", "encryption"}, encryption)
		}
		if yamlMapValue(encryption, "password") == nil {
			setYAMLNodePath(root, []string{"backup", "encryption", "password"}, value)
		}
	}
}

func flattenPrivacyConsent(root *yaml.Node) {
	privacy := yamlMapValue(root, "privacy")
	consent := yamlMapValue(privacy, "consent")
	if consent == nil || consent.Kind != yaml.MappingNode {
		return
	}
	for _, item := range []struct{ group, key, target string }{
		{"policy", "text", "policy_text"},
		{"policy", "url", "policy_url"},
		{"policy", "version", "policy_version"},
		{"buttons", "decline", "buttons_decline"},
		{"buttons", "accept", "buttons_accept"},
	} {
		group := yamlMapValue(consent, item.group)
		if value := removeYAMLKey(group, item.key); value != nil {
			if yamlMapValue(consent, item.target) == nil {
				consent.Content = append(consent.Content,
					&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: item.target}, value)
			}
		}
		if group != nil && len(group.Content) == 0 {
			removeYAMLKey(consent, item.group)
		}
	}
}

func flattenContactWebhooks(root *yaml.Node) {
	contact := yamlMapValue(root, "contact")
	if contact == nil || contact.Kind != yaml.MappingNode {
		return
	}
	for roleIndex := 0; roleIndex+1 < len(contact.Content); roleIndex += 2 {
		role := contact.Content[roleIndex+1]
		webhooks := yamlMapValue(role, "webhooks")
		if webhooks == nil || webhooks.Kind != yaml.MappingNode {
			continue
		}
		for index := 0; index+1 < len(webhooks.Content); index += 2 {
			key := "webhooks_" + webhooks.Content[index].Value
			if yamlMapValue(role, key) == nil {
				role.Content = append(role.Content,
					&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
					webhooks.Content[index+1])
			}
		}
		removeYAMLKey(role, "webhooks")
	}
}

func canonicalizeNotifyNode(root *yaml.Node) {
	notify := yamlMapValue(root, "notify")
	if diskLow := yamlMapValue(notify, "disk_low"); diskLow != nil {
		renameYAMLKey(diskLow, "threshold", "threshold_percent")
	}
	email := yamlMapValue(notify, "email")
	if email == nil {
		return
	}
	canonicalizeNotifySMTP(root, email)
	canonicalizeNotifyFrom(root, email)
	canonicalizeNotifyEvents(root, email)
}

func canonicalizeNotifySMTP(root, email *yaml.Node) {
	smtp := yamlMapValue(email, "smtp")
	if smtp == nil {
		return
	}
	renameYAMLKey(smtp, "user", "username")
	if tls := yamlMapValue(smtp, "tls"); tls != nil {
		if mode := removeYAMLKey(tls, "mode"); mode != nil {
			removeYAMLKey(smtp, "tls")
			smtp.Content = append(smtp.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "tls"}, mode)
		}
	}
	for _, key := range []string{"host", "port", "username", "password", "tls"} {
		if value := removeYAMLKey(smtp, key); value != nil {
			setYAMLNodePath(root, []string{"notify", "email", "smtp_" + key}, value)
		}
	}
	if len(smtp.Content) == 0 {
		removeYAMLKey(email, "smtp")
	}
}

func canonicalizeNotifyFrom(root, email *yaml.Node) {
	from := yamlMapValue(email, "from")
	if from == nil {
		return
	}
	renameYAMLKey(from, "address", "email")
	for _, key := range []string{"name", "email"} {
		if value := removeYAMLKey(from, key); value != nil {
			setYAMLNodePath(root, []string{"notify", "email", "from_" + key}, value)
		}
	}
	if len(from.Content) == 0 {
		removeYAMLKey(email, "from")
	}
}

func canonicalizeNotifyEvents(root, email *yaml.Node) {
	events := yamlMapValue(email, "events")
	if events == nil {
		return
	}
	if events.Kind == yaml.SequenceNode {
		mapping := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, event := range events.Content {
			if event.Kind == yaml.ScalarNode {
				mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: event.Value}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
			}
		}
		removeYAMLKey(email, "events")
		setYAMLNodePath(root, []string{"notify", "email", "events"}, mapping)
		events = mapping
	}
	if events.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(events.Content); {
		key, value := events.Content[index], events.Content[index+1]
		removeYAMLKey(events, key.Value)
		setYAMLNodePath(root, []string{"notify", "email", "events_" + key.Value}, value)
	}
	removeYAMLKey(email, "events")
}
func renameYAMLKey(node *yaml.Node, oldKey, newKey string) {
	value := removeYAMLKey(node, oldKey)
	if value == nil || yamlMapValue(node, newKey) != nil {
		return
	}
	node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: newKey}, value)
}

func removeYAMLKey(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key {
			value := node.Content[index+1]
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			return value
		}
	}
	return nil
}

func setYAMLNodePath(root *yaml.Node, path []string, value *yaml.Node) {
	if root == nil || root.Kind != yaml.MappingNode || len(path) == 0 {
		return
	}
	current := root
	for _, part := range path[:len(path)-1] {
		next := yamlMapValue(current, part)
		if next == nil {
			next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Line: value.Line, Column: value.Column}
			current.Content = append(current.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: part, Line: value.Line, Column: value.Column}, next)
		}
		current = next
	}
	key := path[len(path)-1]
	if yamlMapValue(current, key) == nil {
		current.Content = append(current.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key, Line: value.Line, Column: value.Column}, value)
	}
}

func mergeYAMLSection(root *yaml.Node, section string, incoming *yaml.Node) {
	existing := yamlMapValue(root, section)
	if existing == nil {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: section}, incoming)
		return
	}
	if existing.Kind == yaml.MappingNode && incoming.Kind == yaml.MappingNode {
		for index := 0; index+1 < len(incoming.Content); index += 2 {
			if yamlMapValue(existing, incoming.Content[index].Value) == nil {
				existing.Content = append(existing.Content, incoming.Content[index], incoming.Content[index+1])
			}
		}
	}
}

func reorderYAMLMapping(node *yaml.Node) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	rank := make(map[string]int, len(canonicalSectionOrder))
	for index, key := range canonicalSectionOrder {
		rank[key] = index
	}
	pairs := make([][2]*yaml.Node, 0, len(node.Content)/2)
	for index := 0; index+1 < len(node.Content); index += 2 {
		pairs = append(pairs, [2]*yaml.Node{node.Content[index], node.Content[index+1]})
	}
	sort.SliceStable(pairs, func(left, right int) bool {
		leftRank, leftKnown := rank[pairs[left][0].Value]
		rightRank, rightKnown := rank[pairs[right][0].Value]
		if leftKnown != rightKnown {
			return leftKnown
		}
		if leftKnown {
			return leftRank < rightRank
		}
		return pairs[left][0].Value < pairs[right][0].Value
	})
	node.Content = node.Content[:0]
	for _, pair := range pairs {
		node.Content = append(node.Content, pair[0], pair[1])
	}
}

func (config *ServerConfig) UnmarshalYAML(node *yaml.Node) error {
	if config == nil || node == nil {
		return fmt.Errorf("configuration target and YAML node are required")
	}
	canonicalizeConfigNode(node)
	var root map[string]interface{}
	if err := node.Decode(&root); err != nil {
		return err
	}
	if root == nil {
		root = make(map[string]interface{})
	}
	runtimeConfig, err := canonicalToRuntimeConfig(root)
	if err != nil {
		return err
	}
	data, err := yaml.Marshal(runtimeConfig)
	if err != nil {
		return err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return err
	}
	type runtimeConfigType ServerConfig
	if len(document.Content) > 0 {
		normalizeYAMLBoolFields(document.Content[0], reflect.TypeOf(runtimeConfigType{}), "")
	}
	data, err = yaml.Marshal(&document)
	if err != nil {
		return err
	}
	decoded := runtimeConfigType(*config)
	if err := yaml.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*config = ServerConfig(decoded)
	return nil
}

func canonicalToRuntimeConfig(root map[string]interface{}) (map[string]interface{}, error) {
	canonicalizeRootSections(root)
	canonicalizeLetsEncryptDNSMap(root)
	canonicalizeCurrentRuntimeKeys(root)
	canonicalKeysToRuntime(root)
	server, _ := root["server"].(map[string]interface{})
	if server == nil {
		server = make(map[string]interface{})
		root["server"] = server
	}
	delete(server, "database")
	if web, ok := root["web"].(map[string]interface{}); ok {
		if value, exists := web["cors"]; exists {
			mergeSection(server, "cors", runtimeCORSValue(value))
			delete(web, "cors")
		}
	}
	if _, exists := server["cors"]; !exists {
		server["cors"] = map[string]interface{}{
			"allowed_origins":   []interface{}{"*"},
			"allow_credentials": false,
			"max_age":           86400,
		}
	}
	for section, value := range root {
		if section == "server" {
			continue
		}
		if _, isRoot := runtimeRootSections[section]; isRoot {
			continue
		}
		if section == "limit" {
			limits, rateLimits := splitRuntimeLimits(value)
			mergeSection(server, "rate_limit", rateLimits)
			mergeSection(server, "limits", limits)
			delete(root, section)
			continue
		}
		internal, supported := runtimeServerSection(section)
		if !supported {
			continue
		}
		mergeSection(server, internal, value)
		delete(root, section)
	}
	return root, nil
}

func canonicalizeCurrentRuntimeKeys(root map[string]interface{}) {
	canonicalizeRuntimeLimitKeys(root)
	canonicalizeRuntimeUpdateKeys(root)
	canonicalizeRuntimeNamedMapKeys(root)
	canonicalizeRuntimeContactKeys(root)
	canonicalizeRuntimeComplianceMapKeys(root)
}

func canonicalizeRuntimeLimitKeys(root map[string]interface{}) {
	limit, ok := root["limit"].(map[string]interface{})
	if !ok {
		return
	}
	if timeout, ok := limit["timeout"].(map[string]interface{}); ok {
		for _, name := range []string{"read", "write"} {
			if value, exists := timeout[name]; exists {
				limit[name+"_timeout"] = value
			}
		}
		delete(limit, "timeout")
	}
	rate, ok := limit["rate"].(map[string]interface{})
	if !ok {
		return
	}
	mapped := make(map[string]interface{})
	for _, name := range []string{"read", "write", "health"} {
		if value, exists := rate[name]; exists {
			setMapPathDefault(value, 60, "window")
			mapped[name] = value
		}
	}
	canonicalizeRuntimeRateLimitKeys(rate, mapped)
	for key, value := range mapped {
		limit[key] = value
	}
	delete(limit, "rate")
}

func canonicalizeRuntimeRateLimitKeys(rate, mapped map[string]interface{}) {
	if value, exists := rate["token_ops"]; exists {
		setMapPathDefault(value, 900, "window")
		mapped["strict"] = value
	}
	if failures, ok := rate["auth_failures"].(map[string]interface{}); ok {
		mappedFailures := map[string]interface{}{"window": 900}
		if value, exists := failures["per_ip"]; exists {
			mappedFailures["requests"] = value
		}
		mapped["auth_failures"] = mappedFailures
	}
	if value, exists := rate["per_client_max"]; exists {
		mapped["global_burst"] = value
	}
}

func canonicalizeRuntimeUpdateKeys(root map[string]interface{}) {
	update, ok := root["update"].(map[string]interface{})
	if !ok {
		return
	}
	if value, exists := update["defer"]; exists {
		update["defer_days"] = value
		delete(update, "defer")
	}
	if minVersion, ok := update["min_version"].(map[string]interface{}); ok {
		if value, exists := minVersion["cli"]; exists {
			update["cli_min_version"] = value
		}
		delete(update, "min_version")
	}
}

func canonicalizeRuntimeNamedMapKeys(root map[string]interface{}) {
	for section, fields := range map[string]map[string]string{
		"tor":   {"publish_address": "expose", "outbound": "use_network"},
		"i2p":   {"publish_address": "expose"},
		"geoip": {"unknown": "unknown_behavior", "tor": "tor_behavior"},
	} {
		values, _ := root[section].(map[string]interface{})
		for source, target := range fields {
			if value, exists := values[source]; exists {
				values[target] = value
				delete(values, source)
			}
		}
	}
}

func canonicalizeRuntimeContactKeys(root map[string]interface{}) {
	page, ok := root["page"].(map[string]interface{})
	if !ok {
		return
	}
	contact, ok := page["contact"].(map[string]interface{})
	if !ok {
		return
	}
	captcha, ok := contact["captcha"].(map[string]interface{})
	if !ok {
		return
	}
	provider, hasProvider := captcha["provider"]
	if value, exists := captcha["site_key"]; exists {
		contact["captcha_site_key"] = value
	}
	if value, exists := captcha["secret_key"]; exists {
		contact["captcha_secret_key"] = value
	}
	delete(contact, "captcha")
	if hasProvider {
		contact["captcha"] = provider
	}
}

func canonicalizeRuntimeComplianceMapKeys(root map[string]interface{}) {
	compliance, ok := root["compliance"].(map[string]interface{})
	if !ok {
		return
	}
	if single, ok := compliance["standards"].(string); ok {
		compliance["standards"] = []interface{}{single}
	}
	standards, ok := compliance["standards"].([]interface{})
	if !ok {
		return
	}
	for _, standard := range standards {
		if name, ok := standard.(string); ok {
			compliance[name] = true
		}
	}
	delete(compliance, "standards")
}
func setMapPathDefault(root interface{}, value interface{}, path ...string) {
	current, ok := root.(map[string]interface{})
	if !ok || len(path) == 0 {
		return
	}
	for _, name := range path[:len(path)-1] {
		next, ok := current[name].(map[string]interface{})
		if !ok {
			next = make(map[string]interface{})
			current[name] = next
		}
		current = next
	}
	if _, exists := current[path[len(path)-1]]; !exists {
		current[path[len(path)-1]] = value
	}
}

func canonicalizeLetsEncryptDNSMap(root map[string]interface{}) {
	ssl, _ := root["ssl"].(map[string]interface{})
	letsencrypt, _ := ssl["letsencrypt"].(map[string]interface{})
	dns, _ := letsencrypt["dns"].(map[string]interface{})
	if len(dns) == 0 {
		return
	}
	if value, ok := dns["provider"]; ok {
		if _, exists := letsencrypt["dns_provider"]; !exists {
			letsencrypt["dns_provider"] = value
		}
	}
	if value, ok := dns["credentials"]; ok {
		if _, exists := letsencrypt["dns_credentials"]; !exists {
			letsencrypt["dns_credentials"] = value
		}
	}
	delete(letsencrypt, "dns")
}

func canonicalizeRootSections(root map[string]interface{}) {
	for key, value := range root {
		if key == "announcements" {
			mergeSection(root, "web", map[string]interface{}{"announcements": value})
			delete(root, key)
			continue
		}
		if key == "domains" {
			mergeSection(root, "web", map[string]interface{}{"custom_domains": value})
			delete(root, key)
			continue
		}
		if key == "maps" {
			mergeSection(root, "third_party", map[string]interface{}{"maps": value})
			delete(root, key)
			continue
		}
		canonical, ok := canonicalRuntimeSections[key]
		if !ok || canonical == key {
			continue
		}
		mergeSection(root, canonical, value)
		delete(root, key)
	}
}

func canonicalizeThirdPartyMapsYAMLNode(root *yaml.Node) {
	thirdParty := yamlMapValue(root, "third_party")
	if thirdParty == nil || thirdParty.Kind != yaml.MappingNode {
		return
	}
	maps := yamlMapValue(thirdParty, "maps")
	if maps == nil {
		return
	}
	removeYAMLKey(thirdParty, "maps")
	if len(thirdParty.Content) == 0 {
		removeYAMLKey(root, "third_party")
	}
	mergeYAMLSection(root, "maps", maps)
}

func canonicalKeysToRuntime(root map[string]interface{}) {
	canonicalDatabaseCacheToRuntime(root)
	canonicalContactWebhooksToRuntime(root)
	canonicalSchedulerTasksToRuntime(root)
	canonicalProxyKeysToRuntime(root)
	canonicalMetricsKeysToRuntime(root)
	canonicalLoggingKeysToRuntime(root)
	canonicalBackupKeysToRuntime(root)
	canonicalEmailKeysToRuntime(root)
}

func canonicalDatabaseCacheToRuntime(root map[string]interface{}) {
	database, _ := root["db"].(map[string]interface{})
	databaseCache, _ := database["cache"].(map[string]interface{})
	if len(databaseCache) == 0 {
		return
	}
	cache, _ := root["cache"].(map[string]interface{})
	if cache == nil {
		cache = make(map[string]interface{})
	}
	for key, value := range databaseCache {
		switch key {
		case "type", "url", "host", "port", "password", "db", "pool_size", "timeout":
			cache[key] = value
		case "user":
			cache["username"] = value
		case "key_prefix":
			cache["prefix"] = value
		case "tls":
			tls, _ := value.(map[string]interface{})
			for tlsKey, tlsValue := range tls {
				switch tlsKey {
				case "mode":
					mode := strings.ToLower(strings.TrimSpace(fmt.Sprint(tlsValue)))
					cache["tls_mode"] = mode
					cache["tls"] = mode != "off" && mode != ""
					cache["tls_skip_verify"] = mode == "require"
				case "ca":
					cache["tls_ca"] = tlsValue
				case "cert":
					cache["tls_cert"] = tlsValue
				case "key":
					cache["tls_key"] = tlsValue
				}
			}
		}
	}
	root["cache"] = cache
}

func canonicalizeCacheYAMLNode(root *yaml.Node) {
	cache := yamlMapValue(root, "cache")
	if cache == nil || cache.Kind != yaml.MappingNode {
		return
	}
	database := yamlMapValue(root, "db")
	removeYAMLKey(database, "cache")
	settings := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	tls := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	remaining := make([]*yaml.Node, 0, 2)
	for index := 0; index+1 < len(cache.Content); index += 2 {
		key, value := cache.Content[index], cache.Content[index+1]
		switch key.Value {
		case "dir":
			remaining = append(remaining, key, value)
		case "type", "url", "host", "port", "password", "db", "pool_size", "timeout":
			settings.Content = append(settings.Content, key, value)
		case "username":
			key.Value = "user"
			settings.Content = append(settings.Content, key, value)
		case "prefix":
			key.Value = "key_prefix"
			settings.Content = append(settings.Content, key, value)
		case "tls_mode":
			key.Value = "mode"
			tls.Content = append(tls.Content, key, value)
		case "tls_ca":
			key.Value = "ca"
			tls.Content = append(tls.Content, key, value)
		case "tls_cert":
			key.Value = "cert"
			tls.Content = append(tls.Content, key, value)
		case "tls_key":
			key.Value = "key"
			tls.Content = append(tls.Content, key, value)
		}
	}
	if len(tls.Content) > 0 {
		settings.Content = append(settings.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "tls"}, tls)
	}
	cache.Content = remaining
	if len(settings.Content) == 0 {
		return
	}
	mergeYAMLSection(root, "db", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: "cache"}, settings,
	}})
}

func canonicalProxyKeysToRuntime(root map[string]interface{}) {
	proxy, _ := root["proxy"].(map[string]interface{})
	if proxy != nil {
		renameMapKey(proxy, "trusted", "additional")
	}
}

func canonicalLoggingKeysToRuntime(root map[string]interface{}) {
	logSettings, _ := root["log"].(map[string]interface{})
	if logSettings == nil {
		logSettings = make(map[string]interface{})
		root["log"] = logSettings
	}
	for _, kind := range []string{"access", "server", "error", "audit", "security", "auth", "app", "debug"} {
		settings, _ := logSettings[kind].(map[string]interface{})
		if settings == nil {
			continue
		}
		renameMapKey(settings, "file", "filename")
		renameMapKey(settings, "type", "format")
	}
	for _, key := range []string{"custom", "rotate", "keep"} {
		if value, exists := logSettings[key]; exists {
			defaults, _ := logSettings["defaults"].(map[string]interface{})
			if defaults == nil {
				defaults = make(map[string]interface{})
				logSettings["defaults"] = defaults
			}
			if _, hasDefault := defaults[key]; !hasDefault {
				defaults[key] = value
			}
			delete(logSettings, key)
		}
	}
	canonicalLokiMetricsToRuntime(root, logSettings)
	canonicalSyslogToRuntime(logSettings)
}

func canonicalBackupKeysToRuntime(root map[string]interface{}) {
	backup, _ := root["backup"].(map[string]interface{})
	if backup == nil {
		backup = make(map[string]interface{})
		root["backup"] = backup
	}
	if password, ok := nestedMapValue(backup, "encryption", "password"); ok {
		if _, exists := backup["encryption_password"]; !exists {
			backup["encryption_password"] = password
		}
		deleteMapPath(backup, "encryption", "password")
	}
}

func canonicalMetricsKeysToRuntime(root map[string]interface{}) {
	metrics, _ := root["metrics"].(map[string]interface{})
	if metrics == nil {
		metrics = make(map[string]interface{})
		root["metrics"] = metrics
	}
	if value, exists := metrics["root_alias"]; exists {
		rootConfig, _ := metrics["root"].(map[string]interface{})
		if rootConfig == nil {
			rootConfig = make(map[string]interface{})
			metrics["root"] = rootConfig
		}
		rootConfig["enabled"] = value
		delete(metrics, "root_alias")
	}
	if value, exists := metrics["allow_unauthenticated"]; exists {
		auth, _ := metrics["auth"].(map[string]interface{})
		if auth == nil {
			auth = make(map[string]interface{})
			metrics["auth"] = auth
		}
		if _, hasValue := auth["allow_unauthenticated"]; !hasValue {
			auth["allow_unauthenticated"] = value
		}
		delete(metrics, "allow_unauthenticated")
	}
	for _, service := range []string{"prometheus", "grafana"} {
		path := []string{"metrics", service, "token"}
		if value, ok := nestedMapValue(root, path...); ok {
			setMapPath(metrics, value, "auth", "tokens", service)
			deleteMapPath(root, path...)
		}
	}
	if value, ok := nestedMapValue(root, "metrics", "loki", "status_token"); ok {
		setMapPath(metrics, value, "auth", "tokens", "loki")
		deleteMapPath(root, "metrics", "loki", "status_token")
	}
}

func canonicalLokiMetricsToRuntime(root map[string]interface{}, logSettings map[string]interface{}) {
	metrics, _ := root["metrics"].(map[string]interface{})
	if loki, _ := metrics["loki"].(map[string]interface{}); loki != nil {
		remote := make(map[string]interface{})
		for _, field := range []string{"enabled", "labels", "batch_size", "flush_interval", "queue_capacity"} {
			if value, ok := loki[field]; ok {
				remote[field] = value
			}
		}
		if value, ok := loki["debug"]; ok {
			remote["forward_debug"] = value
		}
		if value, ok := loki["url"]; ok {
			remote["push_url"] = value
		}
		if value, ok := loki["tenant"]; ok {
			remote["tenant_id"] = value
		}
		if value, ok := loki["environment"]; ok {
			labels, _ := remote["labels"].(map[string]interface{})
			if labels == nil {
				labels = make(map[string]interface{})
			}
			labels["environment"] = value
			remote["labels"] = labels
		}
		auth := make(map[string]interface{})
		if value, ok := nestedMapValue(loki, "push_token"); ok {
			auth["bearer_token"] = value
		}
		for _, key := range []string{"user", "password"} {
			if value, ok := loki[key]; ok {
				if key == "user" {
					auth["username"] = value
				} else {
					auth[key] = value
				}
			}
		}
		if len(auth) > 0 {
			remote["auth"] = auth
		}
		setMapPath(logSettings, remote, "remote", "loki")
		delete(metrics, "loki")
	}
}

func canonicalSyslogToRuntime(logSettings map[string]interface{}) {
	if syslog, _ := logSettings["syslog"].(map[string]interface{}); syslog != nil {
		remote, _ := logSettings["remote"].(map[string]interface{})
		if remote == nil {
			remote = make(map[string]interface{})
			logSettings["remote"] = remote
		}
		settings := make(map[string]interface{}, len(syslog))
		for key, value := range syslog {
			settings[key] = value
		}
		tls := make(map[string]interface{})
		for _, field := range []string{"verify_peer", "ca_file", "client_cert_file", "client_key_file"} {
			key := "tls_" + field
			if value, ok := settings[key]; ok {
				tls[field] = value
				delete(settings, key)
			}
		}
		if len(tls) > 0 {
			settings["tls"] = tls
		}
		remote["syslog"] = settings
		delete(logSettings, "syslog")
	}
}

func canonicalEmailKeysToRuntime(root map[string]interface{}) {
	emailValue, _ := nestedMapValue(root, "notify", "email")
	email, _ := emailValue.(map[string]interface{})
	if email == nil {
		return
	}
	canonicalizeRuntimeNestedSMTP(email)
	canonicalizeRuntimeNestedEmailFrom(email)
	canonicalizeRuntimeEmailEvents(email)
	canonicalizeRuntimeFlatSMTPKeys(email)
	canonicalizeRuntimeFlatFromKeys(email)
	canonicalizeRuntimeFlatEventKeys(email)
}

func canonicalizeRuntimeNestedSMTP(email map[string]interface{}) {
	smtp, ok := email["smtp"].(map[string]interface{})
	if !ok {
		return
	}
	if value, exists := smtp["user"]; exists {
		if _, hasUsername := smtp["username"]; !hasUsername {
			smtp["username"] = value
		}
		delete(smtp, "user")
	}
	if tls, ok := smtp["tls"].(map[string]interface{}); ok {
		if mode, exists := tls["mode"]; exists {
			smtp["tls"] = mode
		}
	}
}

func canonicalizeRuntimeNestedEmailFrom(email map[string]interface{}) {
	from, ok := email["from"].(map[string]interface{})
	if !ok {
		return
	}
	if value, exists := from["address"]; exists {
		if _, hasEmail := from["email"]; !hasEmail {
			from["email"] = value
		}
		delete(from, "address")
	}
}

func canonicalizeRuntimeEmailEvents(email map[string]interface{}) {
	events, ok := email["events"].([]interface{})
	if !ok {
		return
	}
	selected := make(map[string]interface{}, len(events))
	for _, event := range events {
		if name, ok := event.(string); ok {
			selected[name] = true
		}
	}
	email["events"] = selected
}

func canonicalizeRuntimeFlatSMTPKeys(email map[string]interface{}) {
	for _, key := range []string{"host", "port", "username", "password", "tls"} {
		if value, ok := email["smtp_"+key]; ok {
			setMapPath(email, value, "smtp", key)
			delete(email, "smtp_"+key)
		}
	}
}

func canonicalizeRuntimeFlatFromKeys(email map[string]interface{}) {
	if value, ok := email["from_name"]; ok {
		setMapPath(email, value, "from", "name")
		delete(email, "from_name")
	}
	if value, ok := email["from_email"]; ok {
		setMapPath(email, value, "from", "email")
		delete(email, "from_email")
	}
}

func canonicalizeRuntimeFlatEventKeys(email map[string]interface{}) {
	for _, key := range []string{"startup", "shutdown", "backup_complete", "backup_failed", "ssl_expiring", "ssl_renewed", "ssl_renewal_failed", "security_alert", "ip_blocked", "scheduler_error", "update_available", "update_installed", "update_failed", "update_staged"} {
		if value, ok := email["events_"+key]; ok {
			setMapPath(email, value, "events", key)
			delete(email, "events_"+key)
		}
	}
}
func canonicalSchedulerTasksToRuntime(root map[string]interface{}) {
	scheduler, _ := root["scheduler"].(map[string]interface{})
	if scheduler == nil {
		return
	}
	tasks, _ := scheduler["tasks"].(map[string]interface{})
	if tasks == nil {
		tasks = make(map[string]interface{})
		scheduler["tasks"] = tasks
	}
	for key, value := range scheduler {
		if key == "timezone" || key == "catch_up_window" || key == "tasks" {
			continue
		}
		if _, exists := tasks[key]; !exists {
			tasks[key] = value
		}
		delete(scheduler, key)
	}
}

func canonicalContactWebhooksToRuntime(root map[string]interface{}) {
	contact, _ := root["contact"].(map[string]interface{})
	for _, roleName := range []string{"admin", "security", "abuse", "dpo", "general"} {
		role, _ := contact[roleName].(map[string]interface{})
		if role == nil {
			continue
		}
		webhooks, _ := role["webhooks"].(map[string]interface{})
		if webhooks == nil {
			webhooks = make(map[string]interface{})
		}
		for key, value := range role {
			if !strings.HasPrefix(key, "webhooks_") {
				continue
			}
			name := strings.TrimPrefix(key, "webhooks_")
			if _, exists := webhooks[name]; !exists {
				webhooks[name] = value
			}
			delete(role, key)
		}
		if len(webhooks) > 0 {
			role["webhooks"] = webhooks
		}
	}
}

func nestedMapValue(root map[string]interface{}, path ...string) (interface{}, bool) {
	var value interface{} = root
	for _, part := range path {
		current, ok := value.(map[string]interface{})
		if !ok {
			return nil, false
		}
		value, ok = current[part]
		if !ok {
			return nil, false
		}
	}
	return value, true
}

func renameMapKey(settings map[string]interface{}, oldKey, newKey string) {
	value, exists := settings[oldKey]
	if !exists {
		return
	}
	if _, canonicalExists := settings[newKey]; !canonicalExists {
		settings[newKey] = value
	}
	delete(settings, oldKey)
}

func setMapPath(root map[string]interface{}, value interface{}, path ...string) {
	if len(path) == 0 {
		return
	}
	current := root
	for _, part := range path[:len(path)-1] {
		child, ok := current[part].(map[string]interface{})
		if !ok {
			child = make(map[string]interface{})
			current[part] = child
		}
		current = child
	}
	if _, exists := current[path[len(path)-1]]; !exists {
		current[path[len(path)-1]] = value
	}
}

func deleteMapPath(root map[string]interface{}, path ...string) {
	if len(path) == 0 {
		return
	}
	current := root
	for _, part := range path[:len(path)-1] {
		child, ok := current[part].(map[string]interface{})
		if !ok {
			return
		}
		current = child
	}
	delete(current, path[len(path)-1])
}

func runtimeCORSValue(value interface{}) map[string]interface{} {
	if settings, ok := value.(map[string]interface{}); ok {
		return settings
	}
	var origins []interface{}
	switch configured := value.(type) {
	case string:
		if configured == "" {
			origins = []interface{}{configured}
		} else {
			for _, origin := range strings.Split(configured, ",") {
				origins = append(origins, strings.TrimSpace(origin))
			}
		}
	case []interface{}:
		origins = configured
	default:
		return map[string]interface{}{"allowed_origins": []interface{}{"*"}}
	}
	return map[string]interface{}{"allowed_origins": origins}
}

func canonicalCORSValue(value interface{}) string {
	settings, ok := value.(map[string]interface{})
	if !ok {
		return fmt.Sprint(value)
	}
	origins, ok := settings["allowed_origins"].([]interface{})
	if !ok {
		if stringsValue, stringsOK := settings["allowed_origins"].([]string); stringsOK {
			origins = make([]interface{}, len(stringsValue))
			for index, origin := range stringsValue {
				origins[index] = origin
			}
		}
	}
	values := make([]string, 0, len(origins))
	for _, origin := range origins {
		values = append(values, fmt.Sprint(origin))
	}
	return strings.Join(values, ",")
}

func canonicalCORSNode(value *yaml.Node) *yaml.Node {
	var decoded interface{}
	if value != nil && value.Decode(&decoded) == nil {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: canonicalCORSValue(decoded)}
	}
	return value
}

func runtimeServerSection(section string) (string, bool) {
	if section == "logging" {
		return "logs", true
	}
	if section == "metric" {
		return "metrics", true
	}
	if section == "terminal" {
		return "output", true
	}
	if internal, ok := map[string]string{
		"db": "database", "log": "logs", "notify": "notifications", "page": "pages",
		"token": "tokens", "proxy": "trusted_proxies",
	}[section]; ok {
		return internal, true
	}
	typ := reflect.TypeOf(ServerSettings{})
	for index := 0; index < typ.NumField(); index++ {
		field := typ.Field(index)
		name := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if name == section && name != "" && name != "-" {
			return name, true
		}
	}
	return "", false
}

func splitRuntimeLimits(value interface{}) (map[string]interface{}, map[string]interface{}) {
	settings, _ := value.(map[string]interface{})
	limits := make(map[string]interface{})
	rateLimits := make(map[string]interface{})
	limitFields := configStructFields(reflect.TypeOf(LimitsConfig{}))
	rateFields := configStructFields(reflect.TypeOf(RateLimitConfig{}))
	for key, item := range settings {
		if _, ok := rateFields[key]; ok {
			rateLimits[key] = item
		} else if _, ok := limitFields[key]; ok {
			limits[key] = item
		} else {
			limits[key] = item
		}
	}
	return limits, rateLimits
}

func configStructFields(typ reflect.Type) map[string]struct{} {
	fields := make(map[string]struct{})
	for index := 0; index < typ.NumField(); index++ {
		name := strings.Split(typ.Field(index).Tag.Get("yaml"), ",")[0]
		if name != "" && name != "-" {
			fields[name] = struct{}{}
		}
	}
	return fields
}

func mergeSection(parent map[string]interface{}, key string, value interface{}) {
	if value == nil {
		return
	}
	existing, exists := parent[key]
	if !exists {
		parent[key] = value
		return
	}
	current, currentMap := existing.(map[string]interface{})
	incoming, incomingMap := value.(map[string]interface{})
	if currentMap && incomingMap {
		mergeMissingConfigMap(current, incoming)
	}
}
