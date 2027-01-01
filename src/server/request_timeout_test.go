// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/apiroute"
	"github.com/apimgr/vidveil/src/config"
)

type deadlineResponseWriter struct {
	header        http.Header
	status        int
	readDeadline  time.Time
	writeDeadline time.Time
}

func (writer *deadlineResponseWriter) Header() http.Header {
	if writer.header == nil {
		writer.header = make(http.Header)
	}
	return writer.header
}
func (writer *deadlineResponseWriter) WriteHeader(status int) { writer.status = status }
func (writer *deadlineResponseWriter) Write(body []byte) (int, error) {
	return len(body), nil
}
func (writer *deadlineResponseWriter) SetReadDeadline(deadline time.Time) error {
	writer.readDeadline = deadline
	return nil
}
func (writer *deadlineResponseWriter) SetWriteDeadline(deadline time.Time) error {
	writer.writeDeadline = deadline
	return nil
}

func TestRequestTimeoutMiddlewareUsesRequestClass(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Limits.ReadTimeout = "12s"
	appConfig.Server.Limits.WriteTimeout = "15s"
	server := &Server{appConfig: appConfig}

	standardWriter := &deadlineResponseWriter{}
	started := time.Now()
	standard := server.requestTimeoutMiddleware("standard")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	standard.ServeHTTP(standardWriter, httptest.NewRequest(http.MethodGet, "/", nil))
	if standardWriter.readDeadline.IsZero() || standardWriter.writeDeadline.IsZero() {
		t.Fatalf("standard deadlines were not set: read=%s write=%s", standardWriter.readDeadline, standardWriter.writeDeadline)
	}
	if got := standardWriter.readDeadline.Sub(started); got < 11500*time.Millisecond || got > 12500*time.Millisecond {
		t.Fatalf("standard read deadline is %s from start, want about 12s", got)
	}
	if got := standardWriter.writeDeadline.Sub(started); got < 14500*time.Millisecond || got > 15500*time.Millisecond {
		t.Fatalf("standard write deadline is %s from start, want about 15s", got)
	}

	transferWriter := &deadlineResponseWriter{}
	transfer := server.requestTimeoutMiddleware("upload")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Errorf("read upload body: %v", err)
		}
		_, _ = io.WriteString(w, "ok")
	}))
	transfer.ServeHTTP(transferWriter, httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString("payload")))
	if transferWriter.readDeadline.IsZero() || transferWriter.writeDeadline.IsZero() {
		t.Fatalf("transfer stall deadlines were not set: read=%s write=%s", transferWriter.readDeadline, transferWriter.writeDeadline)
	}
	if got := time.Until(transferWriter.readDeadline); got <= 0 || got > requestTransferStallTimeout {
		t.Fatalf("upload read deadline has %s remaining, want at most %s", got, requestTransferStallTimeout)
	}
}

func TestTransferSlotsUseFixedPerClientLimit(t *testing.T) {
	server := &Server{}
	for count := 0; count < maxConcurrentTransfersPerClient; count++ {
		if !server.acquireTransferSlot("owner:test") {
			t.Fatalf("transfer slot %d was rejected below the fixed limit", count+1)
		}
	}
	if server.acquireTransferSlot("owner:test") {
		t.Fatal("transfer beyond the per-client fixed limit was accepted")
	}
	server.releaseTransferSlot("owner:test")
	if !server.acquireTransferSlot("owner:test") {
		t.Fatal("released transfer slot was not reusable")
	}
}

func TestRequestClassTimeoutUsesRouteDefinition(t *testing.T) {
	server := &Server{
		appConfig: config.DefaultAppConfig(),
		requestClassRoutes: []apiroute.Route{{Definition: apiroute.Definition{
			Method: http.MethodGet, Path: "/api/{api_version}/proxy/videos", Class: "download",
		}}},
	}
	writer := &deadlineResponseWriter{}
	started := time.Now()
	handler := server.requestClassTimeoutMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "video")
	}))
	handler.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/api/v1/proxy/videos", nil))
	if got := writer.writeDeadline.Sub(started); got < requestTransferStallTimeout-500*time.Millisecond || got > requestTransferStallTimeout+500*time.Millisecond {
		t.Fatalf("download deadline is %s from start, want the fixed transfer stall timeout", got)
	}
}

type stalledUploadBody struct{}

func (stalledUploadBody) Read([]byte) (int, error) { return 0, stalledReadError{} }
func (stalledUploadBody) Close() error             { return nil }

type stalledReadError struct{}

func (stalledReadError) Error() string   { return "request body stalled" }
func (stalledReadError) Timeout() bool   { return true }
func (stalledReadError) Temporary() bool { return true }

func TestUploadStallReturnsRequestTimeout(t *testing.T) {
	server := &Server{appConfig: config.DefaultAppConfig()}
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	request.Body = stalledUploadBody{}
	writer := &deadlineResponseWriter{}
	handler := server.requestTimeoutMiddleware("upload")(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
	}))
	handler.ServeHTTP(writer, request)
	if writer.status != http.StatusRequestTimeout {
		t.Fatalf("stalled upload status = %d, want %d", writer.status, http.StatusRequestTimeout)
	}
}
