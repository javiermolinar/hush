import AppKit
import Charts
import SwiftUI

enum MetricsTimeWindow: String, CaseIterable, Identifiable {
    case h24 = "24h"
    case d7 = "7d"
    case d30 = "30d"
    case all = "all"

    var id: String { rawValue }
    var title: String {
        switch self {
        case .h24: return "24h"
        case .d7: return "7d"
        case .d30: return "30d"
        case .all: return "All"
        }
    }
    var seriesBucket: String { self == .h24 ? "hour" : "day" }
}

enum MetricsTurnFilter: String, CaseIterable, Identifiable {
    case all = "all"
    case first = "first"
    case followup = "followup"

    var id: String { rawValue }
    var title: String {
        switch self {
        case .all: return "All"
        case .first: return "Turn 1"
        case .followup: return "Follow-up"
        }
    }
}

enum MetricsChartMode: String, CaseIterable, Identifiable {
    case spend = "Spend"
    case tokens = "Tokens"
    case cacheHit = "Cache %"
    case outcomes = "Switch / Abort %"

    var id: String { rawValue }
}

enum MetricsBreakdownTab: String, CaseIterable, Identifiable {
    case workspace = "By Workspace"
    case model = "By Model"
    case overhead = "Overhead (call_kind)"

    var id: String { rawValue }
}

enum BreakdownSortField: String {
    case name, runs, calls, share, tokens, cacheHit, tokPerSec, retries, switchRate, cacheCost, cost
}

@MainActor
final class MetricsDashboardModel: ObservableObject {
    @Published var window: MetricsTimeWindow = .d7
    @Published var selectedWorkspaceId: String? = nil
    @Published var turnScope: MetricsTurnFilter = .all
    @Published var chartMode: MetricsChartMode = .spend
    @Published var breakdownTab: MetricsBreakdownTab = .workspace
    @Published var sortField: BreakdownSortField = .cost
    @Published var sortAscending: Bool = false

    @Published var summary: MetricsSummary?
    @Published var workspaceChoices: [MetricsBreakdownRow] = []
    @Published var workspaceRows: [MetricsBreakdownRow] = []
    @Published var modelRows: [MetricsBreakdownRow] = []
    @Published var overheadRows: [MetricsBreakdownRow] = []
    @Published var seriesByModel: MetricsSeries?
    @Published var seriesTotals: MetricsSeries?
    @Published var outliers: [MetricsOutlier] = []
    @Published var isLoading: Bool = false
    @Published var errorMessage: String?
    @Published var lastUpdated: Date?

    private let runner: MetricsCLIRunner
    private var generation: Int = 0

    init(runner: MetricsCLIRunner) {
        self.runner = runner
    }

    func toggleSort(_ field: BreakdownSortField) {
        if sortField == field {
            sortAscending.toggle()
        } else {
            sortField = field
            sortAscending = (field == .name)
        }
    }

    func sortedRows(_ rows: [MetricsBreakdownRow]) -> [MetricsBreakdownRow] {
        rows.sorted { a, b in
            let cmp: Bool
            switch sortField {
            case .name: cmp = a.displayName.localizedCaseInsensitiveCompare(b.displayName) == .orderedAscending
            case .runs: cmp = a.runs < b.runs
            case .calls: cmp = a.calls < b.calls
            case .share: cmp = a.share < b.share
            case .tokens: cmp = a.tokens.total < b.tokens.total
            case .cacheHit: cmp = (a.cacheHitRate ?? -1) < (b.cacheHitRate ?? -1)
            case .tokPerSec: cmp = (a.outputTokPerSecP50 ?? -1) < (b.outputTokPerSecP50 ?? -1)
            case .retries: cmp = a.rateLimitRetries < b.rateLimitRetries
            case .switchRate: cmp = (a.switchedRate ?? -1) < (b.switchedRate ?? -1)
            case .cacheCost: cmp = a.cacheCostUsd < b.cacheCostUsd
            case .cost: cmp = a.costUsd < b.costUsd
            }
            if cmp == false && !equalSort(a, b) {
                return sortAscending ? false : true
            }
            return sortAscending ? cmp : !cmp
        }
    }

