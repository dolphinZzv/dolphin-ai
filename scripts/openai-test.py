#!/usr/bin/env python3
"""测试 OpenAI API 兼容性"""

import argparse
import json
import os
import sys
import time
import ssl
import urllib.request
import urllib.error


def mask_sensitive(value):
    """对敏感信息脱敏"""
    if not value:
        return value
    if len(value) > 12:
        return value[:8] + "****" + value[-4:]
    return "****"


def pretty_headers(headers, indent=0):
    """格式化 HTTP 头部，敏感字段脱敏"""
    mask_keys = {"authorization", "x-api-key", "api-key"}
    pad = "  " * indent
    items = list(headers.items())
    if not items:
        return f"{pad}  (none)"
    lines = []
    for i, (k, v) in enumerate(items):
        prefix = "├─" if i < len(items) - 1 else "└─"
        if k.lower() in mask_keys and v:
            v = mask_sensitive(v)
        lines.append(f"{pad}  {prefix} {k}: {v}")
    return "\n".join(lines)


def pretty_json(obj, max_len=800):
    """格式化 JSON，过长则截断"""
    text = json.dumps(obj, ensure_ascii=False, indent=2)
    if len(text) > max_len:
        text = text[:max_len] + "\n    ... (truncated)"
    return text


def extract_content(body):
    """从 OpenAI 兼容响应中提取回复内容"""
    try:
        msg = body["choices"][0]["message"]
    except (KeyError, IndexError):
        return None

    # 优先取 content，如果没有则看 reasoning_content
    content = msg.get("content") or msg.get("reasoning_content")
    if content:
        # reasoning_content 通常较长且含思考过程，截断展示
        if len(content) > 200:
            return content[:200] + "... (reasoning_content, truncated)"
        return content
    return None


def main():
    parser = argparse.ArgumentParser(
        description="测试 OpenAI API 兼容性",
        formatter_class=argparse.RawDescriptionHelpFormatter,
        epilog=(
            "示例:\n"
            "  %(prog)s https://api.openai.com/v1 gpt-4o\n"
            "  %(prog)s https://api.openai.com/v1 gpt-4o -v\n"
            "  %(prog)s https://my-proxy.example.com/v1 gpt-4o-mini -k sk-xxx"
        ),
    )
    parser.add_argument("url", help="API 端点地址，例如 https://api.openai.com/v1")
    parser.add_argument("model", help="模型名称，例如 gpt-4o")
    parser.add_argument("--api-key", "-k", help="API Key（默认从 OPENAI_API_KEY 环境变量读取）")
    parser.add_argument("--prompt", "-p", default="Hello, say hi in one word.", help="测试提示词")
    parser.add_argument("--verbose", "-v", action="store_true", help="显示 HTTP 请求/响应详细信息")
    args = parser.parse_args()

    api_key = args.api_key or os.environ.get("OPENAI_API_KEY", "")
    url = args.url.rstrip("/")
    model = args.model
    prompt = args.prompt

    # ── 构建请求 ──
    body_payload = {
        "model": model,
        "messages": [{"role": "user", "content": prompt}],
        "max_tokens": 50,
    }
    payload_bytes = json.dumps(body_payload).encode("utf-8")
    request_url = f"{url}/chat/completions"
    request_headers = [
        ("Content-Type", "application/json"),
        ("Authorization", f"Bearer {api_key}"),
    ]

    print(f"🔍 测试 OpenAI API 兼容...")
    print(f"  端点: {url}")
    print(f"  模型: {model}")

    # ── Verbose: 打印请求详情 ──
    if args.verbose:
        print()
        print(f"  ╭─ Request ──────────────────────────────────")
        print(f"  ├─ POST {request_url}")
        print(f"  ├─ Headers:")
        print(pretty_headers(dict(request_headers), indent=1))
        print(f"  ├─ Body:")
        for line in pretty_json(body_payload).split("\n"):
            print(f"  │  {line}")
        print(f"  ╰────────────────────────────────────────────")

    req = urllib.request.Request(
        request_url,
        data=payload_bytes,
        headers=dict(request_headers),
        method="POST",
    )

    # 内置跳过 SSL 证书验证
    ctx = ssl.create_default_context()
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE

    # ── 发送请求 ──
    start = time.time()
    raw = None
    resp_status = None
    resp_headers = None

    try:
        with urllib.request.urlopen(req, context=ctx, timeout=30) as resp:
            raw = resp.read()
            body = json.loads(raw)
            resp_status = resp.status
            resp_headers = dict(resp.headers)

        elapsed = (time.time() - start) * 1000
        content = extract_content(body)

        if content:
            print()
            print(f"  ✅ OpenAI API 兼容测试通过")
            print(f"  ├─ 端点: {url}")
            print(f"  ├─ 模型: {model}")
            print(f"  ├─ 响应: {content}")
            print(f"  └─ 耗时: {elapsed:.0f}ms")
        else:
            print()
            print(f"  ⚠️  OpenAI API 响应异常")
            print(f"  ├─ 端点: {url}")
            print(f"  ├─ 模型: {model}")
            print(f"  └─ 提示: 响应中未找到 content 字段，finish_reason={body.get('choices',[{}])[0].get('finish_reason','?')}")

        # ── Verbose: 打印响应详情 ──
        if args.verbose:
            print()
            print(f"  ╭─ Response ─────────────────────────────────")
            print(f"  ├─ Status: {resp_status}")
            print(f"  ├─ Headers:")
            print(pretty_headers(resp_headers, indent=1))
            print(f"  ├─ Body:")
            for line in pretty_json(body).split("\n"):
                print(f"  │  {line}")
            print(f"  ╰───────────────────────────────────────────")

    except urllib.error.HTTPError as e:
        elapsed = (time.time() - start) * 1000
        try:
            err_body = json.loads(e.read())
        except Exception:
            err_body = {"raw": str(e)}

        print()
        print(f"  ❌ OpenAI API 兼容测试失败")
        print(f"  ├─ 端点: {url}")
        print(f"  ├─ 模型: {model}")
        print(f"  ├─ 状态码: {e.code}")

        err_msg = err_body.get("error", {}).get("message", json.dumps(err_body, ensure_ascii=False))
        print(f"  └─ 错误: {err_msg}")

        if args.verbose:
            print()
            print(f"  ╭─ Error Response ───────────────────────────")
            print(f"  ├─ Status: {e.code}")
            if e.headers:
                print(f"  ├─ Headers:")
                print(pretty_headers(dict(e.headers), indent=1))
            print(f"  ├─ Body:")
            for line in pretty_json(err_body).split("\n"):
                print(f"  │  {line}")
            print(f"  ╰───────────────────────────────────────────")
        sys.exit(1)

    except Exception as e:
        elapsed = (time.time() - start) * 1000
        print()
        print(f"  ❌ OpenAI API 兼容测试失败")
        print(f"  ├─ 端点: {url}")
        print(f"  ├─ 模型: {model}")
        print(f"  ├─ 耗时: {elapsed:.0f}ms")
        print(f"  └─ 错误: {e}")
        if raw:
            snippet = raw.decode("utf-8", errors="replace")[:500]
            print(f"  └─ 原始响应: {snippet}")
        sys.exit(1)


if __name__ == "__main__":
    main()
