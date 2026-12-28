package bots

// "收口本轮" (close the round): a manual action the owner takes after a lap
// of a multi-bot room discussion. One member writes a short closing summary
// — what was decided, where members disagreed, and what is still open — so
// the owner does not have to scroll the whole room to find it. Issue #284.
//
// PR1 is stateless: the closing member is chosen at call time (an explicit
// botId, else the first enabled member), and nothing is persisted about who
// closed. Nothing here wakes anybody afterwards and no lane is used, so two
// closings in a row do not share context.

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// SummaryResult is what a successful 收口本轮 returns.
type SummaryResult struct {
	BotID                 string `json:"botId"`
	MessageID             string `json:"messageId"`
	EffectiveSummarizerID string `json:"effectiveSummarizerId"`
	Defaulted             bool   `json:"defaulted"`
	Kind                  string `json:"kind"`
}

// SummarizeRoom writes a room's closing-round summary through one member bot.
// It is stateless about who summarizes: an explicit botId wins when it is an
// enabled member; otherwise the first enabled member in join order does it.
func (o *Orchestrator) SummarizeRoom(ctx context.Context, threadID, botID string) (SummaryResult, error) {
	var res SummaryResult
	host := o.getHost()
	if host == nil {
		return res, codeErr(503, "summary_failed", "收口失败：服务还没准备好。可以重试，这不算消耗了一轮。")
	}
	room, err := o.GetRoom(ctx, threadID)
	if err != nil {
		return res, err
	}
	if room == nil {
		return res, berr(404, "Bot room not found")
	}

	// One close per room at a time, so a double click does not write two.
	o.mu.Lock()
	if o.summarizing[threadID] {
		o.mu.Unlock()
		return res, codeErr(409, "summary_in_flight", "这个房间正在收口，等当前这一轮结束。")
	}
	o.summarizing[threadID] = true
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.summarizing, threadID)
		o.mu.Unlock()
	}()

	log := host.RoomLog(ctx, threadID, roomLogWindow)
	posters := map[string]bool{}
	for _, l := range log {
		if l.Kind == "bot" && l.BotID != "" {
			posters[l.BotID] = true
		}
	}
	if len(posters) < 2 {
		return res, codeErr(400, "too_few_speakers", fmt.Sprintf("本轮只有 %d 个 bot 发过言，至少需要 2 个才能收口。", len(posters)))
	}

	bot, defaulted := o.pickSummarizer(ctx, room, botID)
	if bot == nil {
		return res, codeErr(400, "no_enabled_member", "这个房间没有可用的成员，先启用一个或显式指定收口人。")
	}

	system := summarizerSystemPrompt(bot)
	prompt := "以下是本轮群聊记录：\n" + roomSummaryTranscript(log) + "\n请现在收口本轮，输出总结。"

	model := o.botTurnModel(ctx, host, bot, threadID)
	if model == "" {
		model = host.DefaultModel(ctx)
	}
	summary, genErr := host.SummarizeText(ctx, system, prompt, model)
	if genErr != nil {
		if errors.Is(genErr, context.DeadlineExceeded) {
			return res, codeErr(504, "summary_timeout", "收口失败：模型调用超时。可以重试，这不算消耗了一轮。")
		}
		return res, codeErr(502, "summary_failed", "收口失败："+genErr.Error()+"。可以重试，这不算消耗了一轮。")
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return res, codeErr(502, "summary_failed", "收口失败：模型没有返回内容。可以重试，这不算消耗了一轮。")
	}

	author := o.Registry.AuthorOf(bot)
	msgID := host.PostRoomMessage(ctx, threadID, summary, &author, map[string]any{"kind": "summary"}, "bot-room-summary")
	host.NotifyRoomReply(ctx, threadID, msgID)

	// Billing is deliberately not recorded here: a one-shot close is small
	// enough that we let the room ledger under-count it rather than guess a
	// price from length (PR note: 房间账轻微低估).
	return SummaryResult{
		BotID:                 bot.ID,
		MessageID:             msgID,
		EffectiveSummarizerID: bot.ID,
		Defaulted:             defaulted,
		Kind:                  "summary",
	}, nil
}

// pickSummarizer resolves who writes the closing and whether that was the
// default pick. An explicit botId counts only when it is an existing, enabled
// member; otherwise the first enabled member (joined_at ascending, disabled
// and deleted skipped) closes, and defaulted is true.
func (o *Orchestrator) pickSummarizer(ctx context.Context, room *BotRoomSummary, botID string) (bot *BotProfile, defaulted bool) {
	if s := strings.TrimSpace(botID); s != "" {
		if b, _ := o.Registry.GetBot(ctx, s); b != nil && b.Enabled {
			for _, m := range room.Members {
				if m.BotID == b.ID {
					return b, false
				}
			}
		}
		// A named bot that is not an enabled member falls through to the
		// default: the only errors here are the five coded ones, and none of
		// them means "that bot is wrong".
	}
	for _, m := range room.Members {
		if !m.Enabled {
			continue
		}
		if b, _ := o.Registry.GetBot(ctx, m.BotID); b != nil && b.Enabled {
			return b, true
		}
	}
	return nil, true
}

// roomSummaryTranscript is the room log as a compact transcript: one line per
// message, labelled with the speaker, long lines cut to ~600 characters.
func roomSummaryTranscript(log []RoomLine) string {
	var b strings.Builder
	for _, l := range log {
		t := strings.Join(strings.Fields(l.Text), " ")
		if r := []rune(t); len(r) > 600 {
			t = string(r[:600]) + "…"
		}
		if t == "" {
			continue
		}
		b.WriteString(roomLineLabel(l))
		b.WriteString(": ")
		b.WriteString(t)
		b.WriteString("\n")
	}
	return b.String()
}

func summarizerSystemPrompt(bot *BotProfile) string {
	name := bot.Name
	if name == "" {
		name = bot.Slug
	}
	return fmt.Sprintf(`你是 %s。你正在为一场多智能体群聊的“本轮讨论”做收尾。
只输出总结本身，不要提问、不要 @任何人、不要提出新方案、不要开启新一轮、不要向群主提问。
总结包含三部分（没有内容的部分写“无”）：
结论：本轮决定或确定下来的事。
分歧：成员意见不一致之处。
待办/未决：仍未解决的问题，以及负责人（若提到）。
全文控制在 200 字左右，使用与群消息相同的语言。`, name)
}
