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
	"github.com/apimgr/vidveil/src/common/i18n"
)

// RunAPICommand sends one request to a server API route.
func RunAPICommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || (args[0] == "request" && len(args) > 1 && (args[1] == "--help" || args[1] == "-h")) {
		printAPICommandHelp()
		return nil
	}
	if args[0] != "request" || len(args) < 3 {
		return apiRequestUsageError()
	}
	if apiClient == nil {
		return fmt.Errorf("%s", translateCLIMessage("error.server_unconfigured"))
	}
	request, err := parseAPIRequestArgs(args[1:])
	if err != nil {
		return err
	}
	response, err := apiClient.DoAPIRequest(request.method, request.path, request.body)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	return writeAPIResponse(response, request.method, request.tokenOutputFile)
}

type apiRequest struct {
	method          string
	path            string
	body            io.Reader
	tokenOutputFile string
}

func apiRequestUsageError() error {
	return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.api.usage", "binary", BinaryName)))
}

func parseAPIRequestArgs(args []string) (apiRequest, error) {
	request := apiRequest{method: strings.ToUpper(args[0]), path: args[1]}
	flagSet := flag.NewFlagSet("api request", flag.ContinueOnError)
	flagSet.SetOutput(io.Discard)
	data := flagSet.String("data", "", "JSON request body")
	dataFile := flagSet.String("data-file", "", "Read the JSON request body from a file")
	tokenOutputFile := flagSet.String("token-output-file", "", "Save a newly issued linked token to a user-only file")
	if err := flagSet.Parse(args[2:]); err != nil {
		return apiRequest{}, NewExitError(ExitUsage, err)
	}
	if flagSet.NArg() != 0 || (*data != "" && *dataFile != "") {
		return apiRequest{}, NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.api.body_conflict")))
	}
	if !supportsAPIRequestBody(request.method) && (*data != "" || *dataFile != "") {
		return apiRequest{}, NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.api.body_unsupported", "method", request.method)))
	}
	requestBody, err := readAPIRequestBody(*data, *dataFile)
	if err != nil {
		return apiRequest{}, err
	}
	if len(requestBody) > 0 && !json.Valid(requestBody) {
		return apiRequest{}, NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.api.body_invalid")))
	}
	if len(requestBody) > 0 {
		request.body = bytes.NewReader(requestBody)
	}
	request.tokenOutputFile = *tokenOutputFile
	return request, nil
}

func readAPIRequestBody(data, dataFile string) ([]byte, error) {
	if data != "" {
		return []byte(data), nil
	}
	if dataFile == "" {
		return nil, nil
	}
	requestBody, err := os.ReadFile(dataFile)
	if err != nil {
		return nil, fmt.Errorf("reading request body: %w", err)
	}
	return requestBody, nil
}

func writeAPIResponse(response *http.Response, method, tokenOutputFile string) error {
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return apiErrorResponse(response)
	}
	if response.StatusCode == http.StatusNoContent || method == http.MethodHead {
		return nil
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
		return writeAPIJSONResponse(response.Body, tokenOutputFile)
	}
	_, err := io.Copy(os.Stdout, response.Body)
	return err
}

func apiErrorResponse(response *http.Response) error {
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.Translate(resolveCLILanguage(), "cli.api.error_response_read"), err)
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "application/json") {
		if redacted, redactErr := redactAPITokenFields(body); redactErr == nil {
			body = redacted
		}
	}
	return &api.StatusError{StatusCode: response.StatusCode, Body: string(body)}
}

func writeAPIJSONResponse(responseBody io.Reader, tokenOutputFile string) error {
	body, err := io.ReadAll(responseBody)
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.Translate(resolveCLILanguage(), "cli.api.response_read"), err)
	}
	if err := apiClient.CaptureIssuedOwnerToken(body); err != nil {
		return err
	}
	if err := api.SaveIssuedLinkedToken(body, tokenOutputFile); err != nil {
		return err
	}
	body, err = redactAPITokenFields(body)
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.Translate(resolveCLILanguage(), "cli.api.response_redact"), err)
	}
	body = append(body, '\n')
	_, err = os.Stdout.Write(body)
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
	fmt.Println(translateCLIMessage("help.api", "binary", BinaryName))
}
