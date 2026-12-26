package v2

import (
	"context"
	"errors"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
)

// ErrPaneOpenUnknown means placement may have happened. UI actions must not retry it.
var ErrPaneOpenUnknown = errors.New("pane opening could not be confirmed")

// ErrPaneOpenUnavailable means the TUI rejected a thread-tab request before applying it.
var ErrPaneOpenUnavailable = errors.New("thread tab unavailable")

// ThreadTabs routes external thread opens to one v2 TUI's update loop. Open
// registers the thread in the `open` working set without stealing focus or
// disturbing the current draft; Focus also switches to it.
type ThreadTabs struct{ requests chan tabOpenMsg }

func NewThreadTabs() *ThreadTabs { return &ThreadTabs{requests: make(chan tabOpenMsg)} }

type tabOpenMsg struct {
	ctx    context.Context
	id     sdk.ID
	focus  bool
	result chan error
}

// Open reports registration only. A cancellation after delivery may leave
// the thread registered even when the caller didn't receive confirmation.
func (t *ThreadTabs) Open(ctx context.Context, id sdk.ID) error { return t.open(ctx, id, false) }

// Focus registers the thread like Open and then switches to it. The previous
// thread keeps its draft.
func (t *ThreadTabs) Focus(ctx context.Context, id sdk.ID) error { return t.open(ctx, id, true) }

func (t *ThreadTabs) open(ctx context.Context, id sdk.ID, focus bool) error {
	if t == nil || !id.Valid() || ctx.Err() != nil {
		return ErrPaneOpenUnavailable
	}
	v := tabOpenMsg{ctx: ctx, id: id, focus: focus, result: make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ErrPaneOpenUnavailable
	case t.requests <- v:
	}
	select {
	case <-ctx.Done():
		return ErrPaneOpenUnknown
	case res := <-v.result:
		return res
	}
}

func (t *ThreadTabs) wait(ctx context.Context) tea.Cmd {
	if t == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case v := <-t.requests:
			return v
		}
	}
}

func (m *Model) paneCommandsAvailable() bool {
	return m.opts.PaneCommands && (m.opts.PaneCommandsAvailable == nil || m.opts.PaneCommandsAvailable())
}

func (m *Model) canRunInPane() bool {
	return m.opts.RunInPane != nil && (m.opts.PaneCommandsAvailable == nil || m.opts.PaneCommandsAvailable())
}

func (m *Model) openThreadTab(v tabOpenMsg) tea.Cmd {
	result := ErrPaneOpenUnavailable
	var watch, refresh, focus tea.Cmd
	if v.ctx.Err() == nil && m.ctx.Err() == nil && v.id.Valid() {
		m.store.AddOpenThread(v.id)
		m.rail.Sync(m.store)
		watch = m.syncDirectoryWatch()
		if m.store.Threads[v.id] == nil {
			refresh = m.loadDirectoryCmd()
		}
		if v.focus {
			focus = m.switchThread(v.id)
		}
		result = nil
	}
	v.result <- result
	return tea.Batch(m.opts.ThreadTabs.wait(m.ctx), watch, refresh, focus)
}
