// SPDX-License-Identifier: MIT
package config

import (
	"fmt"
	"os"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// UnmarshalConfigYAML parses configuration YAML using the shared flexible boolean rules.
func UnmarshalConfigYAML(data []byte, target any) error {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return err
	}
	if len(document.Content) == 0 {
		return fmt.Errorf("empty YAML document")
	}
	normalizeYAMLBoolFields(document.Content[0], reflect.TypeOf(target), "")
	encoded, err := yaml.Marshal(&document)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(encoded, target)
}

func normalizeYAMLBoolFields(node *yaml.Node, typ reflect.Type, path string) {
	normalizeYAMLBoolFieldsWithInvalid(node, typ, path, nil)
}

func normalizeYAMLBoolFieldsWithInvalid(node *yaml.Node, typ reflect.Type, path string, invalid func(string, int, string)) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch node.Kind {
	case yaml.MappingNode:
		normalizeYAMLBoolMapping(node, typ, path, invalid)
	case yaml.SequenceNode:
		if typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
			for _, child := range node.Content {
				normalizeYAMLBoolFieldsWithInvalid(child, typ.Elem(), path, invalid)
			}
		}
	}
}

func normalizeYAMLBoolMapping(node *yaml.Node, typ reflect.Type, path string, invalid func(string, int, string)) {
	for i := 0; i+1 < len(node.Content); {
		key, value := node.Content[i], node.Content[i+1]
		fieldType, ok := canonicalRuntimeFieldType(typ, key.Value, path)
		if !ok && typ == reflect.TypeOf(ServerConfig{}) {
			fieldType, ok = canonicalConfigSectionType(key.Value)
		}
		if !ok {
			i += 2
			continue
		}
		fieldPath := key.Value
		if path != "" {
			fieldPath = path + "." + key.Value
		}
		if fieldPath == "output.color" && strings.EqualFold(strings.TrimSpace(value.Value), "auto") {
			node.Content = append(node.Content[:i], node.Content[i+2:]...)
			continue
		}
		for fieldType.Kind() == reflect.Pointer {
			fieldType = fieldType.Elem()
		}
		if fieldType.Kind() == reflect.Bool && value.Kind == yaml.ScalarNode {
			if value.Tag == "!!null" || strings.TrimSpace(value.Value) == "" {
				node.Content = append(node.Content[:i], node.Content[i+2:]...)
				continue
			}
			parsed, err := ParseBool(value.Value, false)
			if err != nil {
				if invalid != nil {
					invalid(fieldPath, value.Line, value.Value)
				} else {
					fmt.Fprintf(os.Stderr, "Warning: invalid boolean %s at line %d, using default\n", fieldPath, value.Line)
				}
				node.Content = append(node.Content[:i], node.Content[i+2:]...)
				continue
			}
			value.Value = fmt.Sprintf("%t", parsed)
			value.Tag = "!!bool"
		}
		normalizeYAMLBoolFieldsWithInvalid(value, fieldType, fieldPath, invalid)
		i += 2
	}
}

func normalizeConfigLayerBooleans(node *yaml.Node, file string) {
	if node == nil {
		return
	}
	normalizeYAMLBoolFieldsWithInvalid(node, reflect.TypeOf(ServerConfig{}), "", func(key string, line int, value string) {
		if shouldWarnInvalidBool("yaml:"+file+":"+key, value) {
			fmt.Fprintf(os.Stderr, "Warning: %s:%d: %s: invalid boolean; ignoring this layer's value\n", file, line, key)
		}
	})
}

func yamlFieldType(typ reflect.Type, yamlName string) (reflect.Type, bool) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() == reflect.Map {
		return typ.Elem(), true
	}
	if typ.Kind() != reflect.Struct {
		return nil, false
	}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}
		name := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		if name == "-" {
			continue
		}
		if name == yamlName {
			return field.Type, true
		}
	}
	return nil, false
}
