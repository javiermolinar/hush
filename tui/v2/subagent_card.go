package v2

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const (
	subagentResultsKind  = "hush.subagent.results"
	subagentMergePrompt  = "Your subagents finished, and their results are in the previous message. Continue the task with them."
	subagentFoldMinLines = 12
	subagentExpandedMax  = 8
)

var (
	reSubagentResultLine = regexp.MustCompile(`^Subagent\s+([1-9][0-9]{0,15})\s*·\s*(\S+)`)
	reSubagentStarted    = regexp.MustCompile(`^Started subagent\s+([1-9][0-9]{0,15})\.`)
)

type cardID struct{ entry, worker sdk.ID }
type cardToggle struct {
	id       cardID
	expanded bool
}

func isSubagentResultsEntry(e sdk.Entry) bool {
	return e.Kind == subagentResultsKind
}

func isSubagentMergeInput(e sdk.Entry) bool {
	if e.Kind != "pi.user" || len(e.Messages) != 1 || e.Messages[0].Role != "user" {
		return false
	}
	var b strings.Builder
	for _, blk := range e.Messages[0].Blocks {
		if blk.Type == "text" {
			b.WriteString(blk.Text)
		}
	}
	return strings.TrimSpace(b.String()) == subagentMergePrompt
}

type subagentCardSpec struct {
	workerID sdk.ID
	status   string
}

func parseSubagentResultEntry(e sdk.Entry) []subagentCardSpec {
	var specs []subagentCardSpec
	for _, msg := range e.Messages {
		for _, blk := range msg.Blocks {
			if blk.Type != "text" {
				continue
			}
			for _, ln := range strings.Split(blk.Text, "\n") {
				ln = strings.TrimSpace(ln)
				if m := reSubagentResultLine.FindStringSubmatch(ln); len(m) == 3 {
					wid := sdk.ID(m[1])
					specs = append(specs, subagentCardSpec{
						workerID: wid,
						status:   m[2],
					})
				}
			}
		}
	}
	return specs
}

// Use only the committed result for status. A worker watch can arrive later
// or still describe a running worker. Its public text is a preview, not a
// structured review from which to infer severities, counts or filenames.
func renderSubagentResultEntry(store *Store, e sdk.Entry, pal *theme.Palette, bodyW, paneW int, expandedMap map[cardID]bool) cachedEntry {
	out := cachedEntry{cardToggleYs: make(map[int]cardToggle), cardOpenLogYs: make(map[int]sdk.ID)}
	innerW := max(1, bodyW-2)
	appendLine := func(content string) {
		line := pal.Ink(theme.RoleSubagent, "▎ ") + text.Fit(content, innerW)
		out.lines = append(out.lines, text.Fit("  "+pal.PaintChrome(line)+" ", paneW))
	}
	for _, spec := range parseSubagentResultEntry(e) {
		if len(out.lines) > 0 {
			out.lines = append(out.lines, text.Spaces(paneW))
		}
		id := cardID{entry: e.ID, worker: spec.workerID}
		worker, found := store.FindSubagent(spec.workerID)
		title := "subagent #" + string(spec.workerID)
		model, report := "", ""
		if found {
			w := worker.Worker
			title = FormatAgentRole(w)
			model = FormatShortModel(w.Model)
			report = strings.TrimSpace(w.Text)
			if report == "" {
				report = strings.TrimSpace(w.Detail)
			}
		}
		lines := 0
		if report != "" {
			lines = 1 + strings.Count(report, "\n")
		}
		expanded, ok := expandedMap[id]
		if !ok {
			expanded = lines > 0 && lines <= subagentFoldMinLines
		}
		hit := cardToggle{id: id, expanded: expanded}
		mark, hint := "", ""
		if lines > 0 {
			mark, hint = "▸ ", "click to expand"
			if expanded {
				mark, hint = "▾ ", "click to fold"
			}
			out.cardToggleYs[len(out.lines)] = hit
		}
		left := pal.Ink(theme.RoleSubagent, mark) + pal.Ink(theme.RoleStrong, title)
		if model != "" {
			left += pal.Ink(theme.RoleQuiet, " · "+model)
		}
		statusRole := theme.RoleQuiet
		switch spec.status {
		case "ok":
			statusRole = theme.RoleSuccess
		case "failed", "timed_out":
			statusRole = theme.RoleError
		}
		left += pal.Ink(theme.RoleQuiet, " · ") + pal.Ink(statusRole, text.OneLine(spec.status))
		if text.Width(left)+len(hint)+2 > innerW {
			hint = ""
		}
		appendLine(joinLeftRight(left, pal.Ink(theme.RoleQuiet, hint)+" ", innerW))
		if lines == 0 {
			continue
		}
		if !expanded {
			out.cardToggleYs[len(out.lines)] = hit
			appendLine(pal.Ink(theme.RoleQuiet, fmt.Sprintf("  %d lines", lines)))
			continue
		}
		shown := min(subagentExpandedMax, lines)
		for range shown {
			var line string
			line, report, _ = strings.Cut(report, "\n")
			out.cardToggleYs[len(out.lines)] = hit
			appendLine("  " + pal.Ink(theme.RoleSecondary, text.Truncate(text.OneLine(line), max(1, innerW-3))))
		}
		footer := "  "
		if lines > shown {
			footer += pal.Ink(theme.RoleQuiet, fmt.Sprintf("+%d more · ", lines-shown))
		}
		out.cardOpenLogYs[len(out.lines)] = spec.workerID
		appendLine(footer + pal.Ink(theme.RoleAccent, "alt+f") + pal.Ink(theme.RoleQuiet, " full report"))
	}
	if len(out.lines) == 0 {
		appendLine(pal.Ink(theme.RoleQuiet, "Subagent results"))
	}
	return out
}

