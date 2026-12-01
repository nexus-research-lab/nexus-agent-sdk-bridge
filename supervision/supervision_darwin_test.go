//go:build darwin && cgo

package supervision

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type noopHost struct {
	reserved bool
}

func (h *noopHost) Reserve(context.Context, Intent) (Paths, error) {
	h.reserved = true
	return Paths{}, nil
}
func (*noopHost) Publish(context.Context, Intent, []byte) error        { return nil }
func (*noopHost) Register(context.Context, Intent, Registration) error { return nil }
func (*noopHost) ClaimRelease(context.Context, Intent) error           { return nil }
func (*noopHost) Finish(context.Context, Intent, *Evidence) error      { return nil }

func TestLaunchctlOutputBoundSurvivesCopy(t *testing.T) {
	var output boundedOutput
	if _, err := io.Copy(&output, strings.NewReader(strings.Repeat("x", (1<<20)+1))); err == nil {
		t.Fatal("unbounded command output accepted")
	}
	if len(output.String()) > 1<<20 {
		t.Fatal("command output retained past limit")
	}
}

func TestCanceledStartNeverReservesIntent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	host := &noopHost{}
	process, err := Start(ctx, Config{Host: host}, Command{})
	if !errors.Is(err, context.Canceled) || process != nil || host.reserved {
		t.Fatalf("canceled admission: %v, process=%v, reserved=%v", err, process, host.reserved)
	}
}