    private func equalSort(_ a: MetricsBreakdownRow, _ b: MetricsBreakdownRow) -> Bool {
        switch sortField {
        case .name: return a.displayName.caseInsensitiveCompare(b.displayName) == .orderedSame
        case .runs: return a.runs == b.runs
        case .calls: return a.calls == b.calls
        case .share: return a.share == b.share
        case .tokens: return a.tokens.total == b.tokens.total
        case .cacheHit: return a.cacheHitRate == b.cacheHitRate
        case .tokPerSec: return a.outputTokPerSecP50 == b.outputTokPerSecP50
        case .retries: return a.rateLimitRetries == b.rateLimitRetries
        case .switchRate: return a.switchedRate == b.switchedRate
        case .cacheCost: return a.cacheCostUsd == b.cacheCostUsd
        case .cost: return a.costUsd == b.costUsd
        }
    }

    func selectWorkspace(_ workspaceId: String?) {
        if selectedWorkspaceId == workspaceId {
            selectedWorkspaceId = nil
        } else {
            selectedWorkspaceId = workspaceId
        }
        refresh()
    }

    func cancelPending() {
        generation += 1
        isLoading = false
    }

    func refresh() {
        generation += 1
        let gen = generation
        isLoading = true
        errorMessage = nil

        let sinceArg = window.rawValue
        let bucketArg = window.seriesBucket
        let turnArg = turnScope.rawValue
        let wsArg = selectedWorkspaceId
        let runner = self.runner

        var unscopedArgs = ["--since", sinceArg]
        if turnArg != "all" {
            unscopedArgs += ["--turns", turnArg]
        }
        var scopedArgs = unscopedArgs
        if let ws = wsArg, !ws.isEmpty {
            scopedArgs += ["--workspace", ws]
        }
        unscopedArgs.append("--json")
        scopedArgs.append("--json")

        let finalScopedArgs = scopedArgs
        let finalUnscopedArgs = unscopedArgs

        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            let group = DispatchGroup()
            let lock = NSLock()

            var summary: MetricsSummary?
            var allWs: MetricsBreakdown?
            var wsBD: MetricsBreakdown?
            var modelBD: MetricsBreakdown?
            var overheadBD: MetricsBreakdown?
            var seriesModel: MetricsSeries?
            var seriesTot: MetricsSeries?
            var outliers: MetricsOutliers?

            func fetch(_ work: @escaping () -> Void) {
                group.enter()
                DispatchQueue.global(qos: .userInitiated).async {
                    work()
                    group.leave()
                }
            }

            fetch {
                let res = runner.runJSON(["metrics", "summary"] + finalScopedArgs, as: MetricsSummary.self)
                lock.lock(); summary = res; lock.unlock()
            }
            fetch {
                let res = runner.runJSON(["metrics", "breakdown", "--by", "workspace"] + finalUnscopedArgs, as: MetricsBreakdown.self)
                lock.lock(); allWs = res; lock.unlock()
            }
            fetch {
                let res = runner.runJSON(["metrics", "breakdown", "--by", "workspace"] + finalScopedArgs, as: MetricsBreakdown.self)
                lock.lock(); wsBD = res; lock.unlock()
            }
            fetch {
                let res = runner.runJSON(["metrics", "breakdown", "--by", "model"] + finalScopedArgs, as: MetricsBreakdown.self)
                lock.lock(); modelBD = res; lock.unlock()
            }
            fetch {
                let res = runner.runJSON(["metrics", "breakdown", "--by", "call-kind", "--call-kind", "all"] + finalScopedArgs, as: MetricsBreakdown.self)
                lock.lock(); overheadBD = res; lock.unlock()
            }
            fetch {
                let res = runner.runJSON(["metrics", "series", "--bucket", bucketArg, "--by", "model"] + finalScopedArgs, as: MetricsSeries.self)
                lock.lock(); seriesModel = res; lock.unlock()
            }
            fetch {
                let res = runner.runJSON(["metrics", "series", "--bucket", bucketArg, "--by", "none"] + finalScopedArgs, as: MetricsSeries.self)
                lock.lock(); seriesTot = res; lock.unlock()
            }
            fetch {
                let res = runner.runJSON(["metrics", "outliers", "--limit", "50"] + finalScopedArgs, as: MetricsOutliers.self)
                lock.lock(); outliers = res; lock.unlock()
            }

            group.wait()

            Task { @MainActor in
                guard let self, self.generation == gen else { return }
                self.isLoading = false
                guard let summary else {
                    self.errorMessage = "Metrics unavailable. Ensure the Hush backend service is running."
                    return
                }
                self.summary = summary
                self.workspaceChoices = allWs?.rows ?? []
                self.workspaceRows = wsBD?.rows ?? []
                self.modelRows = modelBD?.rows ?? []
                self.overheadRows = overheadBD?.rows ?? []
                self.seriesByModel = seriesModel
                self.seriesTotals = seriesTot
                self.outliers = outliers?.items ?? []
                self.lastUpdated = Date()
            }
        }
    }
}

