// SPDX-License-Identifier: MIT
package handler

import (
	"expvar"
	"net/http"
	"net/http/pprof"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/go-chi/chi/v5"
)

// DebugVars serves the expvar debug variables
func DebugVars(w http.ResponseWriter, r *http.Request) {
	expvar.Handler().ServeHTTP(w, r)
}

// DebugPprof serves the pprof index
func DebugPprof(w http.ResponseWriter, r *http.Request) {
	pprof.Index(w, r)
}

// DebugPprofCmdline serves the cmdline profile
func DebugPprofCmdline(w http.ResponseWriter, r *http.Request) {
	pprof.Cmdline(w, r)
}

// debugPprofProfile serves the CPU profile
func debugPprofProfile(w http.ResponseWriter, r *http.Request) {
	pprof.Profile(w, r)
}

// DebugPprofSymbol serves the symbol lookup
func DebugPprofSymbol(w http.ResponseWriter, r *http.Request) {
	pprof.Symbol(w, r)
}

// debugPprofTrace serves the execution trace
func debugPprofTrace(w http.ResponseWriter, r *http.Request) {
	pprof.Trace(w, r)
}

// DebugPprofHandler serves specific pprof handlers by name
func DebugPprofHandler(w http.ResponseWriter, r *http.Request) {
	name := httputil.PathTextValue(chi.URLParam(r, "name"))
	pprof.Handler(name).ServeHTTP(w, r)
}
