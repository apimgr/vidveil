// SPDX-License-Identifier: MIT
// AI.md PART 32: VidVeil favorite commands
package cmd

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"text/tabwriter"

	"github.com/apimgr/vidveil/src/client/api"
	"github.com/apimgr/vidveil/src/config"
)

// RunFavoritesCommand lists and manages favorites owned by the configured API token.
func RunFavoritesCommand(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		printFavoritesHelp()
		return nil
	}
	if apiClient == nil {
		return fmt.Errorf("%s", translateCLIMessage("error.server_unconfigured"))
	}
	switch args[0] {
	case "list":
		return listFavorites()
	case "add":
		return addFavorite(args[1:])
	case "remove":
		return removeFavorite(args[1:])
	case "clear":
		return clearFavorites(args[1:])
	default:
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.favorites.action", "action", args[0])))
	}
}

func listFavorites() error {
	favorites, err := apiClient.ListFavorites()
	if err != nil {
		return err
	}
	return printFavorites(favorites)
}

func addFavorite(args []string) error {
	flagSet := flag.NewFlagSet("favorites add", flag.ContinueOnError)
	flagSet.SetOutput(io.Discard)
	urlValue := flagSet.String("url", "", "Result URL")
	titleValue := flagSet.String("title", "", "Result title")
	thumbnailValue := flagSet.String("thumbnail", "", "Thumbnail URL")
	sourceValue := flagSet.String("source", "", "Search engine source")
	if err := flagSet.Parse(args); err != nil {
		return NewExitError(ExitUsage, err)
	}
	if *urlValue == "" || *titleValue == "" || flagSet.NArg() != 0 {
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.favorites.add_required")))
	}
	favorite := api.Favorite{URL: *urlValue, Title: *titleValue, Thumbnail: *thumbnailValue, Source: *sourceValue}
	if err := apiClient.AddFavorite(favorite); err != nil {
		return err
	}
	fmt.Println(translateCLIMessage("output.favorite_added"))
	return nil
}

func removeFavorite(args []string) error {
	if len(args) != 1 {
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.favorites.remove_id")))
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || id <= 0 {
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.favorites.id_invalid")))
	}
	if err := apiClient.RemoveFavorite(id); err != nil {
		return err
	}
	fmt.Println(translateCLIMessage("output.favorite_removed"))
	return nil
}

func clearFavorites(args []string) error {
	flagSet := flag.NewFlagSet("favorites clear", flag.ContinueOnError)
	flagSet.SetOutput(io.Discard)
	confirm := false
	flagSet.Var(&favoritesConfirmFlag{value: &confirm}, "yes", "Confirm clearing all favorites")
	if err := flagSet.Parse(args); err != nil {
		return NewExitError(ExitUsage, err)
	}
	if !confirm || flagSet.NArg() != 0 {
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("error.favorites.clear_required")))
	}
	if err := apiClient.ClearFavorites(); err != nil {
		return err
	}
	fmt.Println(translateCLIMessage("output.favorites_cleared"))
	return nil
}

type favoritesConfirmFlag struct {
	value *bool
}

func (value *favoritesConfirmFlag) String() string {
	return strconv.FormatBool(*value.value)
}

func (value *favoritesConfirmFlag) Set(raw string) error {
	parsed, err := config.ParseBool(raw, false)
	if err != nil {
		return fmt.Errorf("--yes: invalid boolean value")
	}
	*value.value = parsed
	return nil
}

func (*favoritesConfirmFlag) IsBoolFlag() bool { return true }

func printFavoritesHelp() {
	fmt.Println(translateCLIMessage("help.favorites", "binary", BinaryName))
}

func printFavorites(favorites []api.Favorite) error {
	format := "table"
	if cliConfig != nil && cliConfig.Output.Format != "" {
		format = cliConfig.Output.Format
	}
	switch format {
	case "json":
		return json.NewEncoder(os.Stdout).Encode(favorites)
	case "plain":
		for _, favorite := range favorites {
			fmt.Printf("%s\t%s\n", favorite.Title, favorite.URL)
		}
		return nil
	default:
		writer := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		if _, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n", translateCLIMessage("output.column.id"), translateCLIMessage("output.column.title"), translateCLIMessage("output.column.url"), translateCLIMessage("output.column.source")); err != nil {
			return err
		}
		for _, favorite := range favorites {
			if _, err := fmt.Fprintf(writer, "%d\t%s\t%s\t%s\n", favorite.ID, favorite.Title, favorite.URL, favorite.Source); err != nil {
				return err
			}
		}
		return writer.Flush()
	}
}
