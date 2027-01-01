// Package app 管理会话、历史、运行、权限、任务与存储。
// 宿主通过 Open 或 New 创建 Engine，通过 Session 和 Chat 进行对话。
// 指定 DataDir 时，同机多个 Engine 可共享 SQLite WAL 索引与按项目分组的 JSONL 会话。
package app
