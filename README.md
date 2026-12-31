# ZUFEAgentProxy

将 ZUFEAgent 平台的 Chat Completions API 转换为支持客户端 Function Calling 的 OpenAI 兼容接口。基于 Go 实现，无需在 ZUFEAgent 平台上逐个注册客户端工具。

代理将工具定义写入提示词，将模型输出的工具调用转换成 `tool_calls`；由客户端实际执行工具，再将工具结果随对话历史送回代理。工具可以保留在客户端所在的机器上，不需要为这些工具建立公网 MCP 或 HTTP 服务。

> 本项目不是独立的模型服务，也不是完整的 OpenAI API 实现。使用时仍需要可用的 ZUFEAgent 平台 API Key 及模型配置。

## 下载与启动

从 [GitHub Releases](https://github.com/chail233/ZUFEAgentProxy/releases/latest) 下载对应系统和架构的压缩包。预编译二进制无需安装 Go。

| 系统 | x86-64（Intel / AMD） | ARM64 |
| --- | --- | --- |
| Windows | `ZUFEAgentProxy_windows_amd64.zip` | `ZUFEAgentProxy_windows_arm64.zip` |
| Linux | `ZUFEAgentProxy_linux_amd64.tar.gz` | `ZUFEAgentProxy_linux_arm64.tar.gz` |

Release 中附有 `SHA256SUMS.txt`，可用于校验下载的压缩包。

### Windows

解压 ZIP 文件，在解压后的目录打开 PowerShell，运行：

```powershell
.\ZUFEAgentProxy.exe
```

### Linux

以 x86-64 为例，执行：

```bash
tar -xzf ZUFEAgentProxy_linux_amd64.tar.gz
chmod +x ./ZUFEAgentProxy
./ZUFEAgentProxy
```

首次启动将在**当前工作目录**自动生成 `config.json`，并监听 `http://127.0.0.1:4433`。保持程序运行，按 Ctrl+C 停止。

## 客户端配置

在支持 OpenAI Chat Completions 和 Function Calling 的客户端或 Agent 中配置：

| 配置项 | 值 |
| --- | --- |
| API 格式 | OpenAI Chat Completions |
| Base URL | `http://127.0.0.1:4433/v1` |
| API Key | 你自己的 ZUFEAgent 平台 API Key |
| Model | 手动填写平台接受的模型名称或标识 |
| Streaming / 流式输出 | 关闭 |
| Tools / Function Calling | 按需开启 |

如果客户端要求填写完整的请求地址，则使用 `http://127.0.0.1:4433/v1/chat/completions`。

代理透传客户端提供的 `Authorization: Bearer ...` 请求头，不生成或保存 API Key。在代理与客户端分属不同机器时，Base URL 应改为客户端可访问的代理地址。

### 测试请求

Linux（Bash）：

```bash
read -rsp 'ZUFEAgent API Key: ' ZUFE_API_KEY; echo
curl -sS http://127.0.0.1:4433/v1/chat/completions \
  -H "Authorization: Bearer $ZUFE_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"YOUR_MODEL","messages":[{"role":"user","content":"你好"}],"stream":false}'
unset ZUFE_API_KEY
```

Windows（PowerShell）：

```powershell
$key = Read-Host 'ZUFEAgent API Key' -AsSecureString
$token = [System.Net.NetworkCredential]::new('', $key).Password
$body = @{
    model = 'YOUR_MODEL'
    messages = @(@{ role = 'user'; content = '你好' })
    stream = $false
} | ConvertTo-Json -Depth 10
Invoke-RestMethod -Uri 'http://127.0.0.1:4433/v1/chat/completions' `
    -Method Post -Headers @{ Authorization = "Bearer $token" } `
    -ContentType 'application/json; charset=utf-8' -Body $body
Remove-Variable token, key
```

将 `YOUR_MODEL` 替换为平台接受的模型名称或标识。成功时返回完整的 Chat Completions JSON 对象。

## 工具调用原理

```text
客户端 Agent
    │  messages + tools / tool_choice
    ▼
ZUFEAgentProxy
    │  转换工具定义和历史消息为文本提示
    ▼
ZUFEAgent 平台
    │  模型生成文本（可能包含 <tool_call>）
    ▼
ZUFEAgentProxy
    │  验证函数名及 JSON Schema 参数，转换成 tool_calls
    ▼
客户端 Agent
    └─ 执行本地工具，追加 assistant 消息和 role: "tool" 结果，
       连同对话历史发起下一次请求
```

例如客户端向 `POST /v1/chat/completions` 发送：

```json
{
  "model": "YOUR_MODEL",
  "messages": [
    {"role": "user", "content": "计算 2 加 3"}
  ],
  "stream": false,
  "tools": [
    {
      "type": "function",
      "function": {
        "name": "add",
        "description": "计算两个整数之和",
        "parameters": {
          "type": "object",
          "properties": {
            "a": {"type": "integer"},
            "b": {"type": "integer"}
          },
          "required": ["a", "b"],
          "additionalProperties": false
        }
      }
    }
  ],
  "tool_choice": "auto"
}
```

若模型按提示生成有效调用，代理会在响应的 `choices[].message.tool_calls` 中返回标准函数调用对象（含调用 ID、函数名称及 JSON 字符串形式的 arguments），并将 `finish_reason` 设为 `tool_calls`。客户端执行 `add` 后，需保留返回的 assistant 消息，并追加包含相同 `tool_call_id` 和执行结果的 `role: "tool"` 消息。

- 支持 `function` 类型工具、`tool_choice`（auto / none / required / 指定函数）与 `parallel_tool_calls`。
- 代理可识别包住整个工具调用的 Markdown 代码块，也能解析字符串形式的 JSON 参数。工具调用校验失败或模型漏掉必选调用时，代理会附上纠错提示，最多重试两次。每次客户端请求最多触发三次模型请求，可能增加耗时和用量。
- 两次纠错后仍然无效时，代理返回 `502 invalid_tool_call`。上游 HTTP 错误直接返回，不触发纠错重试。
- 代理不执行任何工具，也不提供 MCP Server。是否允许工具执行、如何执行，由客户端负责。
- 这是基于提示词的工具调用模拟，并非上游模型原生 Function Calling；遵循格式和调用效果取决于模型。客户端应保留权限确认和参数校验。

## 配置文件

默认生成的 `config.json`：

```json
{
  "host": "127.0.0.1",
  "port": 4433
}
```

修改监听地址或端口后，重启程序生效。

默认仅监听本机。若需要向其他设备开放，可将 `host` 改为可信网卡地址（或 `0.0.0.0`），并相应配置防火墙、访问控制和 HTTPS 反向代理。本程序自身没有独立的访问控制和 TLS，**不要直接将服务暴露到公网**。本地代理只需能向 ZUFEAgent 上游发出 HTTPS 请求。

上游地址内置为 `https://agent.zufe.edu.cn:30943/api`，实际转发至其 `/v1/chat/completions` 路径；当前版本不能通过配置文件修改上游地址。

## 兼容范围与常见问题

- 仅支持非流式 `POST /v1/chat/completions`。即使客户端发送 `stream: true`，代理仍会改为非流式，并返回完整 JSON 而非 SSE；请关闭客户端流式选项。
- 不提供 `GET /v1/models`、`/v1/responses`、`/v1/embeddings` 等其他接口。模型列表获取失败时请手动填写模型标识；仅支持 Responses API 的客户端不适用。
- **401 / 403**：检查平台 API Key 及访问权限。
- **404**：检查 Base URL、请求路径，以及客户端是否使用了不支持的接口。
- **400**：检查请求是否为 JSON 对象、函数定义和历史调用 ID 是否有效。
- **502**：检查网络与上游服务，或模型是否生成了无效工具调用、意外流式响应。
- 请求与成功响应的大小上限均为 32 MiB（不接受压缩请求体）。

## 从源码构建

需要 Go 1.27 或更新版本。

```bash
git clone https://github.com/chail233/ZUFEAgentProxy.git
cd ZUFEAgentProxy
go test ./...
go build -trimpath -ldflags="-s -w" -o ZUFEAgentProxy .
```

Windows 下可使用 `go build -trimpath -ldflags="-s -w" -o ZUFEAgentProxy.exe .`，或直接运行 `go run .`。
