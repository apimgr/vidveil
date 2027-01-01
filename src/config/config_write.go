// SPDX-License-Identifier: MIT
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

func saveConfigChanges(plain, stored *AppConfig, configPath string) error {
	plainRoot, plainSecrets, err := configSaveSnapshot(plain, "desired")
	if err != nil {
		return err
	}
	storedRoot, storedSecrets, err := configSaveSnapshot(stored, "stored")
	if err != nil {
		return err
	}
	changes, dropins, configExists, err := collectConfigSaveChanges(configPath, plainRoot, plainSecrets)
	if err != nil {
		return err
	}
	if !configExists {
		return createFirstRunConfiguration(configPath, changes, storedRoot, storedSecrets)
	}
	return updateExistingConfigSources(configPath, dropins, changes, storedRoot, storedSecrets)
}

func WriteResetConnectionConfig(configPath string, current *AppConfig) error {
	if current == nil || strings.TrimSpace(configPath) == "" {
		return fmt.Errorf("configuration and path are required for reset")
	}
	reset := DefaultAppConfig()
	reset.Server.Database = current.Server.Database
	reset.Server.SpecVersion = "0"
	root, secrets, err := configSaveSnapshot(reset, "reset")
	if err != nil {
		return err
	}
	if err := preserveResetEnvironmentReferences(configPath, current.Runtime, root, secrets); err != nil {
		return err
	}
	primary := map[string]interface{}{
		"server": map[string]interface{}{"spec_version": "0"},
	}
	if db := root["db"]; db != nil {
		primary["db"] = db
	}
	private := map[string]interface{}{}
	if dbSecrets, ok := secrets["db"]; ok {
		private["db"] = dbSecrets
	}
	secretData, err := marshalYAML(private)
	if err != nil {
		return fmt.Errorf("encode reset secrets: %w", err)
	}
	serverData, err := marshalYAML(primary)
	if err != nil {
		return fmt.Errorf("encode reset configuration: %w", err)
	}
	secretsPath := filepath.Join(filepath.Dir(configPath), "secrets.yml")
	secretsWritePath, err := configWritePath(secretsPath, configPath)
	if err != nil {
		return err
	}
	if err := atomicConfigWrite(secretsWritePath, secretData); err != nil {
		return fmt.Errorf("write reset secrets: %w", err)
	}
	serverWritePath, err := configWritePath(configPath, configPath)
	if err != nil {
		return err
	}
	if err := atomicConfigWrite(serverWritePath, append([]byte(serverConfigHeader+"\n"), serverData...)); err != nil {
		return fmt.Errorf("write reset configuration: %w", err)
	}
	return nil
}

func preserveResetEnvironmentReferences(configPath string, runtime RuntimeConfig, primary, secrets map[string]interface{}) error {
	merged, err := loadBaseConfigLayer(configPath, runtime)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read reset configuration references: %w", err)
	}
	if _, _, _, err := loadConfigDropinLayers(configPath, merged, runtime); err != nil {
		return fmt.Errorf("read reset configuration drop-ins: %w", err)
	}
	if err := mergeSecretsFile(merged, filepath.Join(filepath.Dir(configPath), "secrets.yml"), runtime); err != nil {
		return fmt.Errorf("read reset secrets references: %w", err)
	}
	data, err := marshalYAML(merged)
	if err != nil {
		return fmt.Errorf("encode raw reset configuration: %w", err)
	}
	raw, err := decodeConfigMap(data)
	if err != nil {
		return fmt.Errorf("decode raw reset configuration: %w", err)
	}
	databaseSettings, ok := raw["db"].(map[string]interface{})
	if !ok {
		return nil
	}
	var preserve func(map[string]interface{}, []string)
	preserve = func(values map[string]interface{}, prefix []string) {
		for key, value := range values {
			path := append(append([]string(nil), prefix...), key)
			switch nested := value.(type) {
			case map[string]interface{}:
				preserve(nested, path)
			case string:
				if !strings.Contains(nested, "${") || !strings.Contains(nested, "}") {
					continue
				}
				joined := strings.Join(append([]string{"db"}, path...), ".")
				if _, exists := mapPathValue(secrets, joined); exists || isSecretSetting(joined) {
					setPathValue(secrets, nested, append([]string{"db"}, path...)...)
					deletePathValue(primary, append([]string{"db"}, path...)...)
					continue
				}
				setPathValue(primary, nested, append([]string{"db"}, path...)...)
			}
		}
	}
	preserve(databaseSettings, nil)
	return nil
}

