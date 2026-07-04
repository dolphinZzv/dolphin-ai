package tool

import "dolphin/internal/i18n"

func init() {
	i18n.Register("tool",
		"en", i18n.Dict{
			// general
			"not_found":      "tool %q not found",
			"invalid_args":   "invalid args: %s",
			"connect_failed": "failed to connect: %s",
			"loaded_from":    "loaded %d tools from %s",
			"timed_out":      "tool execution timed out",

			// shell
			"shell_desc":          "Execute a shell command locally or on a remote host via SSH. When host is empty, runs locally. Supports key-based and password-based SSH auth.",
			"shell_cmd_required":  "command is required",
			"shell_remote_suffix": " (target: %s)",
			"shell_remote_desc":   "Execute a shell command on %s via SSH",

			// brain tools
			"brain_read_desc":     "Read a file from the brain (long-term memory) directory",
			"brain_write_desc":    "Write content to a file in the brain directory",
			"brain_list_desc":     "List all .md files in the brain directory",
			"brain_log_desc":      "View recent git commit history of the brain",
			"brain_path_required": "path is required",
			"brain_read_failed":   "brain read failed: %s",
			"brain_write_failed":  "brain write failed: %s",
			"brain_written":       "written to brain: %s",
			"brain_list_failed":   "brain list failed: %s",
			"brain_empty":         "(empty)",
			"brain_log_failed":    "brain log failed: %s",
			"brain_no_commits":    "(no commits)",

			// skill tools
			"skill_create_desc":   "Create a new skill. Args: {name, description?, prompt?, tools?}",
			"skill_search_desc":   "Search for skills by query",
			"skill_load_desc":     "Load/enable a skill by name",
			"skill_update_desc":   "Update an existing skill",
			"skill_delete_desc":   "Delete a skill by name",
			"skill_invalid_def":   "invalid skill definition: %s",
			"skill_name_required": "skill name is required",
			"skill_save_failed":   "failed to save skill: %s",
			"skill_created":       "skill '%s' created",
			"skill_not_found":     "skill not found: %s",
			"skill_loaded":        "skill '%s' loaded",
			"skill_updated":       "skill '%s' updated",
			"skill_update_failed": "failed to update: %s",
			"skill_deleted":       "skill '%s' deleted",
			"skill_delete_failed": "failed to delete: %s",

			// scheduler tools
			"scheduler_create_desc": "Create a scheduled task. Args: {name, schedule, command}",
			"scheduler_list_desc":   "List all scheduled tasks with their status",
			"scheduler_delete_desc": "Delete a scheduled task by ID. Args: {id}",
			"scheduler_delay_desc":  "Schedule a one-shot delayed task. Args: {name, delay, command}",
			"scheduler_create_fail": "failed to create task: %s",
			"scheduler_created":     "task %q created (id: %s)",
			"scheduler_none":        "no scheduled tasks",
			"scheduler_delete_fail": "failed to delete: %s",
			"scheduler_deleted":     "task deleted",

			// meta MCP catalog
			"mcp_search_desc": "Search the MCP catalog for servers matching a query. Args: {query}",
			"mcp_load_desc":   "Connect to an MCP server by URL. Args: {url}",

			// command tools
			"commands_list_desc":   "List all available commands with their description and status",
			"command_upsert_desc":  "Create, update, or delete a command by name. If only name is provided, deletes. Args: {name, description?, content?}",
			"command_toggle_desc":  "Enable or disable a command. Args: {name, enabled}",
			"command_execute_desc": "Read and return a command's content for the LLM to execute. Args: {name}",

			// subscription tools
			"subscription_list_desc":   "List all subscriptions with their status and event patterns",
			"subscription_upsert_desc": "Create, update, or delete a subscription by name. If only name is provided, deletes. Args: {name, event_pattern?, description?, filter_path?, content?, enabled?}",
			"subscription_toggle_desc": "Enable or disable a subscription. Args: {name, enabled}",

			// skill upsert
			"skill_upsert_desc": "Create, update, or delete a skill by name. If only name is provided, deletes. Args: {name, description?, prompt?, tools?, enabled?}",

			// permission tools
			"request_perm_desc": "Proactively request user permission before executing a tool. Call this when you need user approval for an operation that may require explicit consent, then wait for the result before proceeding.",
			"suggest_desc":      "Suggest a follow-up question or action for the user to take next",

			// agent mesh tools
			"spawn_agent_desc":       "Spawn a temporary child agent for a specialized task and delegate to it. The child is auto-destroyed when the task finishes. Use for parallel sub-tasks or when no existing agent has the needed capability.",
			"delegate_to_agent_desc": "Delegate a task to another AI agent. Use when a sub-task needs specialized capabilities (code review, security scan, data analysis) or parallel processing.",

			// event tools
			"emit_event_desc": "Emit a named event with optional data to the Dolphin event bus",

			"web_search_desc": "Search the web using DuckDuckGo. Args: {query}",
		},
		"zh", i18n.Dict{
			// general
			"not_found":      "工具 %q 未找到",
			"invalid_args":   "无效参数: %s",
			"connect_failed": "连接失败: %s",
			"loaded_from":    "已从 %2$s 加载 %1$d 个工具",
			"timed_out":      "工具执行超时",

			// shell
			"shell_desc":          "通过 SSH 在本地或远程主机上执行 shell 命令。未提供 host 时本地执行。支持密钥和密码认证。",
			"shell_cmd_required":  "必须提供命令",
			"shell_remote_suffix": "（目标: %s）",
			"shell_remote_desc":   "在 %s 上通过 SSH 执行 shell 命令",

			// brain tools
			"brain_read_desc":     "从大脑（长期记忆）目录读取文件",
			"brain_write_desc":    "向大脑目录中的文件写入内容",
			"brain_list_desc":     "列出大脑目录中的所有 .md 文件",
			"brain_log_desc":      "查看大脑最近的 git 提交历史",
			"brain_path_required": "必须提供路径",
			"brain_read_failed":   "大脑读取失败: %s",
			"brain_write_failed":  "大脑写入失败: %s",
			"brain_written":       "已写入大脑: %s",
			"brain_list_failed":   "大脑列表失败: %s",
			"brain_empty":         "（空）",
			"brain_log_failed":    "大脑日志失败: %s",
			"brain_no_commits":    "（无提交）",

			// skill tools
			"skill_create_desc":   "创建新技能。参数: {name, description?, prompt?, tools?}",
			"skill_search_desc":   "搜索技能",
			"skill_load_desc":     "加载/启用技能",
			"skill_update_desc":   "更新已有技能",
			"skill_delete_desc":   "按名称删除技能",
			"skill_invalid_def":   "无效的技能定义: %s",
			"skill_name_required": "必须提供技能名称",
			"skill_save_failed":   "保存技能失败: %s",
			"skill_created":       "技能 '%s' 已创建",
			"skill_not_found":     "技能未找到: %s",
			"skill_loaded":        "技能 '%s' 已加载",
			"skill_updated":       "技能 '%s' 已更新",
			"skill_update_failed": "更新失败: %s",
			"skill_deleted":       "技能 '%s' 已删除",
			"skill_delete_failed": "删除失败: %s",

			// scheduler tools
			"scheduler_create_desc": "创建定时任务。参数: {name, schedule, command}",
			"scheduler_list_desc":   "列出所有定时任务及其状态",
			"scheduler_delete_desc": "按 ID 删除定时任务。参数: {id}",
			"scheduler_delay_desc":  "创建一次性延迟任务。参数: {name, delay, command}",
			"scheduler_create_fail": "创建任务失败: %s",
			"scheduler_created":     "任务 %q 已创建（ID: %s）",
			"scheduler_none":        "没有定时任务",
			"scheduler_delete_fail": "删除失败: %s",
			"scheduler_deleted":     "任务已删除",

			// meta MCP catalog
			"mcp_search_desc": "搜索 MCP 目录，查找匹配的服务器。参数: {query}",
			"mcp_load_desc":   "通过 URL 连接 MCP 服务器。参数: {url}",

			// command tools
			"commands_list_desc":   "列出所有可用命令及其描述和状态",
			"command_upsert_desc":  "创建、更新或删除命令。仅提供名称则删除。参数: {name, description?, content?}",
			"command_toggle_desc":  "启用或禁用命令。参数: {name, enabled}",
			"command_execute_desc": "读取并返回命令内容供 LLM 执行。参数: {name}",

			// subscription tools
			"subscription_list_desc":   "列出所有订阅及其状态和事件模式",
			"subscription_upsert_desc": "创建、更新或删除订阅。仅提供名称则删除。参数: {name, event_pattern?, description?, filter_path?, content?, enabled?}",
			"subscription_toggle_desc": "启用或禁用订阅。参数: {name, enabled}",

			// skill upsert
			"skill_upsert_desc": "创建、更新或删除技能。仅提供名称则删除。参数: {name, description?, prompt?, tools?, enabled?}",

			// permission tools
			"request_perm_desc": "在执行工具前主动请求用户授权。当需要用户明确同意时才调用，等待结果后再继续。",
			"suggest_desc":      "向用户建议后续问题或操作",

			// agent mesh tools
			"spawn_agent_desc":       "创建一个临时子 Agent 执行专业任务。任务完成后自动销毁。适用于并行子任务或没有现成 Agent 具备所需能力时。",
			"delegate_to_agent_desc": "将任务委派给另一个 AI Agent。适用于子任务需要专业能力（代码审查、安全扫描、数据分析）或并行处理时。",

			// event tools
			"emit_event_desc": "向 Dolphin 事件总线发送命名事件（可选携带数据）",

			"web_search_desc": "使用 DuckDuckGo 搜索网页。参数: {query}",
		},
	)
}
