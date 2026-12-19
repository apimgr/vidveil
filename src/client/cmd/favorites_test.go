// SPDX-License-Identifier: MIT
package cmd

import (
	"flag"
	"io"
	"testing"
)

func TestFavoritesConfirmFlagUsesSharedBooleanValues(t *testing.T) {
	for _, test := range []struct {
		name    string
		value   string
		want    bool
		wantErr bool
	}{
		{name: "bare confirmation", value: "true", want: true},
		{name: "flexible truthy confirmation", value: "oui", want: true},
		{name: "flexible falsy confirmation", value: "nein"},
		{name: "invalid confirmation", value: "maybe", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := false
			flagSet := flag.NewFlagSet("favorites clear", flag.ContinueOnError)
			flagSet.SetOutput(io.Discard)
			flagSet.Var(&favoritesConfirmFlag{value: &value}, "yes", "Confirm clearing all favorites")
			err := flagSet.Parse([]string{"--yes=" + test.value})
			if (err != nil) != test.wantErr {
				t.Fatalf("parse error = %v, wantErr %t", err, test.wantErr)
			}
			if value != test.want {
				t.Errorf("confirmation = %t, want %t", value, test.want)
			}
		})
	}
}
