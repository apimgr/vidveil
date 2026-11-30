// SPDX-License-Identifier: MIT
// AI.md PART 32: pass-through access to the server REST API.
package cmd

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/apimgr/vidveil/src/client/api"
)

// RunAPICommand sends one request to a server API route.
func RunAPICommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || (args[0] == "request" && len(args) > 1 && (args[1] == "--help" || args[1] == "-h")) {
		printAPICommandHelp()
		return nil
	}
	if args[0] != "request" || len(args) < 3 {
		return NewExitError(ExitUsage, fmt.Errorf("usage: %s api request METHOD /api/{version}/path [flags]", BinaryName))
	}
	if apiClient == nil {
		return fmt.Errorf("server is not configured")
	}
	method := strings.ToUpper(args[1])
	apiPath := args[2]
	flagSet := flag.NewFlagSet("api request", flag.ContinueOnError)
	flagSet.SetOutput(io.Discard)
	data := flagSet.String("data", "", "JSON request body")
	dataFile := flagSet.String("data-file", "", "Read the JSON request body from a file")
	tokenOutputFile := flagSet.String("token-output-file", "", "Save a newly issued linked token to a user-only file")
	if err := flagSet.Parse(args[3:]); err != nil {
		return NewExitError(ExitUsage, err)
	}
	if flagSet.NArg() != 0 || (*data != "" && *dataFile != "") {
		return NewExitError(ExitUsage, fmt.Errorf("provide one request body with --data or --data-file"))
	}
	if !supportsAPIRequestBody(method) && (*data != "" || *dataFile != "") {
		return NewExitError(ExitUsage, fmt.Errorf("%s requests do not accept a body", method))
	}
	var requestBody []byte
	if *data != "" {
		requestBody = []byte(*data)
	} else if *dataFile != "" {
		var err error
		requestBody, err = os.ReadFile(*dataFile)
		if err != nil {
			return fmt.Errorf("reading request body: %w", err)
		}
	}
	if len(requestBody) > 0 && !json.Valid(requestBody) {
		return NewExitError(ExitUsage, fmt.Errorf("request body must be valid JSON"))
	}
	var requestReader io.Reader
	if len(requestBody) > 0 {
		requestReader = bytes.NewReader(requestBody)
	}
	response, err := apiClient.DoAPIRequest(method, apiPath, requestReader)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		body, readErr := io.ReadAll(response.Body)
		if readErr != nil {
			return fmt.Errorf("reading API error response: %w", readErr)
		}
		if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
			if redacted, redactErr := redactAPITokenFields(body); redactErr == nil {
				body = redacted
			}
		}
		return &api.StatusError{StatusCode: response.StatusCode, Body: string(body)}
	}
	if response.StatusCode == http.StatusNoContent || method == http.MethodHead {
		return nil
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return fmt.Errorf("reading API response: %w", err)
		}
		if err := apiClient.CaptureIssuedOwnerToken(body); err != nil {
			return err
		}
		if err := api.SaveIssuedLinkedToken(body, *tokenOutputFile); err != nil {
			return err
		}
		body, err = redactAPITokenFields(body)
		if err != nil {
			return fmt.Errorf("redacting API response: %w", err)
		}
		body = append(body, '\n')
		_, err = os.Stdout.Write(body)
		return err
	}
	_, err = io.Copy(os.Stdout, response.Body)
	return err
}

func supportsAPIRequestBody(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead:
		return false
	default:
		return true
	}
}

func redactAPITokenFields(body []byte) ([]byte, error) {
	return api.RedactTokenFields(body)
}

func printAPICommandHelp() {
	fmt.Printf(`Make a direct request to a server API route

Usage:
  %s api request METHOD /api/{version}/path [--data JSON | --data-file FILE] [--token-output-file FILE]

Methods: GET, HEAD, POST, PUT, PATCH, DELETE
The configured bearer token is sent to API routes. JSON bodies are validated
before sending. Binary responses are written to stdout for piping or redirection.
New primary owner tokens are saved to the selected profile or configured token
file. A newly issued linked token requires --token-output-file. Tokens are never
printed by this command.

Examples:
  %s api request GET /api/v1/stats
  %s api request POST /api/v1/search/batch --data-file requests.json
  %s api request GET '/api/v1/proxy/thumbnails?url=https%%3A%%2F%%2Fexample.test%%2Fimage.jpg' > image.jpg
`, BinaryName, BinaryName, BinaryName, BinaryName)
}
