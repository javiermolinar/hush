package v2

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/admission"
	"github.com/javiermolinar/hush/tui/internal/theme"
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
	WatchPlans(context.Context, string, int) <-chan sdk.PlanListUpdate
	WatchPlan(context.Context, string, string) <-chan sdk.PlanUpdate
	WatchPlanActivity(context.Context, sdk.ID) <-chan sdk.PlanActivityUpdate
	PlanHistory(context.Context, string, string, sdk.ID) (sdk.PlanHistoryPage, error)
	SetPlanClosed(context.Context, string, string, bool) error
	RunPlan(context.Context, sdk.ID, sdk.PlanSelection) (sdk.ID, error)
	RunPlanInWorktree(context.Context, sdk.PlanWorktreeSource, sdk.PlanSelection) (sdk.PlanWorktreeRun, error)
	WatchSubagents(context.Context, sdk.ID) <-chan sdk.SubagentUpdate
	ModelCatalog(context.Context, sdk.ID) (sdk.ModelCatalog, error)
	SearchModelCatalog(context.Context, sdk.ID, string) (sdk.ModelCatalog, error)
	NewCatalogThread(context.Context, string, sdk.Model, string) (sdk.Thread, error)
	ConfigureCatalogThread(context.Context, sdk.ID, *sdk.Model, string) error
	Settings(context.Context) (sdk.SettingsSnapshot, error)
	ConfigureSettings(context.Context, sdk.SettingsChange) (sdk.SettingsSnapshot, error)
	GitDiffSummary(context.Context, sdk.ID, string) (sdk.GitDiffSummary, error)
	GitDiffSummaryAt(context.Context, string) (sdk.GitDiffSummary, error)
	GitDiffFile(context.Context, sdk.ID, string, int) (sdk.GitDiffPatch, error)
	GitDiffFileAt(context.Context, string, string, int) (sdk.GitDiffPatch, error)
	GetImage(context.Context, sdk.ImageRef) (sdk.Image, error)
}

var _ Backend = (*sdk.Client)(nil)

// Server-event edge messages. All I/O converts into these messages before
// entering RootModel.Update so state mutations stay single-threaded.

type helloMsg struct {
	token uint64
	hello sdk.Hello
	err   error
}

type helloProbeRetryMsg uint64

type dirRetryMsg struct{ seq uint64 }

