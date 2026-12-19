// SPDX-License-Identifier: MIT
package httputil

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
)

var ErrSecretTextWhitespace = errors.New("secret text input must not have leading or trailing whitespace")

// FormTextValue returns a trimmed ordinary text form value. Password controls
// must use SecretFormTextValue so boundary whitespace is rejected.
func FormTextValue(request *http.Request, field string) string {
	return NormalizeTextValue(request.FormValue(field))
}

// PostFormTextValue returns a trimmed text value from the request body form.
func PostFormTextValue(request *http.Request, field string) string {
	return NormalizeTextValue(request.PostFormValue(field))
}

// SecretFormTextValue rejects boundary whitespace on a password-control value.
func SecretFormTextValue(request *http.Request, field string) (string, error) {
	value := request.FormValue(field)
	if err := ValidateSecretTextValue(value, field); err != nil {
		return "", err
	}
	return value, nil
}

// NormalizeTextValue trims boundary whitespace from ordinary text input.
func NormalizeTextValue(value string) string {
	return strings.TrimSpace(value)
}

// ValidateSecretTextValue rejects leading or trailing whitespace without changing the value.
func ValidateSecretTextValue(value, field string) error {
	if NormalizeTextValue(value) != value {
		return fmt.Errorf("%w: %s", ErrSecretTextWhitespace, field)
	}
	return nil
}

// NormalizeFormValues trims every ordinary text value in parsed form data.
func NormalizeFormValues(values url.Values) {
	for field, entries := range values {
		for index, entry := range entries {
			entries[index] = NormalizeTextValue(entry)
		}
		values[field] = entries
	}
}

// QueryTextValue returns a trimmed URL query parameter.
func QueryTextValue(request *http.Request, field string) string {
	return NormalizeTextValue(request.URL.Query().Get(field))
}

// PathTextValue returns a trimmed URL path parameter value.
func PathTextValue(value string) string {
	return NormalizeTextValue(value)
}

// QueryTextParameter returns trimmed values and whether the query key exists.
func QueryTextParameter(request *http.Request, field string) ([]string, bool) {
	values, exists := request.URL.Query()[field]
	for index, value := range values {
		values[index] = NormalizeTextValue(value)
	}
	return values, exists
}

// QueryTextParameters returns a copy of all query parameters with text values trimmed.
func QueryTextParameters(request *http.Request) url.Values {
	values := request.URL.Query()
	NormalizeFormValues(values)
	return values
}

// NormalizeTextFields trims ordinary strings in a decoded request model and
// rejects boundary whitespace on fields tagged `secret:"true"`.
func NormalizeTextFields(target any) error {
	if target == nil {
		return nil
	}
	value := reflect.ValueOf(target)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return errors.New("text input target must be a non-nil pointer")
	}
	return normalizeTextValue(value.Elem(), false, "")
}

func normalizeTextValue(value reflect.Value, secret bool, fieldName string) error {
	if !value.IsValid() {
		return nil
	}
	switch value.Kind() {
	case reflect.Pointer:
		if value.IsNil() {
			return nil
		}
		return normalizeTextValue(value.Elem(), secret, fieldName)
	case reflect.Interface:
		if value.IsNil() || !value.CanSet() {
			return nil
		}
		copyValue := reflect.New(value.Elem().Type()).Elem()
		copyValue.Set(value.Elem())
		if err := normalizeTextValue(copyValue, secret, fieldName); err != nil {
			return err
		}
		value.Set(copyValue)
	case reflect.Struct:
		return normalizeTextStruct(value, secret)
	case reflect.Slice, reflect.Array:
		return normalizeTextSequence(value, secret, fieldName)
	case reflect.Map:
		return normalizeTextMap(value, secret, fieldName)
	case reflect.String:
		return normalizeTextString(value, secret, fieldName)
	}
	return nil
}

func normalizeTextStruct(value reflect.Value, secret bool) error {
	for index := 0; index < value.NumField(); index++ {
		field := value.Type().Field(index)
		fieldValue := value.Field(index)
		if !fieldValue.CanSet() {
			continue
		}
		name := field.Name
		if jsonName := strings.Split(field.Tag.Get("json"), ",")[0]; jsonName != "" && jsonName != "-" {
			name = jsonName
		}
		fieldSecret := secret || field.Tag.Get("secret") == "true"
		if err := normalizeTextValue(fieldValue, fieldSecret, name); err != nil {
			return err
		}
	}
	return nil
}

func normalizeTextSequence(value reflect.Value, secret bool, fieldName string) error {
	for index := 0; index < value.Len(); index++ {
		if err := normalizeTextValue(value.Index(index), secret, fieldName); err != nil {
			return err
		}
	}
	return nil
}

func normalizeTextMap(value reflect.Value, secret bool, fieldName string) error {
	iterator := value.MapRange()
	for iterator.Next() {
		mapValue := reflect.New(value.Type().Elem()).Elem()
		mapValue.Set(iterator.Value())
		if err := normalizeTextValue(mapValue, secret, fieldName); err != nil {
			return err
		}
		value.SetMapIndex(iterator.Key(), mapValue)
	}
	return nil
}

func normalizeTextString(value reflect.Value, secret bool, fieldName string) error {
	if value.Type() == reflect.TypeOf(json.Number("")) {
		return nil
	}
	text := value.String()
	if secret {
		return ValidateSecretTextValue(text, fieldName)
	}
	value.SetString(strings.TrimSpace(text))
	return nil
}