func configSaveSnapshot(appConfig *AppConfig, description string) (map[string]interface{}, map[string]interface{}, error) {
	data, err := marshalYAML(appConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("encode %s configuration: %w", description, err)
	}
	root, err := decodeConfigMap(data)
	if err != nil {
		return nil, nil, fmt.Errorf("decode %s configuration: %w", description, err)
	}
	return root, extractSecretSettings(root), nil
}

func collectConfigSaveChanges(configPath string, plainRoot, plainSecrets map[string]interface{}) (map[string]interface{}, []string, bool, error) {
	baseline := DefaultAppConfig()
	currentData, dropins, _, readErr := loadMergedConfigFiles(configPath, true)
	configExists := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return nil, nil, false, fmt.Errorf("load current configuration before saving: %w", readErr)
	}
	if configExists {
		if err := UnmarshalConfigYAML(currentData, baseline); err != nil {
			return nil, nil, false, fmt.Errorf("decode current configuration before saving: %w", err)
		}
		if err := decryptLoadedConfigCredentials(baseline, false); err != nil {
			return nil, nil, false, fmt.Errorf("decode existing encrypted settings before saving: %w", err)
		}
	}
	baselineData, err := marshalYAML(baseline)
	if err != nil {
		return nil, nil, false, fmt.Errorf("encode current configuration baseline: %w", err)
	}
	baselineRoot, err := decodeConfigMap(baselineData)
	if err != nil {
		return nil, nil, false, fmt.Errorf("decode current configuration baseline: %w", err)
	}
	baselineSecrets := extractSecretSettings(baselineRoot)
	changes := make(map[string]interface{})
	collectConfigChanges(plainRoot, baselineRoot, "", changes)
	collectConfigChanges(plainSecrets, baselineSecrets, "", changes)
	return changes, dropins, configExists, nil
}

func createFirstRunConfiguration(configPath string, changes map[string]interface{}, storedRoot, storedSecrets map[string]interface{}) error {
	root := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	keys := make([]string, 0, len(changes))
	for key := range changes {
		keys = append(keys, key)
	}
	orderConfigPaths(keys)
	for _, key := range keys {
		if isSecretSettingValue(key, storedSecrets) {
			continue
		}
		if err := setYAMLPath(root, strings.Split(key, "."), mapValueNode(storedRoot, storedSecrets, key)); err != nil {
			return fmt.Errorf("prepare first-run setting %s: %w", key, err)
		}
	}
	encoded, err := marshalYAML(root)
	if err != nil {
		return fmt.Errorf("encode first-run configuration: %w", err)
	}
	if err := atomicConfigCreate(configPath, append([]byte(serverConfigHeader+"\n"), encoded...)); err != nil {
		return fmt.Errorf("create server.yml: %w", err)
	}
	return writeSecretChanges(filepath.Dir(configPath), changes, storedRoot, storedSecrets, nil)
}

func updateExistingConfigSources(configPath string, dropins []string, changes map[string]interface{}, storedRoot, storedSecrets map[string]interface{}) error {
	_, sources, err := configSourceMap(configPath, dropins)
	if err != nil {
		return err
	}
	files, err := prepareChangedConfigNodes(configPath, changes, sources, storedRoot, storedSecrets)
	if err != nil {
		return err
	}
	return writeChangedConfigNodes(configPath, files)
}

func prepareChangedConfigNodes(configPath string, changes map[string]interface{}, sources map[string]string, storedRoot, storedSecrets map[string]interface{}) (map[string]*yaml.Node, error) {
	files := make(map[string]*yaml.Node)
	for key := range changes {
		file := sources[key]
		if file == "" {
			file = configPath
		}
		if isSecretSettingValue(key, storedSecrets) {
			file = filepath.Join(filepath.Dir(configPath), "secrets.yml")
		}
		node, exists := files[file]
		if !exists {
			loaded, err := readConfigNode(file)
			if err != nil {
				return nil, fmt.Errorf("read configuration source %s: %w", file, err)
			}
			node = loaded
			files[file] = node
		}
		value := mapValueNode(storedRoot, storedSecrets, key)
		if value == nil {
			if err := deleteYAMLPath(node, strings.Split(key, ".")); err != nil {
				return nil, fmt.Errorf("remove setting %s from %s: %w", key, file, err)
			}
		} else if err := setYAMLPath(node, strings.Split(key, "."), value); err != nil {
			return nil, fmt.Errorf("update setting %s in %s: %w", key, file, err)
		}
	}
	return files, nil
}

