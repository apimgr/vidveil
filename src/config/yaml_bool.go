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
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); {
			key, value := node.Content[i], node.Content[i+1]
			fieldType, ok := yamlFieldType(typ, key.Value)
			if !ok {
				i += 2
				continue
			}
			fieldPath := key.Value
			if path != "" {
				fieldPath = path + "." + key.Value
			}
			for fieldType.Kind() == reflect.Pointer {
				fieldType = fieldType.Elem()
			}
			if fieldType.Kind() == reflect.Bool && value.Kind == yaml.ScalarNode {
				parsed, err := ParseBool(value.Value, false)
				if value.Tag == "!!null" || (err != nil && strings.TrimSpace(value.Value) != "") {
					fmt.Fprintf(os.Stderr, "Warning: invalid boolean %s at line %d, using default\n", fieldPath, value.Line)
					node.Content = append(node.Content[:i], node.Content[i+2:]...)
					continue
				}
				if strings.TrimSpace(value.Value) == "" {
					node.Content = append(node.Content[:i], node.Content[i+2:]...)
					continue
				}
				value.Value = fmt.Sprintf("%t", parsed)
				value.Tag = "!!bool"
			}
			normalizeYAMLBoolFields(value, fieldType, fieldPath)
			i += 2
		}
	case yaml.SequenceNode:
		if typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
			for _, child := range node.Content {
				normalizeYAMLBoolFields(child, typ.Elem(), path)
			}
		}
	}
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
