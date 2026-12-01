package client

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/permission"
	"github.com/nexus-research-lab/nexus-agent-sdk-bridge/protocol"
)

func TestResultErrorTextPrecedenceAndAvoidsSuccess(t *testing.T) {
	tests := []struct {
		name   string
		result *protocol.ResultMessage
		want   string
	}{
		{
			name:   "nil result",
			result: nil,
			want:   "unknown error",
		},
		{
			name: "errors wins over result and subtype",
			result: &protocol.ResultMessage{
				IsError: true,
				Subtype: "error_during_execution",
				Result:  "fallback body",
				Errors:  []string{"rate limit", "retry later"},
			},
			want: "rate limit; retry later",
		},
		{
			name: "result text wins when errors empty and subtype is success",
			result: &protocol.ResultMessage{
				IsError: true,
				Subtype: "success",
				Result:  "Invalid API key",
			},
			want: "Invalid API key",
		},
		{
			name: "non-success subtype used when errors and result empty",
			result: &protocol.ResultMessage{
				IsError: true,
				Subtype: "error_max_turns",
			},
			want: "error_max_turns",
		},
		{
			name: "success subtype never returned as error reason",
			result: &protocol.ResultMessage{
				IsError: true,
				Subtype: "success",
			},
			want: "unknown error",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resultErrorText(tc.result); got != tc.want {
				t.Fatalf("resultErrorText() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCLIFlagEqualsBindingForDashLeadingValuesAndExtraArgValidation(t *testing.T) {
	options := NewOptions().
		WithCLIPath("nxs").
		WithModel("-weird-model").
		WithResume("-injected-flag").
		WithAdditionalDirectories("-dash-dir").
		WithExtraArgs(map[string]string{
			"custom-flag": "-flag-value",
			"normal-flag": "plain-value",
		})

	args := options.processConfig().Args
	for _, want := range []string{
		"--model=-weird-model",
		"--resume=-injected-flag",
		"--add-dir=-dash-dir",
		"--custom-flag=-flag-value",
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("args = %#v, want equals-bound flag %q", args, want)
		}
	}
	assertArgValue(t, args, "--normal-flag", "plain-value")

	for _, bad := range []string{"", "-leading", "--double", "bad=name", "has space", "bad\nname"} {
		t.Run("extra_arg_"+bad, func(t *testing.T) {
			if _, err := NewOptions().WithCLIPath("nxs").WithExtraArgs(map[string]string{bad: "x"}).normalized(); err == nil {
				t.Fatalf("expected invalid extra arg %q to fail validation", bad)
			}
		})
		t.Run("extra_bool_"+bad, func(t *testing.T) {
			if _, err := NewOptions().WithCLIPath("nxs").WithExtraBoolArgs(bad).normalized(); err == nil {
				t.Fatalf("expected invalid extra bool arg %q to fail validation", bad)
			}
		})
	}
}

func TestRestartReasonForReconfigureCoversRuntimeConfigUnsetEnvAndTraceContext(t *testing.T) {
	enable := true
	disable := false
	base := NewOptions().
		WithCLIPath("nxs").
		WithRuntime(RuntimeNXS).
		WithEnvInheritance(EnvInheritDefault).
		WithUnsetEnv("DATABASE_URL").
		WithTraceContext(TraceContext{
			TraceParent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		}).
		WithRuntimeConfig(&RuntimeConfig{
			Version: 1,
			Memory:  &RuntimeMemoryConfig{AutoMemoryExtraction: &enable},
		})
	normalizedBase, err := base.normalized()
	if err != nil {
		t.Fatal(err)
	}

	if reason, ok := restartReasonForReconfigure(normalizedBase, normalizedBase); ok {
		t.Fatalf("identical options returned restart reason %q", reason)
	}

	nextConfig := base.WithRuntimeConfig(&RuntimeConfig{
		Version: 1,
		Memory:  &RuntimeMemoryConfig{AutoMemoryExtraction: &disable},
	})
	normalizedNextConfig, err := nextConfig.normalized()
	if err != nil {
		t.Fatal(err)
	}
	if reason, ok := restartReasonForReconfigure(normalizedBase, normalizedNextConfig); !ok || reason != RestartReasonRuntimeConfigChanged {
		t.Fatalf("RuntimeConfig change reason=(%q, %v), want (%q, true)", reason, ok, RestartReasonRuntimeConfigChanged)
	}

	for name, mutated := range map[string]Options{
		"env_inheritance": base.WithEnvInheritance(EnvInheritMinimal),
		"unset_env":       base.WithUnsetEnv("DATABASE_URL", "OPENAI_API_KEY"),
		"trace_context": base.WithTraceContext(TraceContext{
			TraceParent: "00-11111111111111111111111111111111-2222222222222222-01",
		}),
	} {
		t.Run(name, func(t *testing.T) {
			normalizedNext, err := mutated.normalized()
			if err != nil {
				t.Fatal(err)
			}
			if reason, ok := restartReasonForReconfigure(normalizedBase, normalizedNext); !ok || reason != RestartReasonProcessEnvChanged {
				t.Fatalf("%s change reason=(%q, %v), want (%q, true)", name, reason, ok, RestartReasonProcessEnvChanged)
			}
		})
	}
}

func respondInitializeOnScriptedTransport(tr *scriptedTransport, sessionID string) {
	go func() {
		for msg := range tr.writes {
			if msg["type"] == "control_request" {
				requestID, _ := msg["request_id"].(string)
				tr.reads <- map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "success",
						"request_id": requestID,
						"response": map[string]any{
							"session_id": sessionID,
						},
					},
				}
				return
			}
		}
	}()
}

func TestShadowedPermissionToolsAndDiagnosticOnConnect(t *testing.T) {
	handler := func(context.Context, permission.Request) (permission.Decision, error) {
		return permission.Allow(nil, nil), nil
	}
	opts := NewOptions().
		WithCLIPath("nxs").
		WithPermissionHandler(handler).
		WithAllowedTools("Bash", "Bash(git status)", "Edit(*)", "WebFetch(domain:example.com)", "mcp__*", "*")

	got := ShadowedPermissionTools(opts)
	want := []string{"*", "Bash", "Edit(*)", "mcp__*"}
	if !slices.Equal(got, want) {
		t.Fatalf("ShadowedPermissionTools = %#v, want %#v", got, want)
	}

	// 无 PermissionHandler 时不报遮蔽。
	if none := ShadowedPermissionTools(NewOptions().WithAllowedTools("Bash", "*")); len(none) != 0 {
		t.Fatalf("ShadowedPermissionTools without handler = %#v, want empty", none)
	}

	var mu sync.Mutex
	var events []DiagnosticEvent
	tr := newScriptedTransport()
	respondInitializeOnScriptedTransport(tr, "sess-shadow")

	connectOpts := opts.
		WithTransport(tr).
		WithDiagnostics(func(event DiagnosticEvent) {
			mu.Lock()
			events = append(events, event)
			mu.Unlock()
		})
	session, err := NewSession(context.Background(), connectOpts)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())

	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, ev := range events {
		if ev.Component == "bridge.client" && ev.Event == "permission_handler_shadowed" {
			found = true
			shadowed, _ := ev.Attributes["shadowed_tools"].([]string)
			if !slices.Equal(shadowed, want) {
				t.Fatalf("diagnostic shadowed_tools = %#v, want %#v", shadowed, want)
			}
		}
	}
	if !found {
		t.Fatalf("expected permission_handler_shadowed diagnostic event, got %#v", events)
	}
}

