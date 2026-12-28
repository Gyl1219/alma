package bots

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// A round is closed by one member reading what the others said and posting the
// conclusion as its own message; the route answers with that message's id, so
// a client never has to guess it from the timeline (GitHub: #284).
func TestRoomSummaryClosesTheRound(t *testing.T) {
	g := newGroupFixture(t)
	g.host.human("这轮把收口定下来")
	g.host.say("b1", g.des.ID, g.des.Slug, "我建议同步一次性调用，路由当场回 messageId")
	g.host.say("b2", g.dev.ID, g.dev.Slug, "同意，锁用进程内 map，defer 释放")
	g.host.mu.Lock()
	g.host.smallFn = func(prompt, _ string) string {
		return "本轮结论：\n- 收口走同步一次性调用（设计师）\n- 并发锁用进程内 map（开发者）"
	}
	g.host.mu.Unlock()

	res, err := g.orch.SummarizeRoom(g.ctx, g.room.ThreadID, "")
	if err != nil {
		t.Fatalf("SummarizeRoom: %v", err)
	}
	if res.Kind != "summary" || res.MessageID == "" || strings.TrimSpace(res.Text) == "" {
		t.Fatalf("result = %+v, want kind=summary with a message id and text", res)
	}
	if !res.Defaulted {
		t.Fatalf("defaulted = false, want true when the caller named no bot")
	}
	if res.BotID != res.EffectiveSummarizerID || res.BotName == "" {
		t.Fatalf("result = %+v, want the effective summarizer named", res)
	}

	var posted *postedMsg
	for i, p := range g.host.posted {
		if p.source == "room-summary" {
			posted = &g.host.posted[i]
			break
		}
	}
	if posted == nil {
		t.Fatalf("no room-summary message posted, got %+v", g.host.posted)
	}
	if posted.text != res.Text || posted.botID != res.BotID {
		t.Fatalf("posted = %+v, want the result's text and bot", posted)
	}
	// The desktop reads metadata.kind at the top level to know a message is
	// the close of a round (PR2), so it has to be handed over as kind.
	if posted.meta["kind"] != SummaryKind {
		t.Fatalf("meta = %+v, want kind=%s", posted.meta, SummaryKind)
	}
}

// A named bot closes when it exists and is enabled.
func TestRoomSummaryUsesTheNamedBot(t *testing.T) {
	g := newGroupFixture(t)
	g.host.human("收口")
	g.host.say("b1", g.des.ID, g.des.Slug, "甲")
	g.host.say("b2", g.dev.ID, g.dev.Slug, "乙")
	g.host.mu.Lock()
	g.host.smallFn = func(_, _ string) string { return "结论" }
	g.host.mu.Unlock()

	res, err := g.orch.SummarizeRoom(g.ctx, g.room.ThreadID, g.dev.ID)
	if err != nil {
		t.Fatalf("SummarizeRoom: %v", err)
	}
	if res.BotID != g.dev.ID || res.Defaulted {
		t.Fatalf("result = %+v, want %s and defaulted=false", res, g.dev.ID)
	}
}

// One voice is not a round: the route refuses instead of summarizing one bot
// talking to itself.
func TestRoomSummaryNeedsTwoSpeakers(t *testing.T) {
	g := newGroupFixture(t)
	g.host.human("只有一个人在说")
	g.host.say("b1", g.des.ID, g.des.Slug, "我先说一句")

	_, err := g.orch.SummarizeRoom(g.ctx, g.room.ThreadID, "")
	var se *SummaryError
	if !errors.As(err, &se) || se.Code != SummaryTooFewSpeakers {
		t.Fatalf("err = %v, want too_few_speakers", err)
	}
	if g.host.smallCalls != 0 {
		t.Fatalf("model called %d times, want 0 when the round is too thin", g.host.smallCalls)
	}
}

// A failed close leaves nothing locked: the room can be closed again at once.
func TestRoomSummaryReleasesTheLockOnFailure(t *testing.T) {
	g := newGroupFixture(t)
	g.host.human("收口")
	g.host.say("b1", g.des.ID, g.des.Slug, "甲")
	g.host.say("b2", g.dev.ID, g.dev.Slug, "乙")

	g.host.mu.Lock()
	g.host.smallErr = errors.New("upstream exploded")
	g.host.mu.Unlock()

	_, err := g.orch.SummarizeRoom(g.ctx, g.room.ThreadID, "")
	var se *SummaryError
	if !errors.As(err, &se) || se.Code != SummaryFailed {
		t.Fatalf("err = %v, want summary_failed", err)
	}
	if !strings.Contains(se.Message, "可以重试") {
		t.Fatalf("message = %q, want the retry sentence", se.Message)
	}

	g.host.mu.Lock()
	g.host.smallErr = nil
	g.host.smallFn = func(_, _ string) string { return "结论" }
	g.host.mu.Unlock()
	if _, err := g.orch.SummarizeRoom(g.ctx, g.room.ThreadID, ""); err != nil {
		t.Fatalf("retry after failure: %v (the in-flight lock was not released)", err)
	}
}

