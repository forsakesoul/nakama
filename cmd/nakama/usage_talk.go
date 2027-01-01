package main

// 对话次数只数真人发出的消息：按记录的结构字段和开头排除工具结果、客户端与 Nakama 注入的提示，
// 从不因正文里出现某个词排除。

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type talkEvent struct {
	id string
	at time.Time
}

// injectedPrefixes 是客户端与工具以用户身份写进记录的开头。
var injectedPrefixes = []string{"<command-name>", "<command-message>", "<local-command-", "<bash-input>", "<bash-stdout>",
	"<task-notification>", "[Request interrupted", "[TEAM_UPDATE] ", "[HANDOFF] ", "[LONG_TASK_RESTORE "}

// mappingHead 识别以编组映射行开头的初始化与规则提示，两种语言都认（编组语言未必是当前语言）。
var mappingHead = sync.OnceValue(func() *regexp.Regexp {
	var forms []string
	for _, l := range []string{"zh", "en"} {
		form := regexp.QuoteMeta(Lin(l, "编组=%s；Owner="))
		forms = append(forms, strings.Replace(form, "%s", `[^\n]+?`, 1))
	}
	return regexp.MustCompile(`\A(?:` + strings.Join(forms, "|") + `)`)
})

// humanText：这段开头不是任何注入的提示。
func humanText(text string) bool {
	if _, ok := parsePromptHead(text); ok {
		return false
	}
	text = strings.TrimLeft(text, "\n")
	text = strings.TrimLeft(pastedOpenRe.ReplaceAllString(text, ""), "\n")
	return !slices.ContainsFunc(injectedPrefixes, func(p string) bool { return strings.HasPrefix(text, p) }) &&
		!mappingHead().MatchString(text)
}

type talkBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// talkBlocks 容忍内容不是数组：按没有内容处理。
type talkBlocks []talkBlock

func (b *talkBlocks) UnmarshalJSON(raw []byte) error {
	var out []talkBlock
	if json.Unmarshal(raw, &out) == nil {
		*b = out
	}
	return nil
}

func (p *parsedTranscript) talkID(id string) string {
	if id != "" {
		return id
	}
	return fmt.Sprintf("%s:%d", p.path, p.lines)
}

