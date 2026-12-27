package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// TestBotTypingCapsuleExpandsReasoning: the speaking capsule is a
// disclosure once the thinker has reasoned (GitHub #360). Folded, it is the
// plain status line and none of the reasoning shows; a click unfolds the
// live reasoning beneath it; a second click folds it away.
func TestBotTypingCapsuleExpandsReasoning(t *testing.T) {
	prev := i18n.Language()
	i18n.SetLanguage("en")
	defer i18n.SetLanguage(prev)

	const thread = "th_room_think"
	const reasoned = "LIVE_THINKING_TEXT"
	label := i18n.T("bots.thinking", "", "name", "Designer")

	a := New()
	t.Cleanup(a.Close)
	a.botsEnsureMaps()
	a.bots.rooms = []api.BotRoom{{
		ThreadID: thread,
		Title:    "Alma and Designer",
		Mode:     "group",
		Members: []api.BotRoomMember{
			{BotID: "alma", Slug: "alma", Name: "Alma", Color: "#d97757", Role: "member", Enabled: true},
			{BotID: "designer", Slug: "designer", Name: "Designer", Color: "#c084fc", Role: "member", Enabled: true},
		},
	}}
	a.bots.rooms[0].Runtime.ThinkingBotIDs = []string{"designer"}
	a.generating[thread] = true
	a.bots.speaking[thread] = &api.BotAuthorMeta{BotID: "designer", Slug: "designer", Name: "Designer"}
	ux50Since[thread] = time.Now().Add(-20 * time.Second)
	t.Cleanup(func() {
		delete(ux50Since, thread)
		delete(a.generating, thread)
	})

	base := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	ts := a.state(thread)
	ts.data = &api.ThreadWithMessages{Thread: api.Thread{ID: thread, Title: "Room"}}
	ts.data.Messages = []api.Message{
		botIMMsgAt(t, "u1", "user", base,
			map[string]any{"type": "text", "text": "改一下配色"}),
		botMeta(botIMMsgAt(t, "b1", "assistant", base.Add(5*time.Second),
			map[string]any{"type": "reasoning", "text": reasoned, "state": "streaming"}),
			botAuthorMeta("designer", "designer", "Designer", "#c084fc")),
	}

	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		col := ui.Column(c).Grow(1).Background(p.Background).Padding(0, 9.1, 9.75, 9.75)
		col.Children(func() {
			a.botTypingBanner(c, p, ts)
		})
	}, 640, 300)

	settle := func(n int) {
		for i := 0; i < n; i++ {
			tt.Frame()
			tt.Advance(16 * time.Millisecond)
		}
		tt.Frame()
	}

	// Folded: the status line shows, the reasoning does not.
	settle(30)
	if !tt.HasText(label) {
		t.Fatalf("folded capsule lost its status line %q: %q", label, tt.Texts())
	}
	if tt.HasText(reasoned) {
		t.Fatalf("reasoning shows while folded: %q", tt.Texts())
	}

	// A click unfolds the live reasoning.
	if err := tt.Click(label); err != nil {
		t.Fatalf("could not click the capsule: %v", err)
	}
	settle(120)
	if !tt.HasText(reasoned) {
		t.Fatalf("clicking the capsule did not reveal the reasoning: %q", tt.Texts())
	}

	// A second click folds it away again.
	if err := tt.Click(label); err != nil {
		t.Fatalf("could not click the capsule again: %v", err)
	}
	settle(120)
	if tt.HasText(reasoned) {
		t.Fatalf("clicking again did not fold the reasoning: %q", tt.Texts())
	}
}

// TestBotTypingCapsuleNoReasoningStaysPill: with nothing reasoned yet the
// capsule is a plain, unclickable status pill — clicking it does not open an
// empty disclosure.
func TestBotTypingCapsuleNoReasoningStaysPill(t *testing.T) {
	prev := i18n.Language()
	i18n.SetLanguage("en")
	defer i18n.SetLanguage(prev)

	const thread = "th_room_noreason"
	label := i18n.T("bots.thinking", "", "name", "Designer")

	a := New()
	t.Cleanup(a.Close)
	a.botsEnsureMaps()
	a.bots.rooms = []api.BotRoom{{
		ThreadID: thread,
		Title:    "Alma and Designer",
		Mode:     "group",
		Members: []api.BotRoomMember{
			{BotID: "designer", Slug: "designer", Name: "Designer", Color: "#c084fc", Role: "member", Enabled: true},
		},
	}}
	a.bots.rooms[0].Runtime.ThinkingBotIDs = []string{"designer"}
	a.generating[thread] = true
	t.Cleanup(func() { delete(a.generating, thread) })

	ts := a.state(thread)
	ts.data = &api.ThreadWithMessages{Thread: api.Thread{ID: thread, Title: "Room"}}
	ts.data.Messages = []api.Message{
		botIMMsgAt(t, "u1", "user", time.Now().UTC(), map[string]any{"type": "text", "text": "在吗"}),
	}

	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		col := ui.Column(c).Grow(1).Background(p.Background).Padding(0, 9.1, 9.75, 9.75)
		col.Children(func() { a.botTypingBanner(c, p, ts) })
	}, 640, 200)
	for i := 0; i < 30; i++ {
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
	}
	tt.Frame()

	if !tt.HasText(label) {
		t.Fatalf("status line missing: %q", tt.Texts())
	}
	// No disclosure state gets created for a reasoner with no reasoning.
	if a.bots.thinkOpen[botThinkKey(thread, "designer")] {
		t.Fatalf("a reasoner with no reasoning opened a disclosure")
	}
}
