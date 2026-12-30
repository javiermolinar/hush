package v2

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

type introHitRegion struct {
	row      int
	startX   int
	endX     int
	action   string
	threadID sdk.ID
}

func introAgeMinute(store *Store, now time.Time) int64 {
	if store == nil || store.ActiveThreadID.Valid() || store.Intro == nil || len(store.Intro.Attention) == 0 || now.IsZero() {
		return -1
	}
	return now.Unix() / 60
}

func formatIntroAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= time.Hour {
		return fmt.Sprintf("%dh %dm", d/time.Hour, d%time.Hour/time.Minute)
	}
	if d >= time.Minute {
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return fmt.Sprintf("%ds", d/time.Second)
}

func formatIntroContext(ctx ContextMeter, pal *theme.Palette) string {
	const cells = 12
	filled := 0
	if ctx.Window > 0 {
		used := min(ctx.Used, ctx.Window)
		filled = min(cells, int(0.5+float64(cells)*float64(used)/float64(ctx.Window)))
		if used > 0 {
			filled = max(1, filled)
		}
	}
	barRole := theme.RoleAccent
	if ctx.Percent >= 85 {
		barRole = theme.RoleWarning
	}
	bar := pal.Ink(barRole, strings.Repeat("▰", filled)) + pal.Ink(theme.RoleQuiet, strings.Repeat("▱", cells-filled))
	short := func(n uint64) string {
		s := strings.TrimSuffix(FormatTokens(n), " tok")
		if len(s) > 3 && s[len(s)-3:len(s)-1] == ".0" {
			return s[:len(s)-3] + s[len(s)-1:]
		}
		return s
	}
	label := short(ctx.Used) + " of " + short(ctx.Window)
	if ctx.Estimated {
		label += " (estimate)"
	}
	return bar + " " + pal.Ink(theme.RoleNormal, label)
}

func introFailureLabel(reason, detail string) string {
	detail = strings.TrimSpace(text.OneLine(detail))
	if detail != "" {
		return detail
	}
	switch reason {
	case "model_error":
		return "model error"
	case "no_model":
		return "no model configured"
	case "faulted":
		return "run faulted"
	case "orphaned":
		return "run orphaned"
	case "interrupted":
		return "interrupted"
	case "restart_limit":
		return "restart limit reached"
	case "turn_limit":
		return "turn limit reached"
	default:
		if r := strings.TrimSpace(text.OneLine(reason)); r != "" {
			return r
		}
		return "run failed"
	}
}