func writeChangedConfigNodes(configPath string, files map[string]*yaml.Node) error {
	for file, node := range files {
		writePath, err := configWritePath(file, configPath)
		if err != nil {
			return err
		}
		encoded, err := marshalYAML(node)
		if err != nil {
			return fmt.Errorf("encode %s: %w", file, err)
		}
		if err := atomicConfigWrite(writePath, encoded); err != nil {
			return fmt.Errorf("write setting source %s: %w", file, err)
		}
	}
	return nil
}

func setConfigValue(configPath, key string, value interface{}) error {
	_, dropins, _, err := loadMergedConfigFiles(configPath, true)
	if err != nil {
		return fmt.Errorf("load configuration before update: %w", err)
	}
	_, sources, err := configSourceMap(configPath, dropins)
	if err != nil {
		return err
	}
	file := sources[key]
	if file == "" {
		file = configPath
	}
	node, err := readConfigNode(file)
	if err != nil {
		return fmt.Errorf("read configuration source %s: %w", file, err)
	}
	encoded, err := marshalYAML(value)
	if err != nil {
		return fmt.Errorf("encode setting %s: %w", key, err)
	}
	var valueDocument yaml.Node
	if err := yaml.Unmarshal(encoded, &valueDocument); err != nil || len(valueDocument.Content) == 0 {
		return fmt.Errorf("decode setting %s", key)
	}
	if err := setYAMLPath(node, strings.Split(key, "."), valueDocument.Content[0]); err != nil {
		return fmt.Errorf("update setting %s in %s: %w", key, file, err)
	}
	writePath, err := configWritePath(file, configPath)
	if err != nil {
		return err
	}
	data, err := marshalYAML(node)
	if err != nil {
		return fmt.Errorf("encode configuration source %s: %w", file, err)
	}
	if err := atomicConfigWrite(writePath, data); err != nil {
		return fmt.Errorf("write setting source %s: %w", file, err)
	}
	return nil
}

type yamlCommentSet struct {
	keyHead   string
	keyLine   string
	keyFoot   string
	valueHead string
	valueLine string
	valueFoot string
}

func encodeConfigPreservingComments(original []byte, values map[string]interface{}) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(original, &document); err != nil {
		return nil, err
	}
	if len(document.Content) == 0 {
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	if document.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("configuration root must be a YAML mapping")
	}
	orphans := make(map[string][]yamlCommentSet)
	if err := syncYAMLMapping(document.Content[0], cloneConfigMap(values), orphans); err != nil {
		return nil, err
	}
	return marshalYAML(&document)
}

func cloneConfigMap(values map[string]interface{}) map[string]interface{} {
	cloned := make(map[string]interface{}, len(values))
	for key, value := range values {
		cloned[key] = cloneConfigValue(value)
	}
	return cloned
}

func cloneConfigValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		return cloneConfigMap(typed)
	case []interface{}:
		cloned := make([]interface{}, len(typed))
		for index, item := range typed {
			cloned[index] = cloneConfigValue(item)
		}
		return cloned
	default:
		return value
	}
}

func syncYAMLMapping(node *yaml.Node, values map[string]interface{}, orphans map[string][]yamlCommentSet) error {
	if node == nil || node.Kind != yaml.MappingNode {
		return fmt.Errorf("expected YAML mapping")
	}
	if err := syncExistingYAMLMapping(node, values, orphans); err != nil {
		return err
	}
	return appendNewYAMLMapping(node, values, orphans)
}

func syncExistingYAMLMapping(node *yaml.Node, values map[string]interface{}, orphans map[string][]yamlCommentSet) error {
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		value, exists := values[keyNode.Value]
		if !exists {
			signature := yamlValueSignature(valueNode)
			if signature != "" {
				orphans[signature] = append(orphans[signature], yamlCommentSet{
					keyHead: keyNode.HeadComment, keyLine: keyNode.LineComment, keyFoot: keyNode.FootComment,
					valueHead: valueNode.HeadComment, valueLine: valueNode.LineComment, valueFoot: valueNode.FootComment,
				})
			}
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			continue
		}
		delete(values, keyNode.Value)
		if nested, ok := value.(map[string]interface{}); ok {
			if valueNode.Kind != yaml.MappingNode {
				replacement, err := yamlNodeForValue(nested)
				if err != nil {
					return err
				}
				copyYAMLComments(replacement, valueNode)
				*valueNode = *replacement
			}
			if err := syncYAMLMapping(valueNode, nested, orphans); err != nil {
				return err
			}
		} else {
			replacement, err := yamlNodeForValue(value)
			if err != nil {
				return err
			}
			copyYAMLComments(replacement, valueNode)
			*valueNode = *replacement
		}
		index += 2
	}
	return nil
}

