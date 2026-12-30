# ZUFEAgentProxy

ZUFEAgent 平台的代理，仅支持非流式 `POST /v1/chat/completions`。

## 使用方法

安装 Go 1.27，在项目目录运行以下命令。

```sh
go run .
```

在 OpenAI 兼容客户端中选择 Chat Completions 模式，关闭流式输出，手动填写模型名，并配置以下两项。

- **Base URL** 设为 `http://127.0.0.1:4433/v1`
- **API Key** 填写你的 ZUFEAgent 平台密钥

即使客户端发送 `stream: true`，代理也会改为非流式请求并返回完整 JSON。

工具调用使用 Chat Completions 的 `function` 格式。代理会将工具定义写入系统提示词，并把模型输出的 `<tool_call>` 转回 `tool_calls`。工具由客户端执行，下一轮请带上原调用消息和对应的 `role: "tool"` 结果。

首次启动会自动生成 `config.json`。如需更改监听地址或端口，修改 `host` 和 `port` 后重启代理。
