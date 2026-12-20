// SPDX-License-Identifier: MIT
package config

import (
	"bytes"
	"fmt"
	"os"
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
	"database":        "db",
	"logs":            "log",
	"logging":         "log",
	"notifications":   "notify",
	"pages":           "page",
	"rate_limit":      "limit",
	"limits":          "limit",
	"schedule":        "scheduler",
	"tokens":          "token",
	"users":           "user",
	"orgs":            "org",
	"trusted_proxies": "proxy",
}

type canonicalLokiTokenConfig struct {
	Push string `yaml:"push"`
	Pull string `yaml:"pull"`
}

type canonicalLokiMetricsConfig struct {
	URL           string                   `yaml:"url"`
	Token         canonicalLokiTokenConfig `yaml:"token"`
	Enabled       bool                     `yaml:"enabled"`
	Debug         bool                     `yaml:"debug"`
	Tenant        string                   `yaml:"tenant"`
	Username      string                   `yaml:"username"`
	Password      string                   `yaml:"password"`
	Environment   string                   `yaml:"environment"`
	Labels        map[string]string        `yaml:"labels"`
	BatchSize     int                      `yaml:"batch_size"`
	FlushInterval string                   `yaml:"flush_interval"`
	QueueCapacity int                      `yaml:"queue_capacity"`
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
	canonicalizeConfigNode(document.Content[0])
	// config.dir is accepted when present, but cannot be written by the server:
	// the config file location must come from startup flags or environment.
	removeYAMLKey(yamlMapValue(document.Content[0], "config"), "dir")
	if configNode := yamlMapValue(document.Content[0], "config"); configNode != nil && len(configNode.Content) == 0 {
		removeYAMLKey(document.Content[0], "config")
	}
	return document.Content[0], nil
}

var canonicalSectionOrder = []string{
	"server", "config", "data", "cache", "db", "log", "metrics", "ssl", "limit", "compression",
	"web", "security", "import", "restore", "proxy", "url_detection", "token", "notify", "contact",
	"scheduler", "maintenance", "backup", "cli", "update", "tor", "i2p", "geoip", "privacy",
	"compliance", "tracking", "third_party", "branding", "seo", "page", "i18n", "debug",
	"output", "search", "engines",
}

func canonicalizeConfigNode(root *yaml.Node) {
	if root == nil || root.Kind != yaml.MappingNode {
		return
	}
	server := yamlMapValue(root, "server")
	if server != nil && server.Kind == yaml.MappingNode {
		identity := make([]*yaml.Node, 0, len(server.Content))
		for index := 0; index+1 < len(server.Content); index += 2 {
			keyNode, valueNode := server.Content[index], server.Content[index+1]
			key := keyNode.Value
			if key == "pidfile" {
				keyNode.Value = "pid"
				key = "pid"
			}
			if _, keep := map[string]struct{}{
				"fqdn": {}, "port": {}, "address": {}, "host": {}, "mode": {}, "baseurl": {},
				"api_version": {}, "daemonize": {}, "pid": {}, "token": {},
			}[key]; keep {
				identity = append(identity, keyNode, valueNode)
				continue
			}
			section := key
			if canonical, ok := canonicalRuntimeSections[key]; ok {
				section = canonical
			}
			switch key {
			case "cors":
				mergeYAMLSection(root, "web", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{keyNode, canonicalCORSNode(valueNode)}})
			case "csrf":
				mergeYAMLSection(root, "web", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{keyNode, valueNode}})
			default:
				mergeYAMLSection(root, section, valueNode)
			}
		}
		server.Content = identity
		if len(identity) == 0 {
			for index := 0; index+1 < len(root.Content); index += 2 {
				if root.Content[index].Value == "server" {
					root.Content = append(root.Content[:index], root.Content[index+2:]...)
					break
				}
			}
		}
	}
	canonicalizeCanonicalYAMLKeys(root)
	reorderYAMLMapping(root)
}

// discardUnknownConfigKeys warns about and removes keys absent from the current
// configuration structs while the source file and YAML line are still known.
func discardUnknownConfigKeys(root *yaml.Node, file string) {
	if root == nil || root.Kind != yaml.MappingNode {
		return
	}
	discardUnknownServerSectionKeys(root, file)
	canonicalizeConfigNode(root)
	for index := 0; index+1 < len(root.Content); {
		keyNode, valueNode := root.Content[index], root.Content[index+1]
		fieldType, known := canonicalConfigSectionType(keyNode.Value)
		if keyNode.Value == "config" {
			fieldType, known = reflect.TypeOf(struct {
				Dir string `yaml:"dir"`
			}{}), true
		}
		if !known {
			warnUnknownConfigKey(file, keyNode.Value, keyNode.Line)
			root.Content = append(root.Content[:index], root.Content[index+2:]...)
			continue
		}
		if keyNode.Value == "web" && yamlMapValue(valueNode, "cors") != nil {
			// CORS is canonically represented as a scalar policy under web.cors.
			removeUnknownConfigKeys(valueNode, fieldType, file, keyNode.Value)
			index += 2
			continue
		}
		removeUnknownConfigKeys(valueNode, fieldType, file, keyNode.Value)
		index += 2
	}
}

