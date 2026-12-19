// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - Search Command
package cmd

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/apimgr/vidveil/src/client/api"
)

// Search display constants
// Per AI.md PART 1: No magic numbers - use named constants
const (
	SearchTitleTruncateLength = 50
)

// Search command flags
// Per AI.md PART 1: Variable names MUST reveal intent
var (
	searchResultLimit  int
	searchPageNumber   int
	searchEngineFilter string
)

// RunSearchCommand runs the search command per AI.md PART 32
// Per AI.md PART 1: Function names MUST reveal intent - "runSearch" is ambiguous
// No short flags except -h
func RunSearchCommand(args []string) error {
	queryParts, showHelp := parseSearchCommandArguments(args)
	if showHelp {
		printSearchCommandHelp()
		return nil
	}
	if len(queryParts) == 0 {
		return fmt.Errorf("search query required")
	}
	return executeSearchCommand(strings.Join(queryParts, " "), selectedSearchEngines())
}

func parseSearchCommandArguments(args []string) ([]string, bool) {
	// Parse search-specific flags
	var queryParts []string
	for i := 0; i < len(args); i++ {
		flagName, _, _ := parseCLILongFlagArgument(args[i])

		switch flagName {
		case "--limit":
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				if limit, err := strconv.Atoi(flagValue); err == nil {
					searchResultLimit = limit
				}
				i = nextIndex
			}
		case "--page":
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				if page, err := strconv.Atoi(flagValue); err == nil {
					searchPageNumber = page
				}
				i = nextIndex
			}
		case "--engines":
			flagValue, nextIndex, hasFlagValue := readCLILongFlagValue(args, i)
			if hasFlagValue {
				searchEngineFilter = flagValue
				i = nextIndex
			}
		case "--help", "-h":
			return queryParts, true
		default:
			// Skip if it starts with - (unknown flag)
			if !strings.HasPrefix(args[i], "-") {
				queryParts = append(queryParts, args[i])
			}
		}
	}
	return queryParts, false
}

func selectedSearchEngines() []string {
	var engineList []string
	if searchEngineFilter != "" {
		engineList = strings.Split(searchEngineFilter, ",")
	}
	return engineList
}

func executeSearchCommand(searchQueryString string, engineList []string) error {
	// Perform search
	searchResponse, err := apiClient.Search(searchQueryString, searchPageNumber, searchResultLimit, engineList)
	if err != nil {
		return err
	}

	if !searchResponse.Ok {
		return fmt.Errorf("search failed: %s", searchResponse.Error)
	}

	// Output results
	switch cliConfig.Output.Format {
	case "json":
		return OutputSearchResultsAsJSON(searchResponse)
	case "plain":
		return OutputSearchResultsAsPlain(searchResponse)
	default:
		return OutputSearchResultsAsTable(searchResponse)
	}
}

// printSearchCommandHelp prints search command help per AI.md PART 32
// Per AI.md PART 1: Function names MUST reveal intent - "searchHelp" is ambiguous
func printSearchCommandHelp() {
	fmt.Println(translateCLIMessage("help.search", "binary", BinaryName))
}

// OutputSearchResultsAsJSON outputs search results as JSON
// Per AI.md PART 1: Function names MUST reveal intent - "outputJSON" is ambiguous
func OutputSearchResultsAsJSON(responseData interface{}) error {
	return OutputDataAsJSON(responseData)
}

// OutputSearchResultsAsPlain outputs search results as plain text
// Per AI.md PART 1: Function names MUST reveal intent - "outputPlain" is ambiguous
func OutputSearchResultsAsPlain(searchResponse *api.SearchResponse) error {
	for _, result := range searchResponse.Results {
		fmt.Printf("%s\n", result.Title)
		fmt.Printf("  %s\n", result.URL)
		if result.Duration != "" {
			fmt.Printf("  %s: %s", translateCLIMessage("output.search.duration"), result.Duration)
		}
		if result.Views != "" {
			fmt.Printf("  %s: %s", translateCLIMessage("output.search.views"), result.Views)
		}
		fmt.Println()
		fmt.Println()
	}
	fmt.Println(translateCLIMessage("output.search.found", "count", searchResponse.Count, "query", searchResponse.Query))
	return nil
}

// OutputSearchResultsAsTable outputs search results as a table
// Per AI.md PART 1: Function names MUST reveal intent - "outputTable" is ambiguous
func OutputSearchResultsAsTable(searchResponse *api.SearchResponse) error {
	tableWriter := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)

	// Header
	if _, err := fmt.Fprintf(tableWriter, "%s\t%s\t%s\t%s\n", translateCLIMessage("output.column.title"), translateCLIMessage("output.column.duration"), translateCLIMessage("output.column.engine"), translateCLIMessage("output.column.url")); err != nil {
		return fmt.Errorf("write search table header: %w", err)
	}
	if _, err := fmt.Fprintf(tableWriter, "-----\t--------\t------\t---\n"); err != nil {
		return fmt.Errorf("write search table separator: %w", err)
	}

	for _, result := range searchResponse.Results {
		truncatedTitle := TruncateSearchResultText(result.Title, SearchTitleTruncateLength)
		if _, err := fmt.Fprintf(tableWriter, "%s\t%s\t%s\t%s\n", truncatedTitle, result.Duration, result.Engine, result.URL); err != nil {
			return fmt.Errorf("write search result row: %w", err)
		}
	}

	if err := tableWriter.Flush(); err != nil {
		return fmt.Errorf("flush search table: %w", err)
	}

	fmt.Println("\n" + translateCLIMessage("output.search.found", "count", searchResponse.Count, "query", searchResponse.Query))
	return nil
}

// TruncateSearchResultText truncates text for display
// Per AI.md PART 1: Function names MUST reveal intent - "truncate" is ambiguous
func TruncateSearchResultText(text string, maxLength int) string {
	if len(text) <= maxLength {
		return text
	}
	return text[:maxLength-3] + "..."
}
