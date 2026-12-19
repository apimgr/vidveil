// SPDX-License-Identifier: MIT
// IDEA.md: CLI Probe Tool - Tests engine availability and capability
package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/apimgr/vidveil/src/client/api"
	"github.com/spf13/pflag"
)

// Probe field stats key constants
// Per AI.md PART 1: No magic strings - use named constants
const (
	ProbeFieldStatHasThumbnail   = api.SearchFieldStatHasThumbnail
	ProbeFieldStatHasPreviewURL  = api.SearchFieldStatHasPreviewURL
	ProbeFieldStatHasDownloadURL = api.SearchFieldStatHasDownloadURL
	ProbeFieldStatHasDuration    = api.SearchFieldStatHasDuration
	ProbeFieldStatHasViews       = api.SearchFieldStatHasViews
	ProbeDefaultTestQuery        = "test"
)

// Probe command flags
// Per AI.md PART 1: Variable names MUST reveal intent
var (
	probeAllEngines   bool
	probeEngineFilter string
	probeTestQuery    string
	probeVerboseMode  bool
)

// EngineProbeResult represents the result of probing an engine
type EngineProbeResult struct {
	Name           string                 `json:"name"`
	DisplayName    string                 `json:"display_name"`
	Tier           int                    `json:"tier"`
	Available      bool                   `json:"available"`
	Enabled        bool                   `json:"enabled"`
	ResponseTimeMS int64                  `json:"response_time_ms"`
	Error          string                 `json:"error,omitempty"`
	ResultCount    int                    `json:"result_count"`
	Capabilities   map[string]interface{} `json:"capabilities,omitempty"`
	FieldStats     map[string]int         `json:"field_stats,omitempty"`
}

// RunProbeCommand runs the probe command per IDEA.md
// Per AI.md PART 1: Function names MUST reveal intent
func RunProbeCommand(args []string) error {
	resetProbeOptions()
	showHelp, err := parseProbeOptions(args)
	if err != nil {
		return err
	}
	if showHelp {
		return nil
	}
	if !probeAllEngines && probeEngineFilter == "" {
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("probe.require_selection")))
	}
	engineNames, err := selectedProbeEngines()
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("probe.engine_list_failed"), err)
	}
	return outputProbeResults(probeEngines(engineNames))
}

func resetProbeOptions() {
	// Reset flags for each call
	probeAllEngines = false
	probeEngineFilter = ""
	probeTestQuery = ProbeDefaultTestQuery
	probeVerboseMode = cliConfig != nil && cliConfig.Output.Verbose
}

func parseProbeOptions(args []string) (bool, error) {
	flags := pflag.NewFlagSet("probe", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	allEngines := flags.Bool("all", false, translateCLIMessage("completion.flag.all"))
	engineFilter := flags.String("engines", "", translateCLIMessage("completion.flag.probe_engines"))
	testQuery := flags.String("query", ProbeDefaultTestQuery, translateCLIMessage("completion.flag.query"))
	helpRequested := flags.BoolP("help", "h", false, translateCLIMessage("completion.flag.help"))
	if err := flags.Parse(args); err != nil {
		return false, NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.probe.flags_invalid")))
	}
	if *helpRequested {
		printProbeCommandHelp()
		return true, nil
	}
	if flags.NArg() != 0 {
		return false, NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("probe.unexpected_argument", "argument", flags.Arg(0))))
	}
	probeAllEngines = *allEngines
	probeEngineFilter = *engineFilter
	probeTestQuery = *testQuery
	return false, nil
}

func selectedProbeEngines() ([]string, error) {
	var engineNames []string
	if probeAllEngines {
		// Fetch engine list from server
		engines, err := fetchEngineList()
		if err != nil {
			return nil, err
		}
		engineNames = engines
	} else {
		engineNames = strings.Split(probeEngineFilter, ",")
		for i := range engineNames {
			engineNames[i] = strings.TrimSpace(engineNames[i])
		}
	}

	return engineNames, nil
}

func probeEngines(engineNames []string) []EngineProbeResult {
	fmt.Println(translateCLIMessage("probe.running", "count", len(engineNames), "query", probeTestQuery) + "\n")
	results := make([]EngineProbeResult, 0, len(engineNames))
	for _, name := range engineNames {
		result := probeEngineByName(name, probeTestQuery)
		results = append(results, result)
	}

	return results
}

func outputProbeResults(results []EngineProbeResult) error {
	switch cliConfig.Output.Format {
	case "json":
		return OutputProbeResultsAsJSON(results)
	case "plain":
		return OutputProbeResultsAsPlain(results)
	default:
		return OutputProbeResultsAsTable(results)
	}
}

// fetchEngineList gets list of available engines from server
func fetchEngineList() ([]string, error) {
	url := fmt.Sprintf("%s/engines", apiClient.GetAPIBaseURL())
	resp, err := apiClient.FetchURLResponseBytes(url)
	if err != nil {
		return nil, err
	}

	var data struct {
		Ok      bool `json:"ok"`
		Engines []struct {
			Name string `json:"name"`
		} `json:"engines"`
	}

	if err := json.Unmarshal(resp, &data); err != nil {
		return nil, err
	}

	names := make([]string, len(data.Engines))
	for i, e := range data.Engines {
		names[i] = e.Name
	}
	return names, nil
}

