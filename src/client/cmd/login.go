// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - Login Command
package cmd

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	paths "github.com/apimgr/vidveil/src/client/paths"
	"github.com/apimgr/vidveil/src/config"
)

// RunLoginCommand handles the login command
// Per AI.md PART 1: Function names MUST reveal intent - "runLogin" is ambiguous
// Per AI.md PART 32: Saves token for future use
func RunLoginCommand(args []string) error {
	// Parse args for help
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			printLoginCommandHelp()
			return nil
		}
	}

	reader := bufio.NewReader(os.Stdin)

	// Get server address
	serverURL := cliConfig.Server.Address
	if serverURL == "" {
		fmt.Print(translateCLIMessage("output.login.server_prompt"))
		input, _ := reader.ReadString('\n')
		serverURL = strings.TrimSpace(input)
		if serverURL == "" {
			return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.login.server_required")))
		}
	} else {
		fmt.Println(translateCLIMessage("output.login.server", "url", serverURL))
	}

	// Get token
	fmt.Print(translateCLIMessage("output.login.token_prompt"))
	input, _ := reader.ReadString('\n')
	apiTokenInput := strings.TrimSpace(input)
	if apiTokenInput == "" {
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.login.token_required")))
	}

	if err := validateCLIServerURL(serverURL); err != nil {
		return fmt.Errorf("invalid server URL: %w", err)
	}
	if err := saveCLILogin(serverURL, apiTokenInput); err != nil {
		return err
	}
	tokenFileLocation := paths.TokenFile()
	configFileLocation := getCLIConfigFilePath()

	fmt.Printf("\n%s\n", translateCLIMessage("output.login.success"))
	fmt.Println(translateCLIMessage("output.login.server", "url", serverURL))
	fmt.Println(translateCLIMessage("output.login.token_saved", "path", tokenFileLocation))
	fmt.Println(translateCLIMessage("output.login.config_saved", "path", configFileLocation))
	return nil
}

func saveCLILogin(serverURL, apiTokenInput string) error {
	if err := validateCLIServerURL(serverURL); err != nil {
		return fmt.Errorf("invalid server URL: %w", err)
	}
	if err := verifyCLIServerAddress(serverURL); err != nil {
		return fmt.Errorf("server is not a valid %s server: %w", ProjectName, err)
	}
	if strings.TrimSpace(apiTokenInput) == "" {
		return fmt.Errorf("token is required")
	}
	if err := writeCLIDefaultTokenFile(apiTokenInput); err != nil {
		return err
	}

	// Also update config with server address
	configFileLocation := getCLIConfigFilePath()

	// Load or create config
	var fileCLIConfig CLIConfig
	if data, err := os.ReadFile(configFileLocation); err == nil {
		if err := config.UnmarshalConfigYAML(data, &fileCLIConfig); err != nil {
			return fmt.Errorf("reading CLI configuration: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading CLI configuration: %w", err)
	}

	// Update server address (don't store token in config, it's in token file)
	fileCLIConfig.Server.Address = serverURL
	if fileCLIConfig.Server.Timeout == 0 {
		fileCLIConfig.Server.Timeout = 30
	}
	if fileCLIConfig.Output.Format == "" {
		fileCLIConfig.Output.Format = "table"
	}
	if fileCLIConfig.Terminal.Color == "" {
		fileCLIConfig.Terminal.Color = "auto"
	}

	if err := writeCLIConfigFile(fileCLIConfig, configFileLocation); err != nil {
		return err
	}

	return nil
}

// saveCLIServerConfiguration persists the optional-token first-run GUI setup.
func saveCLIServerConfiguration(serverURL, apiTokenInput string) error {
	if err := validateCLIServerURL(serverURL); err != nil {
		return fmt.Errorf("invalid server URL: %w", err)
	}
	if err := verifyCLIServerAddress(serverURL); err != nil {
		return fmt.Errorf("server is not a valid %s server: %w", ProjectName, err)
	}
	if strings.TrimSpace(apiTokenInput) != "" {
		return saveCLILogin(serverURL, apiTokenInput)
	}
	configFileLocation := getCLIConfigFilePath()
	var fileCLIConfig CLIConfig
	if data, err := os.ReadFile(configFileLocation); err == nil {
		if err := config.UnmarshalConfigYAML(data, &fileCLIConfig); err != nil {
			return fmt.Errorf("reading CLI configuration: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading CLI config: %w", err)
	}
	fileCLIConfig.Server.Address = serverURL
	if fileCLIConfig.Server.APIVersion == "" {
		fileCLIConfig.Server.APIVersion = "v1"
	}
	return writeCLIConfigFile(fileCLIConfig, configFileLocation)
}

// printLoginCommandHelp prints help for the login command
// Per AI.md PART 1: Function names MUST reveal intent - "loginHelp" is ambiguous
func printLoginCommandHelp() {
	fmt.Println(translateCLIMessage("help.login", "binary", BinaryName, "token_path", paths.TokenFile(), "config_path", paths.ConfigFile()))
}
