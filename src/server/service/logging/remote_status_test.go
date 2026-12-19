// SPDX-License-Identifier: MIT
package logging

import (
	"errors"
	"testing"
	"time"
)

func TestRemotePipelineDeliveryStatusTransitions(t *testing.T) {
	pipeline := &remotePipeline{
		queue: make(chan remoteLogEvent, 2),
	}
	pipeline.state.Store("idle")
	pipeline.lastFailure.Store("")

	state, depth, succeeded, failure := pipeline.deliveryStatus()
	if state != "idle" || depth != 0 || !succeeded.IsZero() || failure != "" {
		t.Fatalf("initial status = (%q, %d, %v, %q)", state, depth, succeeded, failure)
	}

	pipeline.enqueue(remoteLogEvent{})
	pipeline.markSending()
	state, depth, _, failure = pipeline.deliveryStatus()
	if state != "sending" || depth != 1 || failure != "" {
		t.Fatalf("sending status = (%q, %d, %q)", state, depth, failure)
	}

	pipeline.markFailure(remoteHTTPStatusError{statusCode: 503})
	state, _, _, failure = pipeline.deliveryStatus()
	if state != "error" || failure != "http_5xx" {
		t.Fatalf("failure status = (%q, %q)", state, failure)
	}

	pipeline.markSuccess()
	state, _, succeeded, failure = pipeline.deliveryStatus()
	if state != "idle" || succeeded.IsZero() || succeeded.Location() != time.UTC || failure != "" {
		t.Fatalf("success status = (%q, %v, %q)", state, succeeded, failure)
	}
}

func TestRemotePipelineFailureStatusDoesNotExposeErrorText(t *testing.T) {
	pipeline := &remotePipeline{queue: make(chan remoteLogEvent)}
	pipeline.state.Store("idle")
	pipeline.lastFailure.Store("")
	pipeline.markFailure(errors.New("token=private-secret"))

	state, _, _, failure := pipeline.deliveryStatus()
	if state != "error" || failure != "transport_error" || failure == "token=private-secret" {
		t.Fatalf("failure status leaked or mismatched: (%q, %q)", state, failure)
	}
}