func (tv *ThreadViewModel) renderStartupIntro(store *Store, pal *theme.Palette, now time.Time, vpH int) ([]renderedRow, []introHitRegion) {
	margin := "  "
	if tv.width < 40 {
		margin = " "
	}
	marginW := len(margin)
	bodyW := max(1, tv.width-marginW-1)
	blank := renderedRow{line: text.Spaces(tv.width)}

	var rows []renderedRow
	var hits []introHitRegion

	addLine := func(content string) int {
		idx := len(rows)
		rows = append(rows, renderedRow{line: text.Fit(margin+content, tv.width)})
		return idx
	}
	addBlank := func() {
		rows = append(rows, blank)
	}

	addBlank()

	// Stats key-value table (runtime errors, sessions, run status, skills, context).
	labelW := min(12, max(1, bodyW/2))
	valueW := max(1, bodyW-labelW)
	addKV := func(label, value string) int {
		prefix := text.Fit(text.Truncate(label, labelW), labelW)
		if label != "" {
			prefix = pal.Ink(theme.RoleQuiet, prefix)
		}
		return addLine(prefix + value)
	}

	if errMsg := store.ConnectErr; errMsg != "" {
		addKV("runtime", pal.Ink(theme.RoleWarning, text.Truncate(text.OneLine(errMsg), valueW)))
	} else if store.IntroErr != "" {
		addKV("runtime", pal.Ink(theme.RoleWarning, text.Truncate(text.OneLine(store.IntroErr), valueW)))
	}

	// Sessions summary.
	var sessionsVal string
	if store.Intro != nil {
		s := store.Intro.Sessions
		if s.Open > 0 || s.Running > 0 || s.Quiet > 0 || s.Partial || len(store.Threads) == 0 {
			if s.Partial {
				sessionsVal = fmt.Sprintf("%d+ open · %d running · %d quiet (sample)", s.Open, s.Running, s.Quiet)
			} else {
				sessionsVal = fmt.Sprintf("%d open · %d running · %d quiet", s.Open, s.Running, s.Quiet)
			}
		} else {
			sessionsVal = fmt.Sprintf("%d listed", len(store.Threads))
		}
	} else if len(store.Threads) > 0 {
		sessionsVal = fmt.Sprintf("%d listed", len(store.Threads))
	} else if !store.Connected {
		sessionsVal = "·····"
	}
	if sessionsVal != "" {
		role := theme.RoleNormal
		if sessionsVal == "·····" {
			role = theme.RoleQuiet
		}
		addKV("sessions", pal.Ink(role, text.Truncate(sessionsVal, valueW)))
	}

	// Run status (actionable attention items).
	if store.Intro != nil && len(store.Intro.Attention) > 0 {
		extra := store.Intro.MoreAttention
		shown := 0
		for _, item := range store.Intro.Attention {
			if shown >= 3 {
				extra++
				continue
			}
			glyph := "✗ "
			glyphRole := theme.RoleError
			var detail string
			if item.Status == "parked" {
				glyph = "⏸ "
				glyphRole = theme.RoleWarning
				detail = "parked"
				if item.UntilMS != nil && *item.UntilMS > 0 {
					detail = "sleeping until " + time.UnixMilli(*item.UntilMS).Format("15:04")
				} else if r := strings.TrimSpace(text.OneLine(item.Reason)); r != "" {
					detail += " · " + r
				}
			} else if item.Issue != nil {
				detail = introFailureLabel(item.Issue.Reason, item.Issue.Detail)
				if item.Issue.EndedAtMS != nil && *item.Issue.EndedAtMS > 0 && !now.IsZero() {
					if age := now.Sub(time.UnixMilli(*item.Issue.EndedAtMS)); age >= time.Minute {
						detail += " · " + formatIntroAge(age) + " ago"
					}
				}
			} else {
				detail = introFailureLabel(item.Reason, "")
			}

			title := strings.TrimSpace(text.OneLine(item.Title))
			if title == "" && item.ThreadID.Valid() {
				title = "#" + string(item.ThreadID)
			}
			avail := max(1, valueW-text.Width(glyph))
			if text.Width(title)+3+text.Width(detail) > avail {
				title = text.Truncate(title, max(4, avail/3))
			}
			body := text.Truncate(title+"   "+detail, avail)
			label := ""
			if shown == 0 {
				label = "run status"
			}
			rowIdx := addKV(label, pal.Ink(glyphRole, glyph)+pal.Ink(theme.RoleNormal, body))
			if item.ThreadID.Valid() {
				hits = append(hits, introHitRegion{
					row:      rowIdx,
					startX:   marginW + labelW,
					endX:     min(tv.width, marginW+labelW+text.Width(glyph)+text.Width(body)),
					threadID: item.ThreadID,
				})
			}
			shown++
		}
		if shown > 0 {
			review := "/threads to review"
			if extra > 0 {
				review += " · +" + strconv.Itoa(extra) + " more"
			}
			if text.Width(review) > valueW {
				review = "/threads to review"
			}
			review = text.Truncate(review, valueW)
			rowIdx := addKV("", pal.Ink(theme.RoleAccent, review))
			hits = append(hits, introHitRegion{
				row:    rowIdx,
				startX: marginW + labelW,
				endX:   min(tv.width, marginW+labelW+text.Width(review)),
				action: "threads",
			})
		}
	}

	// Loaded skills count.
	if store.Intro != nil && (store.Intro.Skills != nil || store.Intro.MoreSkills > 0) {
		count := len(store.Intro.Skills) + store.Intro.MoreSkills
		addKV("skills", pal.Ink(theme.RoleNormal, text.Truncate(fmt.Sprintf("%d loaded", count), valueW)))
	}

	// Context meter.
	if ctx := store.ContextUsage(); ctx.Known {
		ctxLine := formatIntroContext(ctx, pal)
		if text.Width(ctxLine) > valueW {
			prefix := ""
			if ctx.Estimated {
				prefix = "~"
			}
			ctxLine = pal.Ink(theme.RoleNormal, text.Truncate(fmt.Sprintf("%s%d%% of %s", prefix, ctx.Percent, strings.TrimSuffix(FormatTokens(ctx.Window), " tok")), valueW))
		}
		addKV("context", ctxLine)
	}

	// Optional update hint from local cache (never blocks startup).
	if tv.updateNotice != "" {
		addKV("update", pal.Ink(theme.RoleAccent, text.Truncate(text.OneLine(tv.updateNotice), valueW)))
	}

	// Bottom hint when vertical room permits.
	if len(rows)+2 <= vpH {
		addBlank()
		wsName := store.ActiveWorkspaceName()
		if wsName == "" {
			wsName = "this workspace"
		}
		hint := "Start a conversation in " + wsName + " or press Tab to open the rail."
		if text.Width(hint) > bodyW {
			hint = "Start a conversation or press Tab for rail."
		}
		addLine(pal.Ink(theme.RoleQuiet, text.Truncate(hint, bodyW)))
	}

	return rows, hits
}