type dirLoadedMsg struct {
	indexing   bool
	seq        uint64
	page       int
	threads    []sdk.ThreadDirectoryRow
	workspaces []*sdk.ThreadWorkspace
	nextCursor string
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

type plansListMsg struct {
	token  uint64
	update sdk.PlanListUpdate
}

type plansListClosedMsg struct{ token uint64 }

type planDetailMsg struct {
	token  uint64
	planID string
	update sdk.PlanUpdate
}

type planDetailClosedMsg struct{ token uint64 }

type planHistoryMsg struct {
	planID    string
	workspace string
	before    sdk.ID
	page      sdk.PlanHistoryPage
	err       error
}

type planActivityMsg struct {
	token    uint64
	threadID sdk.ID
	update   sdk.PlanActivityUpdate
}

type planActivityClosedMsg struct{ token uint64 }

type planActionMsg struct {
	kind        string
	requestID   string
	threadID    sdk.ID
	originID    sdk.ID
	fresh       bool
	row         sdk.ThreadDirectoryRow
	workspaceID string
	cwd         string
	model       *sdk.Model
	thinking    string
	err         error
}

type subagentsMsg struct {
	token    uint64
	threadID sdk.ID
	update   sdk.SubagentUpdate
}

type subagentsClosedMsg struct{ token uint64 }

type planSubagentsMsg struct {
	token    uint64
	threadID sdk.ID
	update   sdk.SubagentUpdate
}

type planSubagentsClosedMsg struct{ token uint64 }

type catalogLoadedMsg struct {
	token   uint64
	query   string
	remote  bool
	catalog sdk.ModelCatalog
	err     error
}

type settingsLoadedMsg struct {
	settings sdk.SettingsSnapshot
	err      error
}

type configAppliedMsg struct {
	notice   string
	settings *sdk.SettingsSnapshot
	err      error
}

type diffSummaryLoadedMsg struct {
	summary sdk.GitDiffSummary
	err     error
}

type diffPatchLoadedMsg struct {
	fileIndex int
	patch     sdk.GitDiffPatch
	err       error
}

type imageLoadedMsg struct {
	ref sdk.ImageRef
	img sdk.Image
	err error
}

type threadCreatedMsg struct {
	selectionSeq uint64
	row          sdk.ThreadDirectoryRow
	workspaceID  string
	cwd          string
	autoSubmit   *SubmitPromptMsg
	requestID    string
	model        *sdk.Model
	thinking     string
	notice       string
	configErr    error
	err          error
}

type submitResultMsg struct {
	requestID string
	threadID  sdk.ID
	receipt   sdk.Receipt
	err       error
}

type abortResultMsg struct {
	threadID sdk.ID
	snapshot admission.StopSnapshot[submissionPayload]
	result   sdk.StopResult
	legacy   bool
	err      error
}

type tickMsg struct {
	gen uint64
	now time.Time
}

type waveTickMsg struct {
	gen uint64
}

type dirRefreshTickMsg struct{}

type kittyResizeMsg struct{ gen uint64 }

// Child-to-root intent messages.

type FocusRailMsg struct{}
type FocusComposerMsg struct{}
type SwitchThreadMsg struct{ ThreadID sdk.ID }
type ExpandWorkspaceMsg struct {
	WorkspaceID string
	Expanded    bool
}
type ToggleShowAllWorkspacesMsg struct{}
type ToggleShowAllThreadsMsg struct {
	WorkspaceID string
}
type ToggleOpenRowMsg struct{}
type ToggleShowAllOpenMsg struct{}
type DismissOpenThreadMsg struct {
	ThreadID sdk.ID
}
type ToggleWorkspacesSectionMsg struct{}
type TogglePlansSectionMsg struct{}
type ToggleAgentsSectionMsg struct{}
type OpenPlanMsg struct {
	PlanID      string
	Workspace   string
	FromRailKey string
}
type ClosePlanViewMsg struct{}
type OpenPlansListMsg struct {
	FromRailKey string
}
type OpenAgentLogMsg struct {
	WorkerID    sdk.ID
	ThreadID    sdk.ID
	FromRailKey string
}
type CloseAgentLogMsg struct{}
type PlanRefreshMsg struct {
	PlanID    string
	Workspace string
}
type PlanHistoryRequestMsg struct {
	PlanID    string
	Workspace string
	Before    sdk.ID
}
type PlanRunMsg struct {
	PlanID    string
	Workspace string
	Revision  uint64
	StepIDs   []string
	Worktree  bool
	RequestID string
}
type PlanToggleCloseMsg struct {
	PlanID    string
	Workspace string
	Closed    bool
}
type CloseOverlayMsg struct{}
type RunPaletteActionMsg struct{ ActionID string }
type SearchModelCatalogMsg struct{ Query string }
type ApplyModelMsg struct {
	Model          sdk.Model
	Level          string
	ThinkingLevels []string
	Default        bool
}
type ApplyThinkingMsg struct {
	Level   string
	Default bool
}
type ApplyReasoningMsg struct{ Mode sdk.ReasoningMode }
type ApplyDetailedToolsMsg struct{ Enabled bool }
type detailedToolsSavedMsg struct {
	seq     uint64
	enabled bool
	err     error
}
type OpenDiffFileMsg struct {
	Revision  string
	FileIndex int
}
type RefreshDiffMsg struct{ Baseline string }
type PreviewThemeMsg struct {
	Theme themePreview
}
type ApplyThemeMsg struct {
	Theme themePreview
}
type themesLoadedMsg struct {
	book theme.Book
}
type themeSavedMsg struct {
	name  string
	fills theme.FillMode
	err   error
}
type CreateThreadMsg struct {
	selectionSeq uint64
	WorkspaceID  string
	CWD          string
}
type SubmitPromptMsg struct {
	ThreadID     sdk.ID
	newThread    CreateThreadMsg // target when Enter was pressed before selecting a thread
	Text         string
	FollowUp     bool
	Images       []sdk.Image
	requestID    string
	originID     sdk.ID
	draft        composerDraft
	stagedImages []stagedImage
}
type PasteImagePathMsg struct {
	ThreadID sdk.ID
	Path     string
}
type stagedImageLoadedMsg struct {
	threadID sdk.ID
	label    string
	img      sdk.Image
	err      error
}
type SlashCommandMsg struct {
	Command string
	Args    string
	Raw     string
}
type AbortThreadMsg struct{ ThreadID sdk.ID }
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
