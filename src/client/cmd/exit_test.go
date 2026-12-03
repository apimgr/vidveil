// SPDX-License-Identifier: MIT
package cmd

import (
	"errors"
	"net/http"
	"testing"

	"github.com/apimgr/vidveil/src/client/api"
)

var errTestExit = errors.New("test error")

func TestExitCodeForErrorUsesSharedCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{name: "usage", err: NewExitError(ExitUsage, errTestExit), want: 2},
		{name: "connection", err: &api.ConnectionError{BaseURL: "https://example.test"}, want: 69},
		{name: "authentication", err: &api.StatusError{StatusCode: http.StatusUnauthorized}, want: 77},
		{name: "not found", err: &api.StatusError{StatusCode: http.StatusNotFound}, want: 66},
		{name: "invalid input", err: &api.StatusError{StatusCode: http.StatusBadRequest}, want: 65},
		{name: "unavailable", err: &api.StatusError{StatusCode: http.StatusServiceUnavailable}, want: 69},
		{name: "general", err: errTestExit, want: 1},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := ExitCodeForError(testCase.err); got != testCase.want {
				t.Fatalf("ExitCodeForError() = %d, want %d", got, testCase.want)
			}
		})
	}
}
