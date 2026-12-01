package transport

import (
	"slices"
	"testing"
)

func TestBuildProcessEnvScrubsAmbientW3CTraceContextUnlessExplicit(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"TRACEPARENT=00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"TRACESTATE=vendor=stale",
	}

	scrubbed := buildEnvironmentForPlatformWithPolicy(base, nil, nil, EnvInheritDefault, "", ControlWireDialectNXS, "linux")
	for _, entry := range scrubbed {
		if entry == "TRACEPARENT=00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01" ||
			entry == "TRACESTATE=vendor=stale" {
			t.Fatalf("ambient trace context leaked into child env: %q", entry)
		}
	}

	explicit := buildEnvironmentForPlatformWithPolicy(base, map[string]string{
		"TRACEPARENT": "00-11111111111111111111111111111111-2222222222222222-01",
		"TRACESTATE":  "nexus=active",
	}, nil, EnvInheritDefault, "", ControlWireDialectNXS, "linux")
	if !slices.Contains(explicit, "TRACEPARENT=00-11111111111111111111111111111111-2222222222222222-01") ||
		!slices.Contains(explicit, "TRACESTATE=nexus=active") {
		t.Fatalf("explicit trace context not projected into child env: %#v", explicit)
	}
}
