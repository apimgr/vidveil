// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - Shared Output Helpers
package cmd

import (
	"encoding/json"
	"os"
)

// OutputDataAsJSON writes indented JSON output to stdout.
func OutputDataAsJSON(outputData interface{}) error {
	jsonEncoder := json.NewEncoder(os.Stdout)
	jsonEncoder.SetIndent("", "  ")
	return jsonEncoder.Encode(outputData)
}
