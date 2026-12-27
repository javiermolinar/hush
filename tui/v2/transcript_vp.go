package v2

import (
	"slices"
	"strings"

	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
)

const maxCachedEntryBlocks = 128

// transcriptBlock represents one visible historical entry (possibly owning a
// collapsed tool burst or spawned subagent cards) in the active thread's transcript.
type transcriptBlock struct {
	entryIdx int
	entryID  sdk.ID
	burst    *collapsedBurst
	spawns   []subagentSpawnSpec
	hasImage bool
	isUser   bool
}

type blockIndexKey struct {
	threadID      sdk.ID
	entryCount    int
	firstEntryID  sdk.ID
	lastEntryID   sdk.ID
	showReasoning bool
}

type blockAnchor struct {
	block int // [0, len(blocks)] where len(blocks) is the live tail
	row   int // row offset inside block; len(block.lines) means the separator row after block
}

// transcriptViewport replaces bubbles/v2/viewport for the thread transcript so
// only the rows actually visible on screen are rendered and fitted.
type transcriptViewport struct {
	width  int
	height int

	atBottom      bool
	anchor        blockAnchor
	topAnchor     blockAnchor
	hasAbove      bool
	pendingScroll int
	yOffset       int

	visibleLines       []string
	visibleToggles     []transcriptToggle
	visibleCodeRows    []codeRowHit
	visibleHasCodeRow  []bool
	visibleCardToggle  []cardToggle
	visibleCardOpenLog []sdk.ID
	screensUp          int
}

func newTranscriptViewport(width, height int) transcriptViewport {
	return transcriptViewport{
		width:    max(1, width),
		height:   max(1, height),
		atBottom: true,
	}
}

func (v *transcriptViewport) Width() int     { return v.width }
func (v *transcriptViewport) Height() int    { return v.height }
func (v *transcriptViewport) AtBottom() bool { return v.atBottom }
func (v *transcriptViewport) YOffset() int   { return v.yOffset }

func (v *transcriptViewport) SetWidth(w int) {
	v.width = max(1, w)
}

func (v *transcriptViewport) SetHeight(h int) {
	v.height = max(1, h)
}

func (v *transcriptViewport) GotoBottom() {
	v.atBottom = true
	v.pendingScroll = 0
}

func (v *transcriptViewport) GotoTop() {
	v.atBottom = false
	v.anchor = blockAnchor{block: 0, row: 0}
	v.pendingScroll = 0
	v.yOffset = 0
}

func (v *transcriptViewport) ScrollBy(delta int) {
	if delta == 0 {
		return
	}
	if delta < 0 {
		if v.atBottom {
			if !v.hasAbove {
				return
			}
			v.atBottom = false
			v.anchor = v.topAnchor
		}
		v.pendingScroll += delta
		return
	}
	if v.atBottom {
		return
	}
	v.pendingScroll += delta
}

func (v *transcriptViewport) PageUp()   { v.ScrollBy(-max(1, v.height)) }
func (v *transcriptViewport) PageDown() { v.ScrollBy(max(1, v.height)) }

type pendingToolCall struct {
	args string
	at   uint64
}

// blockIndexState maintains incremental burst-grouping and thought-folding
// state across append-only transcript updates without allocating per-entry maps.
type blockIndexState struct {
	pending           map[string]pendingToolCall
	curBurst          *collapsedBurst
	pendingThoughtIdx int
	hasPendingThought bool
}