func TestTraceContextValidationAndEnvProjection(t *testing.T) {
	valid := TraceContext{
		TraceParent: "00-4BF92F3577B34DA6A3CE929D0E0E4736-00F067AA0BA902B7-01",
		TraceState:  "congo=t61rcWkgMzE",
	}
	opts := NewOptions().WithCLIPath("nxs").WithTraceContext(valid)
	cfg := opts.processConfig()
	if cfg.Env["TRACEPARENT"] != strings.ToLower(valid.TraceParent) {
		t.Fatalf("TRACEPARENT = %q, want %q", cfg.Env["TRACEPARENT"], strings.ToLower(valid.TraceParent))
	}
	if cfg.Env["TRACESTATE"] != valid.TraceState {
		t.Fatalf("TRACESTATE = %q, want %q", cfg.Env["TRACESTATE"], valid.TraceState)
	}

	for _, bad := range []TraceContext{
		{TraceParent: "not-a-traceparent"},
		{TraceParent: "ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
		{TraceParent: "00-00000000000000000000000000000000-00f067aa0ba902b7-01"},
		{TraceParent: "00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01"},
		{TraceParent: valid.TraceParent, TraceState: "bad\nstate"},
	} {
		if _, err := NewOptions().WithCLIPath("nxs").WithTraceContext(bad).normalized(); err == nil {
			t.Fatalf("expected invalid TraceContext %+v to fail validation", bad)
		}
	}
}

func TestVerbatimPromptsStampsClientComposed(t *testing.T) {
	tr := newScriptedTransport()
	respondInitializeOnScriptedTransport(tr, "sess-verbatim")

	session, err := NewSession(context.Background(), NewOptions().
		WithTransport(tr).
		WithVerbatimPrompts(true))
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(context.Background())

	if _, err := session.Send(context.Background(), "/compact should stay literal"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.SendMessage(context.Background(), protocol.NewUserTextMessage("/plan also literal")); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		select {
		case msg := <-tr.writes:
			if composed, _ := msg["client_composed"].(bool); !composed {
				t.Fatalf("write[%d] missing client_composed=true: %#v", i, msg)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for write[%d]", i)
		}
	}
}

func TestSessionStreamsBoundedRunEndCoordination(t *testing.T) {
	t.Run("closes immediately on result when idle", func(t *testing.T) {
		streams := newSessionStreams(8)
		streams.observeRunLifecycleMessage(protocol.ReceivedMessage{
			Type:   protocol.MessageTypeResult,
			Result: &protocol.ResultMessage{Subtype: "success"},
		}, time.Second)
		select {
		case <-streams.runEnded:
		default:
			t.Fatal("expected runEnded to close immediately when no background work is active")
		}
	})

	t.Run("defers close until inflight background task completes", func(t *testing.T) {
		streams := newSessionStreams(8)
		defer streams.stopRunEndTimer()

		streams.observeRunLifecycleMessage(protocol.ReceivedMessage{
			Type:        protocol.MessageTypeTaskStarted,
			TaskStarted: &protocol.TaskStartedMessage{TaskID: "bg-1", TaskType: "local_agent"},
		}, time.Second)
		streams.observeRunLifecycleMessage(protocol.ReceivedMessage{
			Type:   protocol.MessageTypeResult,
			Result: &protocol.ResultMessage{Subtype: "success"},
		}, time.Second)

		select {
		case <-streams.runEnded:
			t.Fatal("runEnded closed prematurely while background task was inflight")
		default:
		}

		streams.observeRunLifecycleMessage(protocol.ReceivedMessage{
			Type:             protocol.MessageTypeTaskNotification,
			TaskNotification: &protocol.TaskNotificationMessage{TaskID: "bg-1", Status: "completed"},
		}, time.Second)
		select {
		case <-streams.runEnded:
		default:
			t.Fatal("expected runEnded to close once inflight background task completed")
		}
	})

	t.Run("defers while session_state is running and closes on ceiling expiry", func(t *testing.T) {
		streams := newSessionStreams(8)
		defer streams.stopRunEndTimer()

		streams.observeRunLifecycleMessage(protocol.ReceivedMessage{
			Type:    protocol.MessageTypeSystem,
			Subtype: "session_state_changed",
			Raw:     map[string]any{"state": "running"},
		}, 40*time.Millisecond)
		streams.observeRunLifecycleMessage(protocol.ReceivedMessage{
			Type:   protocol.MessageTypeResult,
			Result: &protocol.ResultMessage{Subtype: "success"},
		}, 40*time.Millisecond)

		select {
		case <-streams.runEnded:
			t.Fatal("runEnded closed prematurely while session_state=running")
		default:
		}

		select {
		case <-streams.runEnded:
		case <-time.After(time.Second):
			t.Fatal("runEnded did not close after RunEndCeiling elapsed")
		}
	})

	t.Run("negative RunEndCeiling rejected", func(t *testing.T) {
		if _, err := NewOptions().WithCLIPath("nxs").WithRunEndCeiling(-time.Second).normalized(); err == nil {
			t.Fatal("expected negative RunEndCeiling to fail validation")
		}
	})
}

func TestRestartRequiredErrorMatchesErrRestartRequired(t *testing.T) {
	err := &RestartRequiredError{Reason: RestartReasonRuntimeConfigChanged}
	if !errors.Is(err, ErrRestartRequired) || !strings.Contains(err.Error(), string(RestartReasonRuntimeConfigChanged)) {
		t.Fatalf("unexpected RestartRequiredError: %v", err)
	}
}
