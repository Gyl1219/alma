package bots

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/router"
)

// roomErrCode is the body code (or status when uncoded) of a bots error.
func roomErrCode(err error) (status int, code string) {
	var be *Error
	if errors.As(err, &be) {
		return be.Status, be.Code
	}
	return 0, ""
}

// TestSummarizeRoomDefaultedPicksFirstEnabledMember covers the stateless
// 收口本轮: with no explicit botId the first enabled member in join order
// closes, flagged defaulted, and the posted message is kind=summary.
func TestSummarizeRoomDefaultedPicksFirstEnabledMember(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t)
	reg := NewRegistry(func() *sql.DB { return db }, dir)
	if _, err := reg.EnsureDefaultBot(ctx, ""); err != nil {
		t.Fatal(err)
	}
	des, err := reg.CreateBotFromTemplate(ctx, "designer", CreateBotInput{})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := reg.CreateBotFromTemplate(ctx, "developer", CreateBotInput{})
	if err != nil {
		t.Fatal(err)
	}

	host := &fakeHost{db: db, msgTexts: map[string]string{}, smallReply: "结论：周五发布。\n分歧：无。\n待办：QA 回归（@qa）。"}
	orch := NewOrchestrator(reg)
	orch.Attach(host)

	room, err := orch.CreateRoom(ctx, CreateRoomInput{
		Title:        "Close Me",
		MemberBotIDs: []string{des.ID, dev.ID},
	})
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Two bots have spoken this round.
	host.say("m1", des.ID, des.Slug, "I think we ship on Friday.")
	host.say("m2", dev.ID, dev.Slug, "Friday works if QA signs off.")

	// No botId: the first member in join order (des) closes, defaulted.
	res, err := orch.SummarizeRoom(ctx, room.ThreadID, "")
	if err != nil {
		t.Fatalf("SummarizeRoom: %v", err)
	}
	if res.BotID != des.ID || res.EffectiveSummarizerID != des.ID {
		t.Fatalf("effective summarizer = %s / %s, want %s", res.BotID, res.EffectiveSummarizerID, des.ID)
	}
	if !res.Defaulted {
		t.Fatal("expected defaulted=true when no botId was given")
	}
	if res.Kind != "summary" || res.MessageID == "" {
		t.Fatalf("result = %+v, want kind=summary with a messageId", res)
	}
	if host.summarizeN != 1 {
		t.Fatalf("SummarizeText calls = %d, want 1", host.summarizeN)
	}
	if !strings.Contains(host.summarizeSys, "收尾") {
		t.Fatalf("system prompt missing closing instructions: %q", host.summarizeSys)
	}

	// The posted message is kind=summary and was notified to the owner.
	var found *postedMsg
	for i := range host.posted {
		if host.posted[i].source == "bot-room-summary" {
			found = &host.posted[i]
		}
	}
	if found == nil {
		t.Fatal("no bot-room-summary message was posted")
	}
	if found.botID != des.ID || found.meta["kind"] != "summary" {
		t.Fatalf("posted summary = %+v, want botId=%s kind=summary", found, des.ID)
	}
	if len(host.notified) != 1 || host.notified[0] != res.MessageID {
		t.Fatalf("notified = %v, want [%s]", host.notified, res.MessageID)
	}
}

