# ZUFEAgentProxy

ZUFEAgent 平台的本地代理，让支持 OpenAI Chat Completions 的客户端接入平台并调用本地工具。

## 启动代理

从 [GitHub Releases](https://github.com/chail233/ZUFEAgentProxy/releases/latest) 下载对应系统的压缩包，解压后在该目录运行。

- Windows（PowerShell）运行 `.\ZUFEAgentProxy.exe`
- Linux 运行 `./ZUFEAgentProxy`

首次启动会生成 `config.json`。如需修改监听地址或端口，调整 `host` 和 `port` 后重启代理。

## 配置客户端

保持代理运行，在客户端选择 **OpenAI Chat Completions**。

| 配置项 | 设置 |
| --- | --- |
| Base URL | `http://127.0.0.1:4433/v1` |
| API Key | 你的 ZUFEAgent 平台密钥 |
| 模型 | 手动填写平台支持的模型名称 |
| 流式输出 | 可开启，支持模拟流式（SSE） |
| 工具调用 | 按需开启 |

开启流式输出后，代理会等待上游返回完整回答并完成工具校验，再将整条回答作为一个 SSE 事件发送，最后发送 `[DONE]`。这不会缩短首字等待时间。设置 `stream_options.include_usage: true` 时，如果上游提供了用量数据，代理会在 `[DONE]` 前单独发送用量事件。