func (st *blockIndexState) appendEntries(blocks []transcriptBlock, entries []sdk.Entry, baseIdx int, showReasoning bool) []transcriptBlock {
	if len(entries) == 0 {
		return blocks
	}
	for offset, e := range entries {
		if isSubagentMergeInput(e) {
			// Synthetic merge continuation prompt; the subagent card directly above
			// already displays the merged worker results.
			continue
		}
		hasText := false
		hasThought := false
		hasOtherVisible := false
		isUserTurn := false
		onlyToolResults := len(e.Messages) > 0
		var ownedBurst *collapsedBurst
		var spawns []subagentSpawnSpec
		hideEntry := false

		for mi, msg := range e.Messages {
			if msg.Role != "toolResult" {
				onlyToolResults = false
			}
			switch msg.Role {
			case "user":
				st.hasPendingThought = false
				st.curBurst = nil
				hasOtherVisible = true
				isUserTurn = true
			case "toolResult":
				var call pendingToolCall
				if st.pending != nil {
					call = st.pending[msg.CallID]
					delete(st.pending, msg.CallID)
				}
				if spawn, ok := parseSubagentSpawn(msg, call.args); ok {
					spawns = append(spawns, spawn)
					if ownedBurst == nil {
						st.curBurst = nil
					}
					if !showReasoning && st.hasPendingThought && st.pendingThoughtIdx >= 0 && st.pendingThoughtIdx < len(blocks) {
						blocks = slices.Delete(blocks, st.pendingThoughtIdx, st.pendingThoughtIdx+1)
					}
					st.hasPendingThought = false
					continue
				}
				if st.curBurst == nil {
					st.curBurst = &collapsedBurst{ownerID: e.ID}
					ownedBurst = st.curBurst
					if !showReasoning && st.hasPendingThought && st.pendingThoughtIdx >= 0 && st.pendingThoughtIdx < len(blocks) {
						blocks = slices.Delete(blocks, st.pendingThoughtIdx, st.pendingThoughtIdx+1)
					}
					st.hasPendingThought = false
				} else if ownedBurst == nil {
					hideEntry = true
				}
				st.curBurst.add(baseIdx+offset, mi, msg, call.args, call.at)
			case "assistant":
				if msg.StopReason == "aborted" || msg.Error != "" {
					st.hasPendingThought = false
					st.curBurst = nil
					hasOtherVisible = true
				}
				for _, blk := range msg.Blocks {
					switch blk.Type {
					case "text":
						if strings.TrimSpace(blk.Text) != "" {
							hasText = true
							st.hasPendingThought = false
							st.curBurst = nil
						}
					case "thinking":
						if strings.TrimSpace(blk.Text) != "" {
							hasThought = true
						}
					case "toolCall":
						if st.pending == nil {
							st.pending = make(map[string]pendingToolCall)
						}
						st.pending[blk.ID] = pendingToolCall{args: string(blk.Arguments), at: msg.TimestampMS}
					}
				}
			}
		}
		if onlyToolResults && ownedBurst == nil && len(spawns) == 0 {
			hideEntry = true
		}
		if len(spawns) > 0 {
			hideEntry = false
		}
		isThoughtOnly := hasThought && !hasText && !hasOtherVisible && !onlyToolResults && len(spawns) == 0
		if isThoughtOnly && !showReasoning {
			if st.curBurst != nil || st.hasPendingThought {
				hideEntry = true
			} else {
				st.hasPendingThought = true
				st.pendingThoughtIdx = len(blocks)
			}
		}
		if hideEntry {
			continue
		}
		blocks = append(blocks, transcriptBlock{
			entryIdx: baseIdx + offset,
			entryID:  e.ID,
			burst:    ownedBurst,
			spawns:   spawns,
			hasImage: entryHasImage(e),
			isUser:   isUserTurn && !isSubagentResultsEntry(e),
		})
	}
	return blocks
}

type codeRowHit struct {
	threadID sdk.ID
	entryID  sdk.ID
	msgIdx   int
	index    int
	runnable bool
	runStart int
	runEnd   int
}

type toggleKind uint8

const (
	toggleNone toggleKind = iota
	toggleThought
	toggleBurst
	toggleToolItem
	toggleLiveTool
)

type transcriptToggle struct {
	kind          toggleKind
	entryID       sdk.ID
	key           string
	singleToolKey string // non-empty on a 1-item burst with expandable content
	expanded      bool
}

type renderedRow struct {
	line        string
	anchor      blockAnchor
	toggle      transcriptToggle
	hasCodeRow  bool
	codeRow     codeRowHit
	cardToggle  cardToggle
	cardOpenLog sdk.ID
}

func (v *transcriptViewport) setVisibleRows(rows []renderedRow, width, height int, hasAbove bool) {
	if cap(v.visibleLines) < height {
		v.visibleLines = make([]string, height)
		v.visibleToggles = make([]transcriptToggle, height)
		v.visibleCodeRows = make([]codeRowHit, height)
		v.visibleHasCodeRow = make([]bool, height)
		v.visibleCardToggle = make([]cardToggle, height)
		v.visibleCardOpenLog = make([]sdk.ID, height)
	} else {
		v.visibleLines = v.visibleLines[:height]
		v.visibleToggles = v.visibleToggles[:height]
		v.visibleCodeRows = v.visibleCodeRows[:height]
		v.visibleHasCodeRow = v.visibleHasCodeRow[:height]
		v.visibleCardToggle = v.visibleCardToggle[:height]
		v.visibleCardOpenLog = v.visibleCardOpenLog[:height]
	}
	blank := text.Spaces(width)
	for i := range height {
		if i < len(rows) {
			v.visibleLines[i] = rows[i].line
			v.visibleToggles[i] = rows[i].toggle
			v.visibleCodeRows[i] = rows[i].codeRow
			v.visibleHasCodeRow[i] = rows[i].hasCodeRow
			v.visibleCardToggle[i] = rows[i].cardToggle
			v.visibleCardOpenLog[i] = rows[i].cardOpenLog
		} else {
			v.visibleLines[i] = blank
			v.visibleToggles[i] = transcriptToggle{}
			v.visibleCodeRows[i] = codeRowHit{}
			v.visibleHasCodeRow[i] = false
			v.visibleCardToggle[i] = cardToggle{}
			v.visibleCardOpenLog[i] = ""
		}
	}
	if len(rows) > 0 {
		v.topAnchor = rows[0].anchor
	} else {
		v.topAnchor = blockAnchor{}
	}
	v.hasAbove = hasAbove
	if !hasAbove {
		v.yOffset = 0
	} else {
		v.yOffset = max(1, v.topAnchor.block*4+v.topAnchor.row)
	}
}
