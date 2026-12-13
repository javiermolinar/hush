package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/extension"
)

func TestOffscreenAndBackgroundTabCacheEviction(t *testing.T) {
	m, s := demo(t, Options{ReducedMotion: true})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	var rows []sdk.Entry
	for i := 3; i <= 200; i++ {
		rows = append(rows, entry(i, "assistant", "Message body for cache eviction test"))
	}
	s.merge(rows)
	w := m.pane().width
	// Render more than maxCachedBlocks records to populate caches across the transcript.
	for i := range 150 {
		m.blockRows(s, i, w)
	}
	if s.cachedCount <= maxCachedBlocks {
		t.Fatalf("expected cachedCount > %d, got %d", maxCachedBlocks, s.cachedCount)
	}
	// Viewing the tail triggers off-screen eviction outside the viewport window + margin.
	m.View()
	if s.cachedCount > maxCachedBlocks {
		t.Fatalf("off-screen caches were not evicted: cachedCount=%d", s.cachedCount)
	}
	if s.entries["1"].cache.rows != nil {
		t.Fatal("far off-screen entry cache.rows was not evicted")
	}
	lastID := s.shown[len(s.shown)-1]
	if s.entries[lastID].cache.rows == nil {
		t.Fatal("visible tail entry cache.rows was evicted")
	}

	// Switching to another tab evicts all rendered caches on the background tab.
	s.stream = detachStream(&sdk.Streaming{Attempt: 1, Blocks: []sdk.Block{{Type: "text", Text: "streaming"}}})
	s.streamRevision++
	m.View()
	if s.liveCache.rows == nil {
		t.Fatal("expected liveCache to be populated before switchThread")
	}
	m.switchThread("2")
	if s.cachedCount != 0 || s.liveCache.rows != nil || s.liveDocs != nil {
		t.Fatalf("background tab caches not cleared: cachedCount=%d liveCache=%v liveDocs=%v",
			s.cachedCount, s.liveCache.rows != nil, s.liveDocs != nil)
	}
	if s.entries[lastID].cache.rows != nil {
		t.Fatal("background tab record cache.rows not cleared")
	}
}

func TestStreamsEqual(t *testing.T) {
	a := extension.Stream{
		Present: true,
		Value: sdk.Streaming{
			Attempt: 1,
			Blocks:  []sdk.Block{{Type: "text", Text: "hello"}},
			Retry:   &sdk.Retry{AtMS: 100, Detail: "retry"},
		},
	}
	b := detachStream(&a.Value)
	if !streamsEqual(a, b) {
		t.Fatal("identical streams reported unequal")
	}
	b.Value.Blocks[0].Text = "hello!"
	if streamsEqual(a, b) {
		t.Fatal("different text reported equal")
	}
	if !streamsEqual(extension.Stream{}, extension.Stream{}) {
		t.Fatal("empty streams reported unequal")
	}
}

func TestSyntaxTokensCoalescesRuns(t *testing.T) {
	sx := syntaxes["html"]
	spans, _ := sx.tokens(`<div class="a">hello</div>`, hlState{})
	if len(spans) == 0 {
		t.Fatal("expected tokens")
	}
	for i := 1; i < len(spans); i++ {
		if spans[i].role == spans[i-1].role {
			t.Fatalf("adjacent spans with same role were not coalesced: %+v", spans)
		}
	}
}