struct MetricsDashboardView: View {
    @ObservedObject var model: MetricsDashboardModel
    let onOpenThread: (String) -> Void

    var body: some View {
        VStack(spacing: 0) {
            topBar
            Divider()
            if let error = model.errorMessage, model.summary == nil {
                VStack(spacing: 12) {
                    Image(systemName: "chart.bar.xaxis")
                        .font(.system(size: 32))
                        .foregroundColor(.secondary)
                    Text(error)
                        .foregroundColor(.secondary)
                    Button("Retry") { model.refresh() }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 16) {
                        if let error = model.errorMessage {
                            Text(error)
                                .font(.caption)
                                .foregroundColor(.orange)
                        }
                        if let summary = model.summary {
                            kpiStrip(summary)
                        }
                        chartSection
                        breakdownSection
                        outliersSection
                    }
                    .padding(16)
                }
            }
        }
        .frame(minWidth: 920, minHeight: 640)
        .onAppear {
            if model.summary == nil && !model.isLoading {
                model.refresh()
            }
        }
    }

    private var topBar: some View {
        HStack(spacing: 12) {
            Picker("Window", selection: $model.window) {
                ForEach(MetricsTimeWindow.allCases) { w in
                    Text(w.title).tag(w)
                }
            }
            .pickerStyle(.segmented)
            .labelsHidden()
            .frame(width: 210)
            .onChange(of: model.window) { _ in model.refresh() }

            Picker("Workspace", selection: Binding(
                get: { model.selectedWorkspaceId ?? "" },
                set: { model.selectedWorkspaceId = $0.isEmpty ? nil : $0; model.refresh() }
            )) {
                Text("All workspaces").tag("")
                ForEach(model.workspaceChoices) { ws in
                    if let wsId = ws.workspaceId, !wsId.isEmpty {
                        Text(ws.displayName).tag(wsId)
                    }
                }
            }
            .labelsHidden()
            .frame(maxWidth: 220)

            Picker("Turns", selection: $model.turnScope) {
                ForEach(MetricsTurnFilter.allCases) { scope in
                    Text(scope.title).tag(scope)
                }
            }
            .pickerStyle(.segmented)
            .labelsHidden()
            .frame(width: 210)
            .onChange(of: model.turnScope) { _ in model.refresh() }

            Spacer()

            if let updated = model.lastUpdated {
                Text("Updated \(updated, style: .time)")
                    .font(.caption)
                    .foregroundColor(.secondary)
            }

            Button {
                model.refresh()
            } label: {
                if model.isLoading {
                    ProgressView().controlSize(.small)
                } else {
                    Image(systemName: "arrow.clockwise")
                }
            }
            .disabled(model.isLoading)
            .help("Refresh metrics")
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 10)
        .background(Color(nsColor: .windowBackgroundColor))
    }

    private func kpiStrip(_ s: MetricsSummary) -> some View {
        let billingNote: String = {
            if s.billedCostUsd > 0 && s.estimatedCostUsd > 0 {
                return "\(MetricsFormat.usd(s.billedCostUsd)) billed · \(MetricsFormat.usd(s.estimatedCostUsd)) est."
            }
            if s.billedCostUsd > 0 { return "Provider-billed" }
            if s.estimatedCostUsd > 0 { return "Catalog-estimated" }
            return "No reported spend"
        }()

        return LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: 10), count: 3), spacing: 10) {
            kpiCard(
                title: "Total Spend",
                value: MetricsFormat.usd(s.costUsd),
                detail: "\(billingNote) · Cache R \(MetricsFormat.usd(s.costCacheReadUsd)) / W \(MetricsFormat.usd(s.costCacheWriteUsd))"
            )
            kpiCard(
                title: "Tokens",
                value: MetricsFormat.tokens(s.tokens.total),
                detail: "In \(MetricsFormat.tokens(s.tokens.input)) · Out \(MetricsFormat.tokens(s.tokens.output)) · CR \(MetricsFormat.tokens(s.tokens.cacheRead))"
            )
            kpiCard(
                title: "Cache Hit %",
                value: MetricsFormat.pct(s.cacheHitRate),
                detail: "Turn 1: \(MetricsFormat.pct(s.firstTurnCacheHitRate)) · Follow-up: \(MetricsFormat.pct(s.followupCacheHitRate))"
            )
            kpiCard(
                title: "Throughput",
                value: "\(MetricsFormat.tokPerSec(s.outputTokPerSecP50)) tok/s",
                detail: "p50 decode · p95 \(MetricsFormat.tokPerSec(s.outputTokPerSecP95)) tok/s"
            )
            kpiCard(
                title: "Runs & Reliability",
                value: "\(s.runs) runs",
                detail: "OK \(MetricsFormat.pct(s.executionSuccessRate)) · \(s.calls) calls · \(s.rateLimitRetries) 429s"
            )
            kpiCard(
                title: "Routing & Outcomes",
                value: "Switch \(MetricsFormat.pct(s.switchedRate))",
                detail: "Esc \(MetricsFormat.pct(s.escalatedRate)) · Abort \(MetricsFormat.pct(s.abortedRate)) · Rewind \(MetricsFormat.pct(s.rewoundRate))"
            )
        }
    }

    private func kpiCard(title: String, value: String, detail: String) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title)
                .font(.caption)
                .foregroundColor(.secondary)
            Text(value)
                .font(.system(size: 20, weight: .semibold, design: .rounded))
                .lineLimit(1)
            Text(detail)
                .font(.caption2)
                .foregroundColor(.secondary)
                .lineLimit(1)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(10)
        .background(Color(nsColor: .controlBackgroundColor))
        .cornerRadius(8)
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
    }

    private var chartSection: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text(model.window == .h24 ? "Hourly Trend" : "Daily Trend")
                    .font(.headline)
                Spacer()
                Picker("Chart", selection: $model.chartMode) {
                    ForEach(MetricsChartMode.allCases) { mode in
                        Text(mode.rawValue).tag(mode)
                    }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .frame(width: 340)
            }

            Group {
                switch model.chartMode {
                case .spend:
                    spendChart
                case .tokens:
                    tokensChart
                case .cacheHit:
                    cacheHitChart
                case .outcomes:
                    outcomesChart
                }
            }
            .frame(height: 200)
        }
        .padding(12)
        .background(Color(nsColor: .controlBackgroundColor))
        .cornerRadius(8)
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
    }

    @ViewBuilder
    private var spendChart: some View {
        let points = model.seriesByModel?.points ?? []
        if points.isEmpty {
            emptyChartPlaceholder
        } else {
            Chart(points) { point in
                BarMark(
                    x: .value("Bucket", point.date, unit: model.window == .h24 ? .hour : .day),
                    y: .value("Cost (USD)", point.costUsd)
                )
                .foregroundStyle(by: .value("Model", point.displayGroup))
            }
            .chartYAxis {
                AxisMarks(position: .leading) { val in
                    AxisGridLine()
                    AxisValueLabel {
                        if let v = val.as(Double.self) {
                            Text(MetricsFormat.usd(v)).font(.caption2)
                        }
                    }
                }
            }
        }
    }

    @ViewBuilder
    private var tokensChart: some View {
        let points = model.seriesByModel?.points ?? []
        if points.isEmpty {
            emptyChartPlaceholder
        } else {
            Chart(points) { point in
                BarMark(
                    x: .value("Bucket", point.date, unit: model.window == .h24 ? .hour : .day),
                    y: .value("Tokens", Double(point.tokens.total))
                )
                .foregroundStyle(by: .value("Model", point.displayGroup))
            }
            .chartYAxis {
                AxisMarks(position: .leading) { val in
                    AxisGridLine()
                    AxisValueLabel {
                        if let v = val.as(Double.self), v >= 0 {
                            Text(MetricsFormat.tokens(UInt64(v))).font(.caption2)
                        }
                    }
                }
            }
        }
    }

    @ViewBuilder
    private var cacheHitChart: some View {
        let points = (model.seriesTotals?.points ?? []).filter { $0.cacheHitRate != nil }
        if points.isEmpty {
            emptyChartPlaceholder
        } else {
            Chart(points) { point in
                let pct = (point.cacheHitRate ?? 0) * 100.0
                LineMark(
                    x: .value("Bucket", point.date),
                    y: .value("Cache Hit %", pct)
                )
                .foregroundStyle(.blue)
                PointMark(
                    x: .value("Bucket", point.date),
                    y: .value("Cache Hit %", pct)
                )
                .foregroundStyle(.blue)
            }
            .chartYScale(domain: 0...100)
            .chartYAxis {
                AxisMarks(position: .leading) { val in
                    AxisGridLine()
                    AxisValueLabel {
                        if let v = val.as(Double.self) {
                            Text("\(Int(v))%").font(.caption2)
                        }
                    }
                }
            }
        }
    }

    @ViewBuilder
    private var outcomesChart: some View {
        let points = (model.seriesTotals?.points ?? []).filter { $0.runs > 0 }
        if points.isEmpty {
            emptyChartPlaceholder
        } else {
            Chart {
                ForEach(points) { point in
                    LineMark(
                        x: .value("Bucket", point.date),
                        y: .value("Rate %", (point.escalatedRate ?? 0) * 100.0)
                    )
                    .foregroundStyle(by: .value("Series", "Escalated %"))
                    PointMark(
                        x: .value("Bucket", point.date),
                        y: .value("Rate %", (point.escalatedRate ?? 0) * 100.0)
                    )
                    .foregroundStyle(by: .value("Series", "Escalated %"))

                    LineMark(
                        x: .value("Bucket", point.date),
                        y: .value("Rate %", (point.abortedRate ?? 0) * 100.0)
                    )
                    .foregroundStyle(by: .value("Series", "Aborted %"))
                    PointMark(
                        x: .value("Bucket", point.date),
                        y: .value("Rate %", (point.abortedRate ?? 0) * 100.0)
                    )
                    .foregroundStyle(by: .value("Series", "Aborted %"))

                    LineMark(
                        x: .value("Bucket", point.date),
                        y: .value("Rate %", (point.switchedRate ?? 0) * 100.0)
                    )
                    .foregroundStyle(by: .value("Series", "Switched %"))
                }
            }
            .chartYScale(domain: 0...100)
            .chartYAxis {
                AxisMarks(position: .leading) { val in
                    AxisGridLine()
                    AxisValueLabel {
                        if let v = val.as(Double.self) {
                            Text("\(Int(v))%").font(.caption2)
                        }
                    }
                }
            }
        }
    }

    private var emptyChartPlaceholder: some View {
        Text("No data points in the selected window.")
            .font(.caption)
            .foregroundColor(.secondary)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private var activeBreakdownRows: [MetricsBreakdownRow] {
        switch model.breakdownTab {
        case .workspace: return model.sortedRows(model.workspaceRows)
        case .model: return model.sortedRows(model.modelRows)
        case .overhead: return model.sortedRows(model.overheadRows)
        }
    }

    private var breakdownSection: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("Breakdown")
                    .font(.headline)
                if model.breakdownTab == .workspace {
                    Text("Click a workspace to filter")
                        .font(.caption)
                        .foregroundColor(.secondary)
                }
                Spacer()
                Picker("Breakdown", selection: $model.breakdownTab) {
                    ForEach(MetricsBreakdownTab.allCases) { tab in
                        Text(tab.rawValue).tag(tab)
                    }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .frame(width: 360)
            }

            let rows = activeBreakdownRows
            if rows.isEmpty {
                Text("No breakdown rows for the current filters.")
                    .font(.caption)
                    .foregroundColor(.secondary)
                    .padding(.vertical, 12)
            } else {
                VStack(spacing: 0) {
                    breakdownHeader
                    Divider()
                    ForEach(rows) { row in
                        breakdownRowView(row)
                        Divider().opacity(0.4)
                    }
                }
            }
        }
        .padding(12)
        .background(Color(nsColor: .controlBackgroundColor))
        .cornerRadius(8)
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
    }

    private func sortHeader(_ title: String, field: BreakdownSortField, width: CGFloat? = nil, align: Alignment = .trailing) -> some View {
        Button {
            model.toggleSort(field)
        } label: {
            HStack(spacing: 2) {
                if align == .trailing { Spacer(minLength: 0) }
                Text(title)
                    .font(.caption.weight(.semibold))
                    .foregroundColor(model.sortField == field ? .primary : .secondary)
                if model.sortField == field {
                    Text(model.sortAscending ? "▲" : "▼")
                        .font(.system(size: 8))
                        .foregroundColor(.secondary)
                }
                if align == .leading { Spacer(minLength: 0) }
            }
            .frame(width: width, alignment: align)
        }
        .buttonStyle(.plain)
    }

    private var breakdownHeader: some View {
        HStack(spacing: 8) {
            sortHeader(model.breakdownTab == .workspace ? "Workspace" : (model.breakdownTab == .model ? "Model" : "Call Kind"),
                       field: .name, align: .leading)
                .frame(minWidth: 160, maxWidth: .infinity, alignment: .leading)
            sortHeader("Runs", field: .runs, width: 46)
            sortHeader("Calls", field: .calls, width: 46)
            sortHeader("Share", field: .share, width: 52)
            sortHeader("Tokens", field: .tokens, width: 64)
            sortHeader("Cache %", field: .cacheHit, width: 62)
            sortHeader("tok/s", field: .tokPerSec, width: 54)
            sortHeader("429s", field: .retries, width: 42)
            sortHeader("Switch %", field: .switchRate, width: 64)
            sortHeader("Cache $", field: .cacheCost, width: 96)
            sortHeader("Cost", field: .cost, width: 108)
        }
        .padding(.vertical, 6)
        .padding(.horizontal, 6)
    }

    private func breakdownRowView(_ row: MetricsBreakdownRow) -> some View {
        let isSelectedWorkspace = model.breakdownTab == .workspace && row.workspaceId != nil && row.workspaceId == model.selectedWorkspaceId
        let billing = MetricsFormat.billingTag(billed: row.billedCostUsd, estimated: row.estimatedCostUsd, ratio: row.costIsBilledRatio)
        let cacheSpend = "R \(MetricsFormat.usd(row.costCacheReadUsd)) / W \(MetricsFormat.usd(row.costCacheWriteUsd))"

        let content = HStack(spacing: 8) {
            HStack(spacing: 4) {
                if isSelectedWorkspace {
                    Image(systemName: "line.3.horizontal.decrease.circle.fill")
                        .font(.caption)
                        .foregroundColor(.accentColor)
                }
                Text(row.displayName)
                    .font(.system(.callout, design: .monospaced))
                    .lineLimit(1)
                    .truncationMode(.middle)
            }
            .frame(minWidth: 160, maxWidth: .infinity, alignment: .leading)

            Text("\(row.runs)").frame(width: 46, alignment: .trailing)
            Text("\(row.calls)").frame(width: 46, alignment: .trailing)
            Text(String(format: "%.1f%%", row.share * 100.0)).frame(width: 52, alignment: .trailing)
            Text(MetricsFormat.tokens(row.tokens.total)).frame(width: 64, alignment: .trailing)
            Text(MetricsFormat.pct(row.cacheHitRate)).frame(width: 62, alignment: .trailing)
            Text(MetricsFormat.tokPerSec(row.outputTokPerSecP50)).frame(width: 54, alignment: .trailing)
            Text("\(row.rateLimitRetries)")
                .foregroundColor(row.rateLimitRetries > 0 ? .orange : .primary)
                .frame(width: 42, alignment: .trailing)
            Text(MetricsFormat.pct(row.switchedRate)).frame(width: 64, alignment: .trailing)
            Text(cacheSpend)
                .font(.caption2)
                .foregroundColor(.secondary)
                .lineLimit(1)
                .frame(width: 96, alignment: .trailing)
            VStack(alignment: .trailing, spacing: 1) {
                Text(MetricsFormat.usd(row.costUsd))
                Text(billing)
                    .font(.caption2)
                    .foregroundColor(.secondary)
            }
            .frame(width: 108, alignment: .trailing)
        }
        .font(.callout.monospacedDigit())
        .padding(.vertical, 5)
        .padding(.horizontal, 6)
        .background(isSelectedWorkspace ? Color.accentColor.opacity(0.12) : Color.clear)
        .cornerRadius(4)

        return Group {
            if model.breakdownTab == .workspace, let wsId = row.workspaceId, !wsId.isEmpty {
                Button {
                    model.selectWorkspace(wsId)
                } label: {
                    content
                }
                .buttonStyle(.plain)
            } else {
                content
            }
        }
    }

    private var outliersSection: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("Outliers")
                    .font(.headline)
                Text("Failed, rate-limited, aborted, rewound, or model-switched runs · click to open thread")
                    .font(.caption)
                    .foregroundColor(.secondary)
                Spacer()
                Text("\(model.outliers.count)")
                    .font(.caption)
                    .foregroundColor(.secondary)
            }

            if model.outliers.isEmpty {
                Text("No outlier runs in the selected window.")
                    .font(.caption)
                    .foregroundColor(.secondary)
                    .padding(.vertical, 8)
            } else {
                VStack(spacing: 4) {
                    ForEach(model.outliers) { item in
                        Button {
                            onOpenThread(item.threadId)
                        } label: {
                            outlierRow(item)
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
        }
        .padding(12)
        .background(Color(nsColor: .controlBackgroundColor))
        .cornerRadius(8)
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.08), lineWidth: 1))
    }

    private func outlierRow(_ item: MetricsOutlier) -> some View {
        let title = item.threadTitle.isEmpty ? "Thread #\(item.threadId)" : "#\(item.threadId) \(item.threadTitle)"
        let billing = item.costIsBilled ? "billed" : "est."
        return HStack(spacing: 10) {
            VStack(alignment: .leading, spacing: 2) {
                HStack(spacing: 6) {
                    Text(title)
                        .font(.callout.weight(.medium))
                        .lineLimit(1)
                    Text(item.workspaceName)
                        .font(.caption)
                        .foregroundColor(.secondary)
                        .lineLimit(1)
                    Text("T\(item.turnIndex)\(item.runSource == "user" ? "" : " · \(item.runSource)")")
                        .font(.caption2)
                        .foregroundColor(.secondary)
                }
                Text(MetricsFormat.transitionLabel(for: item))
                    .font(.caption.monospaced())
                    .foregroundColor(.secondary)
                    .lineLimit(1)
            }
            Spacer()
            HStack(spacing: 4) {
                ForEach(item.reasons, id: \.self) { reason in
                    Text(reason)
                        .font(.caption2.weight(.medium))
                        .padding(.horizontal, 6)
                        .padding(.vertical, 2)
                        .background(reasonColor(reason).opacity(0.16))
                        .foregroundColor(reasonColor(reason))
                        .cornerRadius(4)
                }
            }
            VStack(alignment: .trailing, spacing: 2) {
                Text("\(MetricsFormat.usd(item.costUsd)) (\(billing))")
                    .font(.caption.monospacedDigit())
                Text("Cache \(MetricsFormat.pct(item.cacheHitRate)) · \(MetricsFormat.shortTimestamp(item.startedAt))")
                    .font(.caption2.monospacedDigit())
                    .foregroundColor(.secondary)
            }
            .frame(minWidth: 145, alignment: .trailing)
        }
        .padding(.vertical, 6)
        .padding(.horizontal, 8)
        .background(Color(nsColor: .windowBackgroundColor).opacity(0.6))
        .cornerRadius(6)
    }

    private func reasonColor(_ reason: String) -> Color {
        switch reason {
        case "turn_limit", "model_error", "faulted", "failed", "no_model", "interrupted", "restart_limit":
            return .red
        case "rate_limited":
            return .orange
        case "aborted", "rewound":
            return .yellow
        case "escalated", "switched":
            return .blue
        default:
            return .secondary
        }
    }
}

