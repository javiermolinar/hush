package v2

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
)

// Backend is the minimal existing-protocol client surface used by tui/v2.
// *sdk.Client satisfies it directly with no server or protocol changes.
type Backend interface {
	Hello(context.Context) (sdk.Hello, error)
	ListThreadDirectory(context.Context, sdk.ThreadDirectoryOptions) (sdk.ThreadDirectoryPage, error)
	WatchThreadDirectory(context.Context, []sdk.ID) <-chan sdk.ThreadDirectoryUpdate
	CreateThread(context.Context, sdk.ThreadCreation) (sdk.ThreadDirectoryRow, error)
	NewThread(context.Context, sdk.NewThread) (sdk.Thread, error)
	Watch(context.Context, sdk.ID, sdk.Window) <-chan sdk.StateUpdate
	History(context.Context, sdk.ID, sdk.HistoryRange, int) (sdk.HistoryPage, error)
	Submit(context.Context, sdk.Input) (sdk.Receipt, error)
	Abort(context.Context, sdk.ID) error
	WatchGitDiff(context.Context, sdk.ID) <-chan sdk.GitDiffUpdate
	WatchGitDiffAt(context.Context, string) <-chan sdk.GitDiffUpdate
	WatchIntro(context.Context, sdk.IntroScope) <-chan sdk.IntroUpdate
}

var _ Backend = (*sdk.Client)(nil)

// Server-event edge messages. All I/O converts into these messages before
// entering RootModel.Update so state mutations stay single-threaded.

type helloMsg struct {
	hello sdk.Hello
	err   error
}

type dirLoadedMsg struct {
	seq        uint64
	threads    []sdk.ThreadDirectoryRow
	workspaces []*sdk.ThreadWorkspace
	err        error
}

type dirWatchMsg struct {
	token  uint64
	update sdk.ThreadDirectoryUpdate
}

type dirWatchClosedMsg struct{ token uint64 }

type threadStateMsg struct {
	token    uint64
	threadID sdk.ID
	update   sdk.StateUpdate
}

type threadStateClosedMsg struct{ token uint64 }

type historyLoadedMsg struct {
	token    uint64
	threadID sdk.ID
	page     sdk.HistoryPage
	err      error
}

type gitDiffMsg struct {
	token  uint64
	update sdk.GitDiffUpdate
}

type gitDiffClosedMsg struct{ token uint64 }

type introMsg struct {
	token  uint64
	update sdk.IntroUpdate
}

type introClosedMsg struct{ token uint64 }

type threadCreatedMsg struct {
	row         sdk.ThreadDirectoryRow
	workspaceID string
	cwd         string
	autoSubmit  string
	err         error
}

type submitResultMsg struct {
	threadID sdk.ID
	receipt  sdk.Receipt
	err      error
}

type abortResultMsg struct {
	threadID sdk.ID
	err      error
}

type tickMsg struct{ now time.Time }

type dirRefreshTickMsg struct{}

// Child-to-root intent messages.

type FocusRailMsg struct{}
type FocusComposerMsg struct{}
type SwitchThreadMsg struct{ ThreadID sdk.ID }
type ExpandWorkspaceMsg struct {
	WorkspaceID string
	Expanded    bool
}
type ToggleShowAllThreadsMsg struct {
	WorkspaceID string
}
type ToggleWorkspacesSectionMsg struct{}
type CreateThreadMsg struct {
	WorkspaceID string
	CWD         string
}
type SubmitPromptMsg struct {
	Text     string
	FollowUp bool
}
type SlashCommandMsg struct {
	Command string
	Raw     string
}
type AbortThreadMsg struct{}
type ToggleHelpMsg struct{}

// watchLease tracks one active watch channel and its cancellation handle.
type watchLease[T any] struct {
	token  uint64
	cancel context.CancelFunc
	ch     <-chan T
}

func (w *watchLease[T]) stop() {
	if w.cancel != nil {
		w.cancel()
		w.cancel = nil
	}
	w.ch = nil
	w.token = 0
}

func nextFromChan[T any](ctx context.Context, token uint64, ch <-chan T, wrap func(uint64, T) tea.Msg, closed func(uint64) tea.Msg) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case v, ok := <-ch:
			if !ok {
				if closed != nil {
					return closed(token)
				}
				return nil
			}
			return wrap(token, v)
		}
	}
}

func newRequestID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "v2-" + hex.EncodeToString(b[:])
}
