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
| 流式输出 | 关闭 |
| 工具调用 | 按需开启 |