// A bot from another room cannot be borrowed: naming it falls back to a real
// member instead of posting into this room under a stranger's name.
func TestRoomSummaryIgnoresABotFromAnotherRoom(t *testing.T) {
	g := newGroupFixture(t)
	outsider, err := g.orch.Registry.CreateBotFromTemplate(g.ctx, "researcher", CreateBotInput{})
	if err != nil {
		t.Fatal(err)
	}
	g.host.human("收口")
	g.host.say("b1", g.des.ID, g.des.Slug, "甲")
	g.host.say("b2", g.dev.ID, g.dev.Slug, "乙")
	g.host.mu.Lock()
	g.host.smallFn = func(_, _ string) string { return "结论" }
	g.host.mu.Unlock()

	res, err := g.orch.SummarizeRoom(g.ctx, g.room.ThreadID, outsider.ID)
	if err != nil {
		t.Fatalf("SummarizeRoom: %v", err)
	}
	if res.BotID == outsider.ID {
		t.Fatalf("posted as %s, want a member of this room", outsider.Name)
	}
	if !res.Defaulted {
		t.Fatalf("defaulted = false, want true when the named bot is not a member")
	}
	if roomMember(g.room, outsider.ID) != nil {
		t.Fatalf("fixture broken: %s is a member", outsider.Name)
	}
}

// When the owner's last word has slid out of the window, the whole window is
// not "this round": refuse instead of summarizing old chatter.
func TestRoomSummaryRefusesALostRoundStart(t *testing.T) {
	g := newGroupFixture(t)
	g.host.say("b1", g.des.ID, g.des.Slug, "很久以前的一句")
	g.host.say("b2", g.dev.ID, g.dev.Slug, "也是很久以前的一句")

	_, err := g.orch.SummarizeRoom(g.ctx, g.room.ThreadID, "")
	var se *SummaryError
	if !errors.As(err, &se) || se.Code != SummaryFailed {
		t.Fatalf("err = %v, want summary_failed", err)
	}
	if !strings.Contains(se.Message, "滚出") {
		t.Fatalf("message = %q, want it to say the round start is out of view", se.Message)
	}
	if g.host.smallCalls != 0 {
		t.Fatalf("model called %d times, want 0 when the round has no known start", g.host.smallCalls)
	}
}

// The route answers with the message id and the closed failure shape.
func TestRoomSummaryRouteShape(t *testing.T) {
	g := newGroupFixture(t)
	doReq := roomRouteCaller(t, g.orch)
	g.host.human("收口")
	g.host.say("b1", g.des.ID, g.des.Slug, "甲")
	g.host.say("b2", g.dev.ID, g.dev.Slug, "乙")
	g.host.mu.Lock()
	g.host.smallFn = func(_, _ string) string { return "本轮结论：定了" }
	g.host.mu.Unlock()

	rec := doReq("POST", "/api/rooms/"+g.room.ThreadID+"/summarize", nil, nil)
	if rec.Code != 200 {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	for _, k := range []string{"botId", "botName", "messageId", "effectiveSummarizerId", "defaulted", "kind", "text"} {
		if _, ok := body[k]; !ok {
			t.Fatalf("body missing %q: %s", k, rec.Body.String())
		}
	}
	if body["kind"] != "summary" {
		t.Fatalf("kind = %v, want summary", body["kind"])
	}

	g2 := newGroupFixture(t)
	doReq2 := roomRouteCaller(t, g2.orch)
	g2.host.human("还没开始")
	thin := doReq2("POST", "/api/rooms/"+g2.room.ThreadID+"/summarize", nil, nil)
	if thin.Code == 200 {
		t.Fatalf("thin round answered 200: %s", thin.Body.String())
	}
	var fail map[string]any
	if err := json.Unmarshal(thin.Body.Bytes(), &fail); err != nil {
		t.Fatalf("failure body: %v", err)
	}
	if fail["error"] != SummaryTooFewSpeakers || fail["message"] == "" {
		t.Fatalf("failure body = %s, want code + message", thin.Body.String())
	}
}
