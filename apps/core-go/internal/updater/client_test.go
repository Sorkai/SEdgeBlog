package updater

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestClientMapsMissingSocketToUnavailable(t *testing.T) {
	c := NewClient(filepath.Join(t.TempDir(), "missing.sock"))
	if _, err := c.Status(context.Background()); !errors.Is(err, Unavailable) {
		t.Fatalf("Status err = %v, want Unavailable", err)
	}
}

func TestClientRunValidatesRunID(t *testing.T) {
	c := NewClient(filepath.Join(t.TempDir(), "missing.sock"))
	for _, bad := range []string{"", " ", "../secret", "run?foo=1", "run#frag"} {
		_, err := c.Run(context.Background(), bad)
		var typed *Error
		if !errors.As(err, &typed) || typed.Code != "INVALID_RUN" {
			t.Fatalf("Run(%q) err = %v, want INVALID_RUN", bad, err)
		}
	}
}
