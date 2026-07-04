# Scripts - API 兼容性测试工具

该目录包含一组用于测试 LLM API 兼容性的 Python 脚本。

## 脚本列表

| 脚本 | 用途 | 协议 |
|------|------|------|
| `openai-test.py` | 测试 OpenAI API 兼容性 | `POST /chat/completions` |
| `anthropic-test.py` | 测试 Anthropic API 兼容性 | `POST /messages` |

## 使用方法

### 基础用法

两个脚本都接受 **端点 URL** 和 **模型名称** 作为必选参数：

```bash
# 测试 OpenAI 兼容
./scripts/openai-test.py https://api.openai.com/v1 gpt-4o

# 测试 Anthropic 兼容
./scripts/anthropic-test.py https://api.anthropic.com/v1 claude-sonnet-4-20250514
```

### 参数说明

| 参数 | 简写 | 说明 | 默认值 |
|------|------|------|--------|
| `url` | — | API 端点地址（必填） | — |
| `model` | — | 模型名称（必填） | — |
| `--api-key` | `-k` | API Key | 环境变量 `OPENAI_API_KEY` / `ANTHROPIC_API_KEY` |
| `--prompt` | `-p` | 测试提示词 | `"Hello, say hi in one word."` |
| `--insecure` | `-i` | 跳过 SSL 证书验证 | 关闭 |

### 示例

#### 1. 基本连通性测试

```bash
export OPENAI_API_KEY="sk-xxx"

./scripts/openai-test.py https://api.openai.com/v1 gpt-4o
```

输出示例：
```
🔍 测试 OpenAI API 兼容...
  端点: https://api.openai.com/v1
  模型: gpt-4o

✅ OpenAI API 兼容测试通过
├─ 端点: https://api.openai.com/v1
├─ 模型: gpt-4o
├─ 状态码: 200
├─ 响应: Hi!
└─ 耗时: 890ms
```

#### 2. 测试自定义端点（如代理、自部署）

```bash
./scripts/openai-test.py https://my-proxy.example.com/v1 gpt-4o-mini --insecure
```

```bash
./scripts/anthropic-test.py https://my-proxy.example.com/v1 claude-sonnet-4-20250514 -k "my-key"
```

#### 3. 自定义测试提示

```bash
./scripts/openai-test.py https://api.openai.com/v1 gpt-4o -p "Translate hello to Chinese"
```

### 测试项

两个脚本会自动检测以下内容：

| 检查项 | 说明 |
|--------|------|
| ✅ TCP 连接 | 端点是否可达 |
| ✅ TLS/SSL | 证书是否有效（`--insecure` 可跳过验证） |
| ✅ 认证 | API Key 是否正确 |
| ✅ 模型可用性 | 指定模型是否可用 |
| ✅ 请求/响应格式 | 协议兼容性 |
| ⏱ 响应耗时 | 端到端延迟（毫秒） |

### 退出码

| 退出码 | 含义 |
|--------|------|
| `0` | 测试通过 |
| `1` | 测试失败（连接错误、认证失败、协议不匹配等） |