func appendNewYAMLMapping(node *yaml.Node, values map[string]interface{}, orphans map[string][]yamlCommentSet) error {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value, err := yamlNodeForValue(values[key])
		if err != nil {
			return err
		}
		keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
		if signature := yamlValueSignature(value); signature != "" && len(orphans[signature]) > 0 {
			comments := orphans[signature][0]
			orphans[signature] = orphans[signature][1:]
			keyNode.HeadComment, keyNode.LineComment, keyNode.FootComment = comments.keyHead, comments.keyLine, comments.keyFoot
			value.HeadComment, value.LineComment, value.FootComment = comments.valueHead, comments.valueLine, comments.valueFoot
		}
		node.Content = append(node.Content, keyNode, value)
	}
	return nil
}

func yamlNodeForValue(value interface{}) (*yaml.Node, error) {
	data, err := marshalYAML(value)
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) == 0 {
		return nil, fmt.Errorf("cannot encode an empty YAML value")
	}
	return document.Content[0], nil
}

func yamlValueSignature(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	var value interface{}
	if err := node.Decode(&value); err != nil {
		return ""
	}
	encoded, err := marshalYAML(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func copyYAMLComments(destination, source *yaml.Node) {
	destination.HeadComment = source.HeadComment
	destination.LineComment = source.LineComment
	destination.FootComment = source.FootComment
}

func collectConfigChanges(desired, baseline map[string]interface{}, prefix string, changes map[string]interface{}) {
	keys := make(map[string]struct{}, len(desired)+len(baseline))
	for key := range desired {
		keys[key] = struct{}{}
	}
	for key := range baseline {
		keys[key] = struct{}{}
	}
	for key := range keys {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		desiredValue, desiredExists := desired[key]
		baselineValue, baselineExists := baseline[key]
		desiredMap, desiredIsMap := desiredValue.(map[string]interface{})
		baselineMap, baselineIsMap := baselineValue.(map[string]interface{})
		if desiredIsMap || baselineIsMap {
			if !desiredIsMap {
				desiredMap = make(map[string]interface{})
			}
			if !baselineIsMap {
				baselineMap = make(map[string]interface{})
			}
			collectConfigChanges(desiredMap, baselineMap, path, changes)
			continue
		}
		if !desiredExists || !baselineExists || !equalConfigValue(desiredValue, baselineValue) {
			changes[path] = desiredValue
		}
	}
}

func orderConfigPaths(paths []string) {
	data, err := marshalYAML(DefaultAppConfig())
	if err != nil {
		sort.Strings(paths)
		return
	}
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil || len(document.Content) == 0 {
		sort.Strings(paths)
		return
	}
	order := make(map[string]int)
	var visit func(*yaml.Node, string)
	visit = func(node *yaml.Node, prefix string) {
		if node == nil || node.Kind != yaml.MappingNode {
			if prefix != "" {
				order[prefix] = len(order)
			}
			return
		}
		for index := 0; index+1 < len(node.Content); index += 2 {
			key := node.Content[index].Value
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			visit(node.Content[index+1], path)
		}
	}
	visit(document.Content[0], "")
	sort.SliceStable(paths, func(left, right int) bool {
		leftOrder, leftFound := order[paths[left]]
		rightOrder, rightFound := order[paths[right]]
		if leftFound != rightFound {
			return leftFound
		}
		if leftFound {
			return leftOrder < rightOrder
		}
		return paths[left] < paths[right]
	})
}

func equalConfigValue(left, right interface{}) bool {
	leftBytes, leftErr := marshalYAML(left)
	rightBytes, rightErr := marshalYAML(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftBytes, rightBytes)
}

func configSourceMap(configPath string, dropins []string) ([]string, map[string]string, error) {
	files := append([]string{configPath}, dropins...)
	secretsPath := filepath.Join(filepath.Dir(configPath), "secrets.yml")
	if _, err := os.Lstat(secretsPath); err == nil {
		files = append(files, secretsPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("inspect secrets.yml: %w", err)
	}
	sources := make(map[string]string)
	for _, file := range files {
		node, err := readConfigNode(file)
		if err != nil {
			return nil, nil, fmt.Errorf("read configuration source %s: %w", file, err)
		}
		if len(node.Content) == 0 {
			continue
		}
		mergeConfigSources(node.Content[0], "", file, sources)
	}
	return files, sources, nil
}

type configSourceLocation struct {
	File string
	Line int
}

func loadConfigSourceLocations(configPath string, dropins []string, includeSecrets bool) (map[string]configSourceLocation, error) {
	files := append([]string{configPath}, dropins...)
	if includeSecrets {
		secretsPath := filepath.Join(filepath.Dir(configPath), "secrets.yml")
		if _, err := os.Lstat(secretsPath); err == nil {
			files = append(files, secretsPath)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect secrets.yml: %w", err)
		}
	}
	sources := make(map[string]configSourceLocation)
	for _, file := range files {
		node, err := readConfigNode(file)
		if err != nil {
			return nil, fmt.Errorf("read configuration source %s: %w", file, err)
		}
		if len(node.Content) == 0 {
			continue
		}
		canonicalizeConfigNode(node.Content[0])
		mergeConfigSourceLocations(node.Content[0], "", file, sources)
	}
	return sources, nil
}

func mergeConfigSourceLocations(node *yaml.Node, prefix, file string, sources map[string]configSourceLocation) {
	if node == nil || node.Tag == "!!null" {
		return
	}
	if node.Kind == yaml.ScalarNode && strings.TrimSpace(node.Value) == "" ||
		node.Kind == yaml.SequenceNode && len(node.Content) == 0 ||
		node.Kind == yaml.MappingNode && len(node.Content) == 0 {
		return
	}
	if node.Kind == yaml.SequenceNode {
		deleteConfigSourceLocationChildren(prefix, sources)
		for index, item := range node.Content {
			mergeConfigSourceLocations(item, fmt.Sprintf("%s[%d]", prefix, index), file, sources)
		}
		return
	}
	if node.Kind != yaml.MappingNode {
		if prefix != "" {
			deleteConfigSourceLocationChildren(prefix, sources)
			sources[prefix] = configSourceLocation{File: file, Line: node.Line}
		}
		return
	}
	delete(sources, prefix)
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		key := keyNode.Value
		if prefix != "" {
			key = prefix + "." + key
		}
		if valueNode.Kind != yaml.MappingNode && valueNode.Kind != yaml.SequenceNode {
			mergeConfigSourceLocations(valueNode, key, file, sources)
			if location, exists := sources[key]; exists {
				location.Line = keyNode.Line
				sources[key] = location
			}
			continue
		}
		mergeConfigSourceLocations(valueNode, key, file, sources)
		if valueNode.Kind == yaml.SequenceNode && len(valueNode.Content) > 0 {
			sources[key] = configSourceLocation{File: file, Line: keyNode.Line}
		}
	}
}

func deleteConfigSourceLocationChildren(prefix string, sources map[string]configSourceLocation) {
	for key := range sources {
		if strings.HasPrefix(key, prefix+".") {
			delete(sources, key)
		}
	}
}

func mergeConfigSources(node *yaml.Node, prefix, file string, sources map[string]string) {
	if node == nil {
		return
	}
	if node.Tag == "!!null" || node.Kind == yaml.ScalarNode && strings.TrimSpace(node.Value) == "" {
		return
	}
	if node.Kind == yaml.SequenceNode && len(node.Content) == 0 || node.Kind == yaml.MappingNode && len(node.Content) == 0 {
		return
	}
	if node.Kind != yaml.MappingNode {
		if prefix != "" {
			for key := range sources {
				if strings.HasPrefix(key, prefix+".") {
					return
				}
			}
			deleteConfigSourceChildren(prefix, sources)
			sources[prefix] = file
		}
		return
	}
	delete(sources, prefix)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		mergeConfigSources(node.Content[i+1], path, file, sources)
	}
}

func deleteConfigSourceChildren(prefix string, sources map[string]string) {
	for key := range sources {
		if strings.HasPrefix(key, prefix+".") {
			delete(sources, key)
		}
	}
}

func readConfigNode(path string) (*yaml.Node, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}, nil
	}
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("configuration root must be a YAML mapping")
	}
	return &document, nil
}