func (p *parsedTranscript) claudeTalk(line []byte) {
	if bytes.Contains(line, []byte(`"queued_command"`)) && bytes.Contains(line, []byte(`"attachment"`)) {
		p.claudeQueued(line)
		return
	}
	// 工具结果行带顶层 toolUseResult，动辄几 MB，不解析；正文里的同名字样是转义过的，匹配不到。
	if !bytes.Contains(line, []byte(`"user"`)) || bytes.Contains(line, []byte(`"toolUseResult"`)) {
		return
	}
	var row struct {
		Type      string `json:"type"`
		UUID      string `json:"uuid"`
		Timestamp string `json:"timestamp"`
		Sidechain bool   `json:"isSidechain"`
		Meta      bool   `json:"isMeta"`
		Compact   bool   `json:"isCompactSummary"`
		Hidden    bool   `json:"isVisibleInTranscriptOnly"`
		Source    string `json:"promptSource"`
		Origin    *struct {
			Kind string `json:"kind"`
		} `json:"origin"`
		Message struct {
			Role    string      `json:"role"`
			Content saidContent `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		p.badTalks++
		return
	}
	if row.Type != "user" || row.Message.Role != "user" || row.Sidechain || row.Meta || row.Compact || row.Hidden ||
		row.Source == "system" || row.Origin != nil && row.Origin.Kind != "human" {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, row.Timestamp)
	if err != nil {
		return
	}
	if c := row.Message.Content; c.said && humanText(c.text) {
		p.talks = append(p.talks, talkEvent{p.talkID(row.UUID), at})
	}
}

// claudeQueued 认成员工作时用户插入的消息：它不写 user 行，只写 queued_command 附件。
// id 取 source_uuid，与 user 行的 uuid 同一空间，之后又写成 user 行也只算一次。
func (p *parsedTranscript) claudeQueued(line []byte) {
	var row struct {
		Type      string `json:"type"`
		UUID      string `json:"uuid"`
		Timestamp string `json:"timestamp"`
		Sidechain bool   `json:"isSidechain"`
		Meta      bool   `json:"isMeta"`
		Attach    struct {
			Type      string      `json:"type"`
			Mode      string      `json:"commandMode"`
			Source    string      `json:"source_uuid"`
			Timestamp string      `json:"timestamp"`
			Meta      bool        `json:"isMeta"`
			Prompt    saidContent `json:"prompt"`
			Origin    struct {
				Kind string `json:"kind"`
			} `json:"origin"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &row) != nil {
		p.badTalks++
		return
	}
	q := row.Attach
	if row.Type != "attachment" || q.Type != "queued_command" || q.Mode != "prompt" || q.Origin.Kind != "human" || q.Meta || row.Meta || row.Sidechain {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, cmp.Or(q.Timestamp, row.Timestamp))
	if err != nil {
		return
	}
	if q.Prompt.said && humanText(q.Prompt.text) {
		p.talks = append(p.talks, talkEvent{p.talkID(cmp.Or(q.Source, row.UUID)), at})
	}
}

// saidContent 是字符串或内容块数组形式的消息内容，只留开头文字；said 为假表示没有文字与图片、或带工具结果。
// 自己实现解析是为了不经 json.RawMessage 把整段内容（可达十几 MB）再复制一份。
type saidContent struct {
	text string
	said bool
}

func (c *saidContent) UnmarshalJSON(raw []byte) error {
	var text string
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &text); err != nil {
			return err
		}
		*c = saidContent{text, text != ""}
		return nil
	}
	var blocks []talkBlock
	// 其他形状不算消息，也不算坏行。
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	said := false
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			return nil
		case "text":
			if !said {
				text = b.Text
			}
			said = true
		case "image":
			said = true
		}
	}
	*c = saidContent{text, said}
	return nil
}

func (p *parsedTranscript) codexTalk(line []byte) {
	legacy := bytes.Contains(line, []byte(`"user_message"`))
	if !legacy && !(bytes.Contains(line, []byte(`"response_item"`)) && bytes.Contains(line, []byte(`"user"`))) {
		return
	}
	var row struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type    string     `json:"type"`
			Role    string     `json:"role"`
			ID      string     `json:"id"`
			Message string     `json:"message"`
			Content talkBlocks `json:"content"`
			Meta    struct {
				Kinds []string `json:"content_item_kinds"`
			} `json:"internal_chat_message_metadata_passthrough"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil {
		p.badTalks++
		return
	}
	q := row.Payload
	at, err := time.Parse(time.RFC3339Nano, row.Timestamp)
	if err != nil {
		return
	}
	switch {
	case row.Type == "event_msg" && q.Type == "user_message":
		if humanText(q.Message) {
			p.legacyTalks = append(p.legacyTalks, talkEvent{p.talkID(""), at})
		}
	case row.Type == "response_item" && q.Type == "message" && q.Role == "user" && len(q.Meta.Kinds) > 0:
		p.mainTalks = true
		i := slices.Index(q.Meta.Kinds, "user.text")
		if i < 0 && !slices.Contains(q.Meta.Kinds, "user.image") {
			return
		}
		if i >= 0 && i < len(q.Content) && !humanText(q.Content[i].Text) {
			return
		}
		p.talks = append(p.talks, talkEvent{p.talkID(q.ID), at})
	}
}

// said 返回时段内的真人消息 id；旧格式与主记录不相加。
func (p *parsedTranscript) said(w timeRange) []talkEvent {
	list := p.talks
	if p.kind == "codex" && !p.mainTalks {
		list = p.legacyTalks
	}
	var out []talkEvent
	for _, t := range list {
		if w.has(t.at) {
			out = append(out, t)
		}
	}
	return out
}
