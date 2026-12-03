// SPDX-License-Identifier: MIT
package httputil

import (
	"context"
	"net/http"
)

type headRequestKey struct{}

// MarkHeadRequest marks a request dispatched through a GET handler for HEAD.
func MarkHeadRequest(request *http.Request) *http.Request {
	return request.WithContext(context.WithValue(request.Context(), headRequestKey{}, true))
}

// IsHeadRequest reports whether the original request method was HEAD.
func IsHeadRequest(request *http.Request) bool {
	if request == nil {
		return false
	}
	if request.Method == http.MethodHead {
		return true
	}
	marked, _ := request.Context().Value(headRequestKey{}).(bool)
	return marked
}