func mapValueNode(primary, secrets map[string]interface{}, path string) *yaml.Node {
	value, ok := mapPathValue(primary, path)
	if !ok {
		value, ok = mapPathValue(secrets, path)
	}
	if !ok {
		return nil
	}
	encoded, err := marshalYAML(value)
	if err != nil {
		return nil
	}
	var document yaml.Node
	if yaml.Unmarshal(encoded, &document) != nil || len(document.Content) == 0 {
		return nil
	}
	return document.Content[0]
}

func mapPathValue(root map[string]interface{}, path string) (interface{}, bool) {
	var current interface{} = root
	for _, part := range strings.Split(path, ".") {
		mapping, ok := current.(map[string]interface{})
		if !ok {
			return nil, false
		}
		current, ok = mapping[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func setYAMLPath(document *yaml.Node, parts []string, value *yaml.Node) error {
	if document == nil || len(document.Content) == 0 || len(parts) == 0 || value == nil {
		return fmt.Errorf("invalid setting path")
	}
	parent := document.Content[0]
	for _, part := range parts[:len(parts)-1] {
		child := yamlMapValue(parent, part)
		if child == nil {
			child = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: part}, child)
		} else if child.Kind != yaml.MappingNode {
			return fmt.Errorf("%s is not a mapping", part)
		}
		parent = child
	}
	key := parts[len(parts)-1]
	if existing := yamlMapValue(parent, key); existing != nil {
		value.HeadComment = existing.HeadComment
		value.LineComment = existing.LineComment
		value.FootComment = existing.FootComment
		*existing = *value
		return nil
	}
	parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
	return nil
}

func deleteYAMLPath(document *yaml.Node, parts []string) error {
	if document == nil || len(document.Content) == 0 || len(parts) == 0 {
		return nil
	}
	parent := document.Content[0]
	for _, part := range parts[:len(parts)-1] {
		parent = yamlMapValue(parent, part)
		if parent == nil || parent.Kind != yaml.MappingNode {
			return nil
		}
	}
	key := parts[len(parts)-1]
	for i := 0; i+1 < len(parent.Content); i += 2 {
		if parent.Content[i].Value == key {
			parent.Content = append(parent.Content[:i], parent.Content[i+2:]...)
			return nil
		}
	}
	return nil
}

func configWritePath(path, configPath string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect configuration source %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 && filepath.Dir(path) != filepath.Dir(configPath) {
		return "", fmt.Errorf("configuration source %s is a symlink and cannot be changed", path)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", fmt.Errorf("resolve configuration source %s: %w", path, err)
		}
		return target, nil
	}
	return path, nil
}

