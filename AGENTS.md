# AGENTS.md

开源 Go runtime bridge（通过 stdio `stream-json` 连接宿主与 `nxs` / Claude Code 子进程）。

- 绝不实现 agent loop、直接调用模型 Provider 或引入闭源 `nexus-agent-sdk-go`（已由 `client/arch_test.go` 门禁）。
- 逐字段保留 Claude Code 原生 mixed-casing 线格式；所有可选 runtime 控制必须先定义公开 `Capability` 并经 `Supports(...)` 守卫。
- Go 文件不设机械行数上限，按业务内聚与平台 build tag 边界决定拆合。
- 验证命令：`go test ./...`、`go vet ./...` 与 `CGO_ENABLED=0 GOOS={linux,darwin,windows} go build ./...`。