func discardUnknownServerSectionKeys(root *yaml.Node, file string) {
	server := yamlMapValue(root, "server")
	if server == nil || server.Kind != yaml.MappingNode {
		return
	}
	serverType := reflect.TypeOf(ServerSettings{})
	for index := 0; index+1 < len(server.Content); {
		keyNode := server.Content[index]
		_, known := canonicalRuntimeFieldType(serverType, keyNode.Value, "server")
		if !known {
			section := keyNode.Value
			if canonical, ok := canonicalRuntimeSections[section]; ok {
				section = canonical
			}
			_, known = canonicalConfigSectionType(section)
		}
		if known {
			index += 2
			continue
		}
		warnUnknownConfigKey(file, "server."+keyNode.Value, keyNode.Line)
		server.Content = append(server.Content[:index], server.Content[index+2:]...)
	}
}

func canonicalConfigSectionType(section string) (reflect.Type, bool) {
	if section == "config" {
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

func removeUnknownConfigKeys(node *yaml.Node, typ reflect.Type, file, path string) {
	if node == nil {
		return
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == reflect.TypeOf(LocalizedContentBody{}) {
		return
	}
	switch node.Kind {
	case yaml.MappingNode:
		removeUnknownConfigMappingKeys(node, typ, file, path)
	case yaml.SequenceNode:
		if typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
			for index, child := range node.Content {
				removeUnknownConfigKeys(child, typ.Elem(), file, fmt.Sprintf("%s[%d]", path, index))
			}
		}
	}
}

func removeUnknownConfigMappingKeys(node *yaml.Node, typ reflect.Type, file, path string) {
	if typ.Kind() == reflect.Map {
		for index := 1; index < len(node.Content); index += 2 {
			removeUnknownConfigKeys(node.Content[index], typ.Elem(), file, path+"."+node.Content[index-1].Value)
		}
		return
	}
	if typ.Kind() != reflect.Struct {
		return
	}
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		if typ == reflect.TypeOf(WebConfig{}) && keyNode.Value == "cors" && valueNode.Kind == yaml.ScalarNode {
			index += 2
			continue
		}
		fieldType, known := canonicalRuntimeFieldType(typ, keyNode.Value, path)
		if !known && path == "limit" {
			fieldType, known = yamlFieldType(reflect.TypeOf(RateLimitConfig{}), keyNode.Value)
		}
		fieldPath := keyNode.Value
		if path != "" {
			fieldPath = path + "." + keyNode.Value
		}
		if !known {
			warnUnknownConfigKey(file, fieldPath, keyNode.Line)
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			continue
		}
		removeUnknownConfigKeys(valueNode, fieldType, file, fieldPath)
		index += 2
	}
}

func canonicalRuntimeFieldName(typ reflect.Type, key, path string) string {
	if typ == reflect.TypeOf(ServerSettings{}) && path == "server" && key == "pid" {
		return "pidfile"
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

func canonicalRuntimeFieldType(typ reflect.Type, key, path string) (reflect.Type, bool) {
	if typ == reflect.TypeOf(ScheduleConfig{}) && path == "scheduler" && key != "timezone" && key != "catch_up_window" && key != "tasks" {
		return reflect.TypeOf(ScheduleTaskConfig{}), true
	}
	if typ == reflect.TypeOf(ContactRoleConfig{}) && strings.HasPrefix(key, "webhooks_") && len(key) > len("webhooks_") {
		return reflect.TypeOf(""), true
	}
	if typ == reflect.TypeOf(LogsConfig{}) && key == "syslog" {
		return reflect.TypeOf(canonicalSyslogConfig{}), true
	}
	if typ == reflect.TypeOf(canonicalSyslogConfig{}) {
		if strings.HasPrefix(key, "tls_") {
			return yamlFieldType(reflect.TypeOf(RemoteSyslogTLS{}), strings.TrimPrefix(key, "tls_"))
		}
		return yamlFieldType(typ, key)
	}
	if typ == reflect.TypeOf(EmailNotificationsConfig{}) {
		for prefix, targetType := range map[string]reflect.Type{
			"smtp_":   reflect.TypeOf(SMTPConfig{}),
			"from_":   reflect.TypeOf(EmailFromConfig{}),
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
	fieldName := canonicalRuntimeFieldName(typ, key, path)
	if fieldName == key {
		return yamlFieldType(typ, fieldName)
	}
	return yamlFieldType(typ, fieldName)
}

func warnUnknownConfigKey(file, key string, line int) {
	fmt.Fprintf(os.Stderr, "Warning: %s:%d: %s: unknown configuration key; ignoring this value\n", file, line, key)
}

func canonicalizeCanonicalYAMLKeys(root *yaml.Node) {
	flattenContactWebhooks(root)
	flattenPrivacyConsent(root)
	logNode := yamlMapValue(root, "log")
	canonicalizeLogYAMLKeys(root, logNode)
	canonicalizeMetricsYAMLKeys(root)
	canonicalizeProxyYAMLKeys(root)
	canonicalizeBackupYAMLKeys(root)
	canonicalizeNotifyNode(root)
}

func canonicalizeLogYAMLKeys(root, logNode *yaml.Node) {
	if logNode != nil {
		for _, key := range []string{"custom", "rotate", "keep"} {
			if value := removeYAMLKey(logNode, key); value != nil {
				setYAMLNodePath(root, []string{"log", "defaults", key}, value)
			}
		}
	}
	for _, kind := range []string{"access", "server", "error", "audit", "security", "auth", "app", "debug"} {
		settings := yamlMapValue(logNode, kind)
		renameYAMLKey(settings, "filename", "file")
		renameYAMLKey(settings, "format", "type")
	}
	if remote := yamlMapValue(logNode, "remote"); remote != nil {
		if loki := yamlMapValue(remote, "loki"); loki != nil {
			renameYAMLKey(loki, "push_url", "url")
			renameYAMLKey(loki, "tenant_id", "tenant")
			if auth := yamlMapValue(loki, "auth"); auth != nil {
				for _, key := range []string{"bearer_token", "username", "password"} {
					if value := removeYAMLKey(auth, key); value != nil {
						target := key
						if key == "bearer_token" {
							target = "token.push"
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
		if syslog := yamlMapValue(remote, "syslog"); syslog != nil {
			mergeYAMLSection(logNode, "syslog", syslog)
			removeYAMLKey(remote, "syslog")
		}
		if len(remote.Content) == 0 {
			removeYAMLKey(logNode, "remote")
		}
	}
}

func canonicalizeMetricsYAMLKeys(root *yaml.Node) {
	if metrics := yamlMapValue(root, "metrics"); metrics != nil {
		if value := removeYAMLKey(metrics, "allow_unauthenticated"); value != nil {
			setYAMLNodePath(root, []string{"metrics", "auth", "allow_unauthenticated"}, value)
		}
	}
	metrics := yamlMapValue(root, "metrics")
	if auth := yamlMapValue(metrics, "auth"); auth != nil {
		if tokens := yamlMapValue(auth, "tokens"); tokens != nil {
			for _, item := range []struct{ service, target string }{{"prometheus", "metrics.prometheus.token"}, {"grafana", "metrics.grafana.token"}, {"loki", "metrics.loki.token.pull"}} {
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
	email := yamlMapValue(yamlMapValue(root, "notify"), "email")
	if email == nil {
		return
	}
	if smtp := yamlMapValue(email, "smtp"); smtp != nil {
		for _, key := range []string{"host", "port", "username", "password", "tls"} {
			if value := removeYAMLKey(smtp, key); value != nil {
				setYAMLNodePath(root, []string{"notify", "email", "smtp_" + key}, value)
			}
		}
		if len(smtp.Content) == 0 {
			removeYAMLKey(email, "smtp")
		}
	}
	if from := yamlMapValue(email, "from"); from != nil {
		for _, key := range []string{"name", "email"} {
			if value := removeYAMLKey(from, key); value != nil {
				name := "from_" + key
				setYAMLNodePath(root, []string{"notify", "email", name}, value)
			}
		}
		if len(from.Content) == 0 {
			removeYAMLKey(email, "from")
		}
	}
	if events := yamlMapValue(email, "events"); events != nil {
		for index := 0; index+1 < len(events.Content); {
			key, value := events.Content[index], events.Content[index+1]
			removeYAMLKey(events, key.Value)
			setYAMLNodePath(root, []string{"notify", "email", "events_" + key.Value}, value)
		}
		removeYAMLKey(email, "events")
	}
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
	migrateLegacyKeys(root, make(map[string]string))
	canonicalizeServerSections(root)
	canonicalKeysToRuntime(root)
	server, _ := root["server"].(map[string]interface{})
	if server == nil {
		server = make(map[string]interface{})
		root["server"] = server
	}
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

func canonicalKeysToRuntime(root map[string]interface{}) {
	canonicalContactWebhooksToRuntime(root)
	canonicalSchedulerTasksToRuntime(root)
	canonicalServerKeysToRuntime(root)
	canonicalProxyKeysToRuntime(root)
	canonicalMetricsKeysToRuntime(root)
	canonicalLoggingKeysToRuntime(root)
	canonicalBackupKeysToRuntime(root)
	canonicalEmailKeysToRuntime(root)
}

func canonicalServerKeysToRuntime(root map[string]interface{}) {
	server, _ := root["server"].(map[string]interface{})
	if server != nil {
		renameMapKey(server, "pid", "pidfile")
	}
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
	for _, service := range []string{"prometheus", "grafana", "loki"} {
		path := []string{"metrics", service, "token"}
		if service == "loki" {
			path = []string{"metrics", "loki", "token", "pull"}
		}
		if value, ok := nestedMapValue(root, path...); ok {
			setMapPath(metrics, value, "auth", "tokens", service)
			deleteMapPath(root, path...)
		}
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
		if value, ok := nestedMapValue(loki, "token", "push"); ok {
			auth["bearer_token"] = value
		}
		for _, key := range []string{"username", "password"} {
			if value, ok := loki[key]; ok {
				auth[key] = value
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
	if email != nil {
		for _, key := range []string{"host", "port", "username", "password", "tls"} {
			if value, ok := email["smtp_"+key]; ok {
				setMapPath(email, value, "smtp", key)
				delete(email, "smtp_"+key)
			}
		}
		if value, ok := email["from_name"]; ok {
			setMapPath(email, value, "from", "name")
			delete(email, "from_name")
		}
		if value, ok := email["from_email"]; ok {
			setMapPath(email, value, "from", "email")
			delete(email, "from_email")
		}
		for _, key := range []string{"startup", "shutdown", "backup_complete", "backup_failed", "ssl_expiring", "ssl_renewed", "ssl_renewal_failed", "security_alert", "ip_blocked", "scheduler_error", "update_available", "update_installed", "update_failed", "update_staged"} {
			if value, ok := email["events_"+key]; ok {
				setMapPath(email, value, "events", key)
				delete(email, "events_"+key)
			}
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

func canonicalizeServerSections(root map[string]interface{}) {
	canonicalizeServerSectionsChanged(root)
}

func canonicalizeServerSectionsChanged(root map[string]interface{}) bool {
	server, ok := root["server"].(map[string]interface{})
	if !ok {
		return false
	}
	changed := false
	identity := map[string]struct{}{
		"fqdn": {}, "port": {}, "address": {}, "host": {}, "mode": {},
		"baseurl": {}, "api_version": {}, "daemonize": {}, "pidfile": {}, "pid": {}, "token": {}, "debug": {},
	}
	for key, value := range server {
		if _, isIdentity := identity[key]; isIdentity {
			if key == "pidfile" {
				if _, canonicalExists := server["pid"]; !canonicalExists {
					server["pid"] = value
				}
				delete(server, key)
				changed = true
			}
			continue
		}
		section := key
		if canonical, ok := canonicalRuntimeSections[key]; ok {
			section = canonical
		}
		switch key {
		case "cors":
			mergeSection(root, "web", map[string]interface{}{key: canonicalCORSValue(value)})
		case "csrf":
			mergeSection(root, "web", flattenLegacyConfigTail("web", map[string]interface{}{key: value}))
		case "rate_limit", "limits":
			mergeSection(root, "limit", flattenLegacyConfigTail("limit", value))
		default:
			mergeSection(root, section, flattenLegacyConfigTail(section, value))
		}
		delete(server, key)
		changed = true
	}
	if len(server) == 0 {
		delete(root, "server")
		changed = true
	}
	return changed
}

func flattenLegacyConfigTail(section string, value interface{}) interface{} {
	mapping, ok := value.(map[string]interface{})
	if !ok {
		return value
	}
	flattened := make(map[string]interface{})
	var walk func(map[string]interface{}, []string)
	walk = func(current map[string]interface{}, path []string) {
		for key, child := range current {
			next := append(append([]string(nil), path...), key)
			if childMap, isMap := child.(map[string]interface{}); isMap {
				walk(childMap, next)
				continue
			}
			if len(next) > 4 && !isBrandingLanguageMapPath(next) {
				next = append(append([]string(nil), next[:3]...), strings.Join(next[3:], "_"))
			}
			setPathValue(flattened, child, next[1:]...)
		}
	}
	walk(mapping, []string{section})
	return flattened
}

func isBrandingLanguageMapPath(path []string) bool {
	if len(path) == 3 && path[0] == "branding" && (path[1] == "tagline" || path[1] == "description") {
		return true
	}
	return len(path) == 5 && path[0] == "branding" && path[1] == "content" && path[3] == "body"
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