// probeEngineByName probes a single engine
func probeEngineByName(name, query string) EngineProbeResult {
	result := EngineProbeResult{
		Name:      name,
		Available: false,
	}

	// Search with this engine only
	searchResp, err := apiClient.Search(query, 1, 20, []string{name})
	if err != nil {
		result.Error = err.Error()
		return result
	}

	result.Available = searchResp.Ok
	result.ResultCount = searchResp.Count
	result.ResponseTimeMS = searchResp.SearchTimeMS

	// Count field stats
	// Per AI.md PART 1: No magic strings - use named constants
	result.FieldStats = api.CountSearchResultFields(searchResp.Results)

	// Try to get engine info for capabilities
	if infoURL := fmt.Sprintf("%s/engines/%s", apiClient.GetAPIBaseURL(), url.PathEscape(name)); infoURL != "" {
		if resp, err := apiClient.FetchURLResponseBytes(infoURL); err == nil {
			var info struct {
				Ok   bool `json:"ok"`
				Data struct {
					DisplayName  string                 `json:"display_name"`
					Tier         int                    `json:"tier"`
					Enabled      bool                   `json:"enabled"`
					Capabilities map[string]interface{} `json:"capabilities"`
				} `json:"data"`
			}
			if json.Unmarshal(resp, &info) == nil && info.Ok {
				result.DisplayName = info.Data.DisplayName
				result.Tier = info.Data.Tier
				result.Enabled = info.Data.Enabled
				result.Capabilities = info.Data.Capabilities
			}
		}
	}

	if result.DisplayName == "" {
		result.DisplayName = name
	}

	return result
}

// printProbeCommandHelp prints probe command help
// Per AI.md PART 1: Function names MUST reveal intent
// Per AI.md: Short flags only for -h (help)
func printProbeCommandHelp() {
	fmt.Println(translateCLIMessage("help.probe", "binary", BinaryName))
}

// OutputProbeResultsAsJSON outputs probe results as JSON
func OutputProbeResultsAsJSON(results []EngineProbeResult) error {
	return OutputDataAsJSON(results)
}

func OutputProbeResultsAsPlain(results []EngineProbeResult) error {
	for _, result := range results {
		status := translateCLIMessage("probe.unavailable")
		if result.Available {
			status = translateCLIMessage("probe.available")
		}
		fmt.Printf("%s: %s\n", result.Name, status)
	}
	return nil
}

// OutputProbeResultsAsTable outputs probe results as a table
func OutputProbeResultsAsTable(results []EngineProbeResult) error {
	tableWriter := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)

	// Header
	if _, err := fmt.Fprintf(tableWriter, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
		translateCLIMessage("probe.header.engine"), translateCLIMessage("probe.header.tier"),
		translateCLIMessage("probe.header.status"), translateCLIMessage("probe.header.results"),
		translateCLIMessage("probe.header.time"), translateCLIMessage("probe.header.preview"),
		translateCLIMessage("probe.header.download")); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}
	if _, err := fmt.Fprintf(tableWriter, "------\t----\t------\t-------\t----\t-------\t--------\n"); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}

	available := 0
	for _, r := range results {
		status, preview, download := probeResultTableLabels(r)
		if r.Available {
			available++
		}
		if _, err := fmt.Fprintf(tableWriter, "%s\t%d\t%s\t%d\t%dms\t%s\t%s\n",
			r.DisplayName, r.Tier, status, r.ResultCount, r.ResponseTimeMS, preview, download); err != nil {
			return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
		}
	}

	if err := tableWriter.Flush(); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("error.operation_failed"), err)
	}

	fmt.Println("\n" + translateCLIMessage("probe.summary", "total", len(results), "available", available, "failed", len(results)-available))
	if probeVerboseMode {
		outputVerboseProbeDetails(results)
	}
	return nil
}

func probeResultTableLabels(result EngineProbeResult) (status, preview, download string) {
	status = translateCLIMessage("probe.status.ok")
	if !result.Available {
		status = translateCLIMessage("probe.status.fail")
	}
	preview, download = "-", "-"
	if result.Capabilities == nil {
		return status, preview, download
	}
	if hasPreview, ok := result.Capabilities["has_preview"].(bool); ok && hasPreview {
		preview = translateCLIMessage("probe.yes")
	}
	if hasDownload, ok := result.Capabilities["has_download"].(bool); ok && hasDownload {
		download = translateCLIMessage("probe.yes")
	}
	return status, preview, download
}

func outputVerboseProbeDetails(results []EngineProbeResult) {
	fmt.Println("\n" + translateCLIMessage("probe.verbose"))

	for _, result := range results {
		fmt.Printf("\n- %s (%s)\n", result.DisplayName, result.Name)
		fmt.Println("  " + translateCLIMessage("probe.response_time", "time", result.ResponseTimeMS))

		if result.Error != "" {
			fmt.Println("  " + translateCLIMessage("probe.error", "error", result.Error))
		}

		if len(result.FieldStats) > 0 {
			if fieldStatsJSON, err := json.Marshal(result.FieldStats); err == nil {
				fmt.Println("  " + translateCLIMessage("probe.field_stats", "stats", fieldStatsJSON))
			}
		}

		if len(result.Capabilities) > 0 {
			if capabilitiesJSON, err := json.Marshal(result.Capabilities); err == nil {
				fmt.Println("  " + translateCLIMessage("probe.capabilities", "capabilities", capabilitiesJSON))
			}
		}
	}
}
