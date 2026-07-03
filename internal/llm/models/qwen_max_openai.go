package models

import "dolphin/internal/llm"

func init() {
	llm.RegisterModelProvider("qwen3.7-max/openai", NewOpenAIProvider("qwen3.7-max"))
}