func isSecretSetting(path string) bool {
	value := map[string]interface{}{}
	parts := strings.Split(path, ".")
	for i := len(parts) - 1; i >= 0; i-- {
		value = map[string]interface{}{parts[i]: value}
	}
	return len(extractSecretSettings(value)) > 0
}

func isSecretSettingValue(path string, secrets map[string]interface{}) bool {
	if isSecretSetting(path) {
		return true
	}
	_, exists := mapPathValue(secrets, path)
	return exists
}

func writeSecretChanges(configDir string, changes map[string]interface{}, primary, secrets map[string]interface{}, openFiles map[string]*yaml.Node) error {
	secretChanges := false
	for key := range changes {
		if isSecretSettingValue(key, secrets) {
			secretChanges = true
			break
		}
	}
	if !secretChanges {
		return nil
	}
	path := filepath.Join(configDir, "secrets.yml")
	node, loaded := openFiles[path]
	if !loaded {
		var err error
		node, err = readConfigNode(path)
		if err != nil {
			return fmt.Errorf("read secrets.yml: %w", err)
		}
		if !hasConfiguredSecret(secrets) {
			return nil
		}
	}
	for key := range changes {
		if !isSecretSettingValue(key, secrets) {
			continue
		}
		value := mapValueNode(primary, secrets, key)
		if value == nil {
			if err := deleteYAMLPath(node, strings.Split(key, ".")); err != nil {
				return err
			}
		} else if err := setYAMLPath(node, strings.Split(key, "."), value); err != nil {
			return err
		}
	}
	writePath, err := configWritePath(path, filepath.Join(configDir, "server.yml"))
	if err != nil {
		return err
	}
	encoded, err := marshalYAML(node)
	if err != nil {
		return fmt.Errorf("encode secrets.yml: %w", err)
	}
	if err := atomicConfigWrite(writePath, encoded); err != nil {
		return fmt.Errorf("write setting source secrets.yml: %w", err)
	}
	return nil
}
