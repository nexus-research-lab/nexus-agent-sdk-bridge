# AGENTS.md

Open-source Go runtime bridge between a Nexus host and a runtime subprocess (`nxs` or Claude Code) over stdio `stream-json`.

## Irreducible Boundaries & Judgment Calls

- **Scope**: Bridge owns only public wire contracts, process lifecycle, and stdio transport. Never implement an agent loop, call model providers, or depend on closed-source `nexus-agent-sdk-go` (enforced by `client/arch_test.go`).
- **Wire casing**: Preserve Claude Code's native mixed-casing schema field-by-field (`protocol/`). Never introduce global snake/camel converters or bulk-rename fields by appearance.
- **Capability before control**: Every new runtime-specific control must define a public `Capability` first and check `Supports(...)`; hosts must never branch on runtime name.
- **Honest process-cleanup claims**: Never claim Unix session cleanup proves detached descendants or host leases are gone, or that Windows `CREATE_SUSPENDED` + Job binding is atomic across a host crash before bind.
- **Verification**: Run `go test ./...`, `go vet ./...`, and `CGO_ENABLED=0 GOOS={linux,darwin,windows} go build ./...`.
- **Hygiene**: Sync `CHANGELOG.md`, `README.md`, and `README_zh.md` on user-visible changes; keep READMEs minimal (full API in GoDoc, runtime differences in `docs/runtime-contract.md`). Write Chinese comments explaining intent and boundaries. Run `gofmt`. Commit messages use an emoji prefix + English summary.