type subagentSpawnSpec struct {
	workerID    sdk.ID
	prompt      string
	step        string
	readOnly    bool
	worktree    string
	model       string
	timestampMS uint64
}

type subagentToolArgs struct {
	Prompt   string `json:"prompt"`
	Step     string `json:"step"`
	ReadOnly *bool  `json:"read_only"`
	Worktree string `json:"worktree"`
	Model    string `json:"model"`
	ModelRef *struct {
		Provider string `json:"provider"`
		ModelID  string `json:"modelId"`
	} `json:"model_ref"`
}

func parseSubagentSpawn(msg sdk.Message, callArgs string) (subagentSpawnSpec, bool) {
	if msg.Role != "toolResult" || msg.Name != "subagent" || (msg.IsError != nil && *msg.IsError) {
		return subagentSpawnSpec{}, false
	}
	var workerID sdk.ID
	for _, blk := range msg.Blocks {
		if blk.Type != "text" {
			continue
		}
		if m := reSubagentStarted.FindStringSubmatch(strings.TrimSpace(blk.Text)); len(m) == 2 {
			workerID = sdk.ID(m[1])
			break
		}
	}
	if !workerID.Valid() {
		return subagentSpawnSpec{}, false
	}
	spec := subagentSpawnSpec{
		workerID:    workerID,
		readOnly:    true,
		timestampMS: msg.TimestampMS,
	}
	if callArgs != "" {
		var args subagentToolArgs
		if json.Unmarshal([]byte(callArgs), &args) == nil {
			spec.prompt = compactOneLine(args.Prompt, 512)
			spec.step = compactOneLine(args.Step, 128)
			if args.ReadOnly != nil {
				spec.readOnly = *args.ReadOnly
			}
			spec.worktree = compactOneLine(args.Worktree, 128)
			if args.ModelRef != nil && args.ModelRef.ModelID != "" {
				rawModel := args.ModelRef.ModelID
				if args.ModelRef.Provider != "" {
					rawModel = args.ModelRef.Provider + "/" + rawModel
				}
				spec.model = compactOneLine(rawModel, 128)
			} else if args.Model != "" {
				spec.model = compactOneLine(args.Model, 128)
			}
		}
	}
	return spec, true
}

func compactOneLine(raw string, maxBytes int) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if maxBytes > 0 && len(s) > maxBytes {
		s = text.Limit(s, maxBytes)
	}
	return strings.Join(strings.Fields(text.OneLine(s)), " ")
}

func latestWorkerActivityLine(raw string) string {
	rem := strings.TrimRight(raw, " \t\r\n")
	for rem != "" {
		idx := strings.LastIndexByte(rem, '\n')
		var line string
		if idx < 0 {
			line = rem
			rem = ""
		} else {
			line = rem[idx+1:]
			rem = rem[:idx]
		}
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return compactOneLine(trimmed, 256)
		}
	}
	return ""
}

func renderSubagentSpawnEntry(store *Store, spawns []subagentSpawnSpec, pal *theme.Palette, bodyW, paneW int) cachedEntry {
	out := cachedEntry{cardOpenLogYs: make(map[int]sdk.ID)}
	appendSubagentSpawnCards(&out, store, spawns, pal, bodyW, paneW)
	return out
}

func hashSubagentSpawns(spawns []subagentSpawnSpec) uint64 {
	var h uint64 = 14695981039346656037
	for _, s := range spawns {
		h = fnvMix(h, string(s.workerID))
		h = fnvMix(h, s.prompt)
		h = fnvMix(h, s.step)
		if s.readOnly {
			h = fnvMix(h, "ro")
		} else {
			h = fnvMix(h, "rw")
		}
		h = fnvMix(h, s.worktree)
		h = fnvMix(h, s.model)
	}
	return h
}