// TestSummarizeRoomExplicitBotID covers an explicit, enabled member closing
// (defaulted=false), and that a disabled or non-member botId falls back to
// the default pick.
func TestSummarizeRoomExplicitBotID(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t)
	reg := NewRegistry(func() *sql.DB { return db }, dir)
	if _, err := reg.EnsureDefaultBot(ctx, ""); err != nil {
		t.Fatal(err)
	}
	des, err := reg.CreateBotFromTemplate(ctx, "designer", CreateBotInput{})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := reg.CreateBotFromTemplate(ctx, "developer", CreateBotInput{})
	if err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{db: db, msgTexts: map[string]string{}, smallReply: "结论：定了。"}
	orch := NewOrchestrator(reg)
	orch.Attach(host)
	room, err := orch.CreateRoom(ctx, CreateRoomInput{Title: "R", MemberBotIDs: []string{des.ID, dev.ID}})
	if err != nil {
		t.Fatal(err)
	}
	host.say("m1", des.ID, des.Slug, "a")
	host.say("m2", dev.ID, dev.Slug, "b")

	// Explicit dev: chosen, not defaulted.
	res, err := orch.SummarizeRoom(ctx, room.ThreadID, dev.ID)
	if err != nil {
		t.Fatalf("SummarizeRoom explicit: %v", err)
	}
	if res.EffectiveSummarizerID != dev.ID || res.Defaulted {
		t.Fatalf("explicit pick = %s defaulted=%v, want %s defaulted=false", res.EffectiveSummarizerID, res.Defaulted, dev.ID)
	}

	// A bot outside the room falls back to the default pick.
	outsider, err := reg.CreateBot(ctx, CreateBotInput{Name: "Outsider"})
	if err != nil {
		t.Fatal(err)
	}
	res, err = orch.SummarizeRoom(ctx, room.ThreadID, outsider.ID)
	if err != nil {
		t.Fatalf("SummarizeRoom outsider: %v", err)
	}
	if !res.Defaulted || res.EffectiveSummarizerID != des.ID {
		t.Fatalf("outsider fell back to %s defaulted=%v, want %s defaulted=true", res.EffectiveSummarizerID, res.Defaulted, des.ID)
	}
}

