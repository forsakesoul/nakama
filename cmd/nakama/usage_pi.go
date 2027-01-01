package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"time"
)

type piTokens struct {
	Input   int64 `json:"input"`
	Output  int64 `json:"output"` // 已含 reasoning
	Read    int64 `json:"cacheRead"`
	Write   int64 `json:"cacheWrite"`
	Write1h int64 `json:"cacheWrite1h"` // Write 的子集
}

// feedPi 解析 Pi 会话的一行。除助手回复外，独立 usage 记录、工具结果、压缩与分支小结也带用量。
// 分叉出的会话会复制旧记录，所以去重键不含文件路径。
func (p *parsedTranscript) feedPi(line []byte) {
	if !bytes.Contains(line, []byte(`"usage"`)) && !bytes.Contains(line, []byte(`"model_change"`)) {
		return
	}
	var row struct {
		Type      string    `json:"type"`
		ID        string    `json:"id"`
		Timestamp string    `json:"timestamp"`
		Model     string    `json:"model"`
		ModelID   string    `json:"modelId"`
		FromHook  bool      `json:"fromHook"`
		Usage     *piTokens `json:"usage"`
		Message   struct {
			Role          string    `json:"role"`
			Model         string    `json:"model"`
			ResponseModel string    `json:"responseModel"`
			ResponseID    string    `json:"responseId"`
			Usage         *piTokens `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		p.bad++
		return
	}
	u, model, id := row.Usage, "", ""
	// inferred 是这一行自己没写的模型：分叉只带一条分支，推断结果可能不同，不进去重键。
	inferred := ""
	switch row.Type {
	case "model_change":
		p.piModel = row.ModelID
		return
	case "message":
		u = row.Message.Usage
		if row.Message.Role == "assistant" {
			p.piModel = row.Message.Model
			model, id = row.Message.Model, row.Message.ResponseID
			if row.Message.ResponseModel != "" {
				model = row.Message.ResponseModel
			}
		} else if row.Message.Role != "toolResult" {
			return
		}
	case "usage":
		model = row.Model
	case "compaction", "branch_summary":
		// Pi 自带的小结用当时的会话模型；扩展生成的不知道用了什么。
		if !row.FromHook {
			inferred = p.piModel
		}
	default:
		return
	}
	if u == nil {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, row.Timestamp)
	if err != nil {
		p.bad++
		return
	}
	if id == "" {
		id = row.ID + "|" + row.Timestamp + "|" + model
	}
	model = cmp.Or(model, inferred, unknownModel)
	p.claude = append(p.claude, claudeEvent{at, usageRecord{id: "pi:" + id, at: at, model: model,
		u: tokenUsage{u.Input, u.Read, u.Write, u.Output}, write1h: u.Write1h}})
}
