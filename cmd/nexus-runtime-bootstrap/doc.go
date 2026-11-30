// Command nexus-runtime-bootstrap 是 macOS 显式监督传输使用的受控引导入口。
//
// 它验证固定宿主的内核 audit identity，经控制连接接收限长启动请求与三个标准管道，
// 随后在显式环境中原地 exec 目标 runtime。
package main
