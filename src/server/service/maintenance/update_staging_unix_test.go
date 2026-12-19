// SPDX-License-Identifier: MIT
//go:build !windows

package maintenance

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestStagedUpdateReadersRejectFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "staged")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatalf("create staged FIFO: %v", err)
	}
	readers := []struct {
		name string
		read func() error
	}{
		{name: "binary", read: func() error {
			_, err := readStagedUpdateOwnedBy(path, uint32(os.Geteuid()))
			return err
		}},
		{name: "metadata", read: func() error {
			_, err := validateStagedMetadataOwnedBy(path, uint32(os.Geteuid()))
			return err
		}},
	}
	for _, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			result := make(chan error, 1)
			go func() {
				result <- reader.read()
			}()
			select {
			case err := <-result:
				if err == nil {
					t.Fatal("FIFO was accepted as a staged regular file")
				}
			case <-time.After(time.Second):
				t.Fatal("opening staged FIFO blocked")
			}
		})
	}
}
