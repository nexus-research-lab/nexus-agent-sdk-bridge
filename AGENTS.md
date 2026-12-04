# AGENTS.md

Open-source Go runtime bridge (`nxs` / Claude Code over stdio `stream-json`).

- Never implement an agent loop, call model providers, or import `nexus-agent-sdk-go`.
- Preserve Claude Code's native mixed-casing wire schema; gate every runtime control via `Capability` + `Supports(...)`.
- Verify with `go test ./...`, `go vet ./...`, and `CGO_ENABLED=0 GOOS={linux,darwin,windows} go build ./...`.