// TestSummarizeRoomErrorCodes covers the coded failures: too_few_speakers,
// no_enabled_member, summary_in_flight, and summary_failed/timeout.
func TestSummarizeRoomErrorCodes(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t)
	reg := NewRegistry(func() *sql.DB { return db }, dir)
	if _, err := reg.EnsureDefaultBot(ctx, ""); err != nil {
		t.Fatal(err)
	}
	des, err := reg.CreateBotFromTemplate(ctx, "designer", CreateBotInput{})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := reg.CreateBotFromTemplate(ctx, "developer", CreateBotInput{})
	if err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{db: db, msgTexts: map[string]string{}, smallReply: "ok"}
	orch := NewOrchestrator(reg)
	orch.Attach(host)
	room, err := orch.CreateRoom(ctx, CreateRoomInput{Title: "R", MemberBotIDs: []string{des.ID, dev.ID}})
	if err != nil {
		t.Fatal(err)
	}

	// Nobody spoke: too_few_speakers, with the speaker count in the message.
	_, err = orch.SummarizeRoom(ctx, room.ThreadID, "")
	if st, code := roomErrCode(err); st != 400 || code != "too_few_speakers" {
		t.Fatalf("no speakers = %d %q (%v), want 400 too_few_speakers", st, code, err)
	}
	host.say("m1", des.ID, des.Slug, "one")

	// Only one spoke: still too_few_speakers (message says "1 个").
	_, err = orch.SummarizeRoom(ctx, room.ThreadID, "")
	if st, code := roomErrCode(err); st != 400 || code != "too_few_speakers" || !strings.Contains(err.Error(), "1 个 bot") {
		t.Fatalf("one speaker = %d %q (%v), want 400 too_few_speakers naming 1", st, code, err)
	}
	host.say("m2", dev.ID, dev.Slug, "two")

	// in-flight: hold the room closed, a second close is summary_in_flight.
	orch.mu.Lock()
	orch.summarizing[room.ThreadID] = true
	orch.mu.Unlock()
	_, err = orch.SummarizeRoom(ctx, room.ThreadID, "")
	orch.mu.Lock()
	delete(orch.summarizing, room.ThreadID)
	orch.mu.Unlock()
	if st, code := roomErrCode(err); st != 409 || code != "summary_in_flight" {
		t.Fatalf("in flight = %d %q (%v), want 409 summary_in_flight", st, code, err)
	}

	// generation failure: summary_failed, retryable message.
	host.mu.Lock()
	host.summarizeFn = func(_, _, _ string) (string, error) { return "", errors.New("boom") }
	host.mu.Unlock()
	_, err = orch.SummarizeRoom(ctx, room.ThreadID, "")
	if st, code := roomErrCode(err); st != 502 || code != "summary_failed" || !strings.Contains(err.Error(), "可以重试") {
		t.Fatalf("gen fail = %d %q (%v), want 502 summary_failed retryable", st, code, err)
	}

	// deadline: summary_timeout.
	host.mu.Lock()
	host.summarizeFn = func(_, _, _ string) (string, error) { return "", context.DeadlineExceeded }
	host.mu.Unlock()
	_, err = orch.SummarizeRoom(ctx, room.ThreadID, "")
	if st, code := roomErrCode(err); st != 504 || code != "summary_timeout" {
		t.Fatalf("timeout = %d %q (%v), want 504 summary_timeout", st, code, err)
	}

	// All members disabled: no_enabled_member.
	off := false
	for _, id := range []string{des.ID, dev.ID} {
		if _, err := reg.UpdateBot(ctx, id, UpdateBotInput{Enabled: &off}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = orch.SummarizeRoom(ctx, room.ThreadID, "")
	if st, code := roomErrCode(err); st != 400 || code != "no_enabled_member" {
		t.Fatalf("no enabled member = %d %q (%v), want 400 no_enabled_member", st, code, err)
	}
}

// TestSummarizeRoomRouteBodies locks the HTTP body shapes: the success object
// and the coded {"error": <code>, "message": <中文>} error.
func TestSummarizeRoomRouteBodies(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t)
	reg := NewRegistry(func() *sql.DB { return db }, dir)
	if _, err := reg.EnsureDefaultBot(ctx, ""); err != nil {
		t.Fatal(err)
	}
	des, err := reg.CreateBotFromTemplate(ctx, "designer", CreateBotInput{})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := reg.CreateBotFromTemplate(ctx, "developer", CreateBotInput{})
	if err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{db: db, msgTexts: map[string]string{}, smallReply: "结论：定了。"}
	orch := NewOrchestrator(reg)
	orch.Attach(host)
	r := router.New("")
	Register(r, RoutesDeps{Orchestrator: orch})
	do := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, bytes.NewReader(nil))
		rec := httptest.NewRecorder()
		rt := r.Lookup(req)
		if rt == nil {
			t.Fatalf("no route POST %s", path)
		}
		if err := rt.Handler(rec, req, nil, false); err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return rec
	}

	room, err := orch.CreateRoom(ctx, CreateRoomInput{Title: "R", MemberBotIDs: []string{des.ID, dev.ID}})
	if err != nil {
		t.Fatal(err)
	}

	// too_few_speakers body: {"error": "too_few_speakers", "message": "..."}.
	rec := do("/api/rooms/" + room.ThreadID + "/summarize")
	var eb struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if rec.Code != 400 || json.Unmarshal(rec.Body.Bytes(), &eb) != nil || eb.Error != "too_few_speakers" || !strings.Contains(eb.Message, "至少需要 2 个") {
		t.Fatalf("too_few body = %d %s", rec.Code, rec.Body.String())
	}

	// Success body: botId, messageId, effectiveSummarizerId, defaulted, kind.
	host.say("m1", des.ID, des.Slug, "a")
	host.say("m2", dev.ID, dev.Slug, "b")
	rec = do("/api/rooms/" + room.ThreadID + "/summarize")
	var ok struct {
		BotID                 string `json:"botId"`
		MessageID             string `json:"messageId"`
		EffectiveSummarizerID string `json:"effectiveSummarizerId"`
		Defaulted             bool   `json:"defaulted"`
		Kind                  string `json:"kind"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &ok) != nil {
		t.Fatalf("success body = %d %s", rec.Code, rec.Body.String())
	}
	if ok.BotID != des.ID || ok.EffectiveSummarizerID != des.ID || !ok.Defaulted || ok.Kind != "summary" || ok.MessageID == "" {
		t.Fatalf("success = %+v, want first member / defaulted / summary", ok)
	}
}