func appendSubagentSpawnCards(out *cachedEntry, store *Store, spawns []subagentSpawnSpec, pal *theme.Palette, bodyW, paneW int) {
	if len(spawns) == 0 {
		return
	}
	innerW := max(1, bodyW-2)
	appendLine := func(content string, workerID sdk.ID) {
		if workerID.Valid() {
			if out.cardOpenLogYs == nil {
				out.cardOpenLogYs = make(map[int]sdk.ID)
			}
			out.cardOpenLogYs[len(out.lines)] = workerID
		}
		line := pal.Ink(theme.RoleSubagent, "▎ ") + text.Fit(content, innerW)
		out.lines = append(out.lines, text.Fit("  "+pal.PaintChrome(line)+" ", paneW))
	}
	for _, spec := range spawns {
		if len(out.lines) > 0 {
			out.lines = append(out.lines, text.Spaces(paneW))
		}
		worker, found := store.FindSubagent(spec.workerID)
		var openTarget sdk.ID
		var title, model, status string
		if found {
			openTarget = spec.workerID
			w := worker.Worker
			title = FormatAgentRole(w)
			model = FormatShortModel(w.Model)
			switch {
			case w.Active():
				status = pal.Ink(theme.RoleRunning, "◐ "+text.OneLine(w.Status))
			case w.Status == "ok":
				status = pal.Ink(theme.RoleSuccess, "✓ ok")
			case w.Status == "cancelled":
				status = pal.Ink(theme.RoleQuiet, "✗ cancelled")
			default:
				status = pal.Ink(theme.RoleError, "✗ "+text.OneLine(w.Status))
			}
		} else {
			switch {
			case spec.step != "":
				title = "step " + spec.step
			case spec.readOnly:
				title = "reader #" + string(spec.workerID)
			default:
				title = "worker #" + string(spec.workerID)
			}
			if spec.model != "" {
				model = FormatShortModel(spec.model)
				if model == "" {
					model = spec.model
				}
			}
			status = pal.Ink(theme.RoleQuiet, "started")
		}
		titleText := text.Truncate(title, 28)
		modelText := text.Truncate(model, 24)
		worktreeText := text.Truncate(spec.worktree, 24)

		statusPart := pal.Ink(theme.RoleQuiet, " · ") + status
		baseLeft := pal.Ink(theme.RoleSubagent, "↳ ") + pal.Ink(theme.RoleStrong, titleText)
		mid := ""
		if modelText != "" {
			cand := pal.Ink(theme.RoleQuiet, " · "+modelText)
			if text.Width(baseLeft)+text.Width(cand)+text.Width(statusPart) <= innerW {
				mid += cand
			}
		}
		if worktreeText != "" {
			cand := pal.Ink(theme.RoleQuiet, " · ⌥ "+worktreeText)
			if text.Width(baseLeft)+text.Width(mid)+text.Width(cand)+text.Width(statusPart) <= innerW {
				mid += cand
			}
		}
		left := baseLeft + mid + statusPart

		right := ""
		if found {
			fullHint := pal.Ink(theme.RoleAccent, "alt+f") + pal.Ink(theme.RoleQuiet, " open log") + " "
			shortHint := pal.Ink(theme.RoleAccent, "open log") + " "
			switch {
			case text.Width(left)+text.Width(fullHint)+1 <= innerW:
				right = fullHint
			case text.Width(left)+text.Width(shortHint)+1 <= innerW:
				right = shortHint
			}
		} else if spec.timestampMS > 0 {
			stamp := pal.Ink(theme.RoleQuiet, time.UnixMilli(int64(spec.timestampMS)).Local().Format("15:04")) + " "
			if text.Width(left)+text.Width(stamp)+1 <= innerW {
				right = stamp
			}
		}
		appendLine(joinLeftRight(left, right, innerW), openTarget)

		subtitle := spec.prompt
		if subtitle == "" {
			workerTitle := ""
			if found {
				wt := compactOneLine(worker.Worker.Title, 256)
				if wt != "" && !strings.EqualFold(wt, title) {
					workerTitle = wt
				}
			}
			stepLabel := ""
			if spec.step != "" {
				stepLabel = "step " + spec.step
			}
			switch {
			case stepLabel != "" && workerTitle != "":
				subtitle = stepLabel + " · " + workerTitle
			case stepLabel != "" && !strings.EqualFold(stepLabel, title):
				subtitle = stepLabel
			default:
				subtitle = workerTitle
			}
		}
		if subtitle != "" {
			appendLine("  "+pal.Ink(theme.RoleSecondary, text.Truncate(subtitle, max(1, innerW-3))), openTarget)
		}

		if found && worker.Worker.Active() {
			if activity := latestWorkerActivityLine(worker.Worker.Text); activity != "" {
				role := theme.RoleQuiet
				if strings.HasSuffix(activity, "· failed") {
					role = theme.RoleError
				}
				appendLine("  "+pal.Ink(role, text.Truncate(activity, max(1, innerW-3))), openTarget)
			}
		}
	}
}
