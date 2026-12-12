// SPDX-License-Identifier: MIT
package model

import "testing"

func TestIsValidVideoMetadata(t *testing.T) {
	tests := []struct {
		name        string
		title       string
		description string
		want        bool
	}{
		{name: "normal video", title: "A night at the beach", description: "A new scene.", want: true},
		{name: "disabled video title", title: "Video Disabled - Example", want: false},
		{name: "inactive video title", title: "Inactive Video | Example", want: false},
		{name: "removed video title", title: "Removed Video", want: false},
		{name: "deleted status in description", title: "A scene", description: "This video has been deleted.", want: false},
		{name: "removed status in description", title: "A scene", description: "Video has been removed.", want: false},
		{name: "disabled spelling variant", title: "Video Disable - Example", want: false},
		{name: "not found status", title: "Video not found", want: false},
		{name: "gone status in description", title: "A scene", description: "This video is gone.", want: false},
		{name: "ordinary use of removed", title: "She removed her coat", description: "A dance scene.", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsValidVideoMetadata(tt.title, tt.description); got != tt.want {
				t.Fatalf("IsValidVideoMetadata(%q, %q) = %t, want %t", tt.title, tt.description, got, tt.want)
			}
		})
	}
}