@MainActor
final class MetricsWindowController: NSObject, NSWindowDelegate {
    private var window: NSWindow?
    private let model: MetricsDashboardModel
    private let onOpenThread: (String) -> Void

    init(cliURL: URL, onOpenThread: @escaping (String) -> Void) {
        self.model = MetricsDashboardModel(runner: MetricsCLIRunner(cliURL: cliURL))
        self.onOpenThread = onOpenThread
        super.init()
    }

    func show(workspaceId: String? = nil) {
        if let workspaceId {
            model.selectedWorkspaceId = workspaceId
        }
        if let existing = window {
            existing.makeKeyAndOrderFront(nil)
            NSApp.activate(ignoringOtherApps: true)
            model.refresh()
            return
        }
        let view = MetricsDashboardView(model: model, onOpenThread: onOpenThread)
        let hosting = NSHostingController(rootView: view)
        let win = NSWindow(contentViewController: hosting)
        win.title = "Hush Metrics"
        win.setContentSize(NSSize(width: 1040, height: 740))
        win.styleMask = [.titled, .closable, .miniaturizable, .resizable]
        win.isReleasedWhenClosed = false
        win.delegate = self
        win.center()
        self.window = win
        win.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        model.refresh()
    }

    func windowWillClose(_ notification: Notification) {
        model.cancelPending()
    }
}
