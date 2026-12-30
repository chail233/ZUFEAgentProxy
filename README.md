# ZUFEAgentProxy

ZUFEAgent 平台的代理，仅转发 `POST /v1/chat/completions`，支持普通和流式响应。

## 使用方法

安装 Go 1.27，在项目目录运行以下命令。

```sh
go run .
```

在 OpenAI 兼容客户端中选择 Chat Completions 模式，手动填写模型名，并配置以下两项。

- **Base URL** 设为 `http://127.0.0.1:4433/v1`
- **API Key** 填写你的 ZUFEAgent 平台密钥

首次启动会自动生成 `config.json`。如需更改监听地址或端口，修改 `host` 和 `port` 后重启代理。
