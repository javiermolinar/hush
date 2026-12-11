import Foundation

struct MetricsTokens: Decodable, Hashable {
    let input: UInt64
    let output: UInt64
    let cacheRead: UInt64
    let cacheWrite: UInt64
    let cacheWrite1h: UInt64
    let reasoning: UInt64
    let total: UInt64
}

struct MetricsSummary: Decodable, Hashable {
    let runs: Int
    let calls: Int
    let settledRuns: Int
    let doneRuns: Int
    let executionSuccessRate: Double?
    let tokens: MetricsTokens
    let costInputUsd: Double
    let costOutputUsd: Double
    let costCacheReadUsd: Double
    let costCacheWriteUsd: Double
    let costUsd: Double
    let billedCostUsd: Double
    let estimatedCostUsd: Double
    let cacheHitRate: Double?
    let firstTurnCacheHitRate: Double?
    let followupCacheHitRate: Double?
    let outputTokPerSecP50: Double?
    let outputTokPerSecP95: Double?
    let rateLimitRetries: Int
    let switchedRuns: Int
    let escalatedRuns: Int
    let abortedRuns: Int
    let rewoundRuns: Int
    let switchedRate: Double?
    let escalatedRate: Double?
    let abortedRate: Double?
    let rewoundRate: Double?
}

struct MetricsBreakdownRow: Decodable, Identifiable, Hashable {
    let key: String
    let label: String
    let workspaceId: String?
    let provider: String?
    let modelId: String?
    let runs: Int
    let calls: Int
    let share: Double
    let tokens: MetricsTokens
    let cacheHitRate: Double?
    let costInputUsd: Double
    let costOutputUsd: Double
    let costCacheReadUsd: Double
    let costCacheWriteUsd: Double
    let costUsd: Double
    let billedCostUsd: Double
    let estimatedCostUsd: Double
    let costIsBilledRatio: Double?
    let avgTokens: Double?
    let p95Tokens: Double?
    let avgCostUsd: Double?
    let p95CostUsd: Double?
    let ttftMsP50: Double?
    let ttftMsP95: Double?
    let durationMsP50: Double?
    let durationMsP95: Double?
    let outputTokPerSecP50: Double?
    let outputTokPerSecP95: Double?
    let rateLimitRetries: Int
    let toolCalls: Int
    let toolErrors: Int
    let toolErrorRate: Double?
    let switchedRuns: Int
    let escalatedRuns: Int
    let abortedRuns: Int
    let rewoundRuns: Int
    let switchedRate: Double?
    let escalatedRate: Double?
    let abortedRate: Double?
    let rewoundRate: Double?

    var id: String { key }
    var displayName: String { label.isEmpty ? key : label }
    var cacheCostUsd: Double { costCacheReadUsd + costCacheWriteUsd }
}

struct MetricsBreakdown: Decodable, Hashable {
    let by: String
    let rows: [MetricsBreakdownRow]
}

struct MetricsSeriesPoint: Decodable, Identifiable, Hashable {
    let bucketStartMs: Int64
    let groupKey: String?
    let groupLabel: String?
    let runs: Int
    let calls: Int
    let tokens: MetricsTokens
    let cacheHitRate: Double?
    let costInputUsd: Double
    let costOutputUsd: Double
    let costCacheReadUsd: Double
    let costCacheWriteUsd: Double
    let costUsd: Double
    let billedCostUsd: Double
    let estimatedCostUsd: Double
    let rateLimitRetries: Int
    let switchedRuns: Int
    let escalatedRuns: Int
    let abortedRuns: Int
    let rewoundRuns: Int

    var id: String { "\(bucketStartMs):\(groupKey ?? "")" }
    var date: Date { Date(timeIntervalSince1970: TimeInterval(bucketStartMs) / 1000.0) }
    var displayGroup: String {
        if let g = groupLabel, !g.isEmpty { return g }
        if let k = groupKey, !k.isEmpty { return k }
        return "All"
    }
    var switchedRate: Double? { runs > 0 ? Double(switchedRuns) / Double(runs) : nil }
    var escalatedRate: Double? { runs > 0 ? Double(escalatedRuns) / Double(runs) : nil }
    var abortedRate: Double? { runs > 0 ? Double(abortedRuns) / Double(runs) : nil }
}

struct MetricsSeries: Decodable, Hashable {
    let bucket: String
    let groupBy: String
    let points: [MetricsSeriesPoint]
}

struct MetricsOutlier: Decodable, Identifiable, Hashable {
    let runId: String
    let threadId: String
    let subagentThreadId: String?
    let threadTitle: String
    let workspaceId: String?
    let workspaceName: String
    let runSource: String
    let turnIndex: Int
    let startedAt: Int64
    let durationMs: Double?
    let provider: String
    let modelId: String
    let model: String
    let thinkingLevel: String
    let nextProvider: String?
    let nextModelId: String?
    let nextModel: String?
    let nextThinkingLevel: String?
    let tokens: MetricsTokens
    let cacheHitRate: Double?
    let costUsd: Double
    let costIsBilled: Bool
    let rateLimitRetries: Int
    let toolErrors: Int
    let aborted: Bool
    let rewound: Bool
    let switchedNextTurn: Bool
    let escalated: Bool
    let reason: String
    let reasons: [String]

    var id: String { runId }
    var date: Date { Date(timeIntervalSince1970: TimeInterval(startedAt) / 1000.0) }
}

struct MetricsOutliers: Decodable, Hashable {
    let items: [MetricsOutlier]
}

enum MetricsFormat {
    static func usd(_ value: Double) -> String {
        if value == 0 { return "$0.00" }
        if value < 0.01 { return String(format: "$%.4f", value) }
        return String(format: "$%.2f", value)
    }

    static func tokens(_ n: UInt64) -> String {
        switch n {
        case 1_000_000_000...: return String(format: "%.1fB", Double(n) / 1e9)
        case 1_000_000...: return String(format: "%.1fM", Double(n) / 1e6)
        case 1_000...: return String(format: "%.1fk", Double(n) / 1e3)
        default: return "\(n)"
        }
    }

    static func pct(_ rate: Double?) -> String {
        guard let rate else { return "—" }
        return String(format: "%.1f%%", rate * 100.0)
    }

    static func tokPerSec(_ value: Double?) -> String {
        guard let value else { return "—" }
        return String(format: "%.1f", value)
    }

    static func costCue(costUsd: Double, billed: Double, estimated: Double) -> String {
        if billed > 0 && estimated > 0 {
            return "\(usd(costUsd)) (\(usd(billed)) billed, \(usd(estimated)) est.)"
        }
        if billed > 0 { return "\(usd(costUsd)) (billed)" }
        if estimated > 0 { return "\(usd(costUsd)) (est.)" }
        return usd(costUsd)
    }

    static func shortCostCue(costUsd: Double, billed: Double, estimated: Double) -> String {
        if billed > 0 && estimated > 0 { return "\(usd(costUsd)) mixed" }
        if billed > 0 { return "\(usd(costUsd)) billed" }
        if estimated > 0 { return "\(usd(costUsd)) est." }
        return usd(costUsd)
    }

    static func billingTag(billed: Double, estimated: Double, ratio: Double?) -> String {
        if billed > 0 && estimated > 0 {
            if let ratio { return String(format: "%.0f%% billed", ratio * 100.0) }
            return "mixed"
        }
        if billed > 0 { return "billed" }
        if estimated > 0 { return "est." }
        if let ratio {
            if ratio >= 0.999 { return "billed" }
            if ratio <= 0.001 { return "est." }
            return String(format: "%.0f%% billed", ratio * 100.0)
        }
        return "—"
    }

    static func transitionLabel(for item: MetricsOutlier) -> String {
        if item.switchedNextTurn, let nextModel = item.nextModel, !nextModel.isEmpty {
            if nextModel == item.model, let nextLevel = item.nextThinkingLevel, !nextLevel.isEmpty, nextLevel != item.thinkingLevel {
                return "\(item.model) (\(item.thinkingLevel) → \(nextLevel))"
            }
            return "\(item.model) → \(nextModel)"
        }
        return item.model
    }

    static func shortTimestamp(_ ms: Int64) -> String {
        let f = DateFormatter()
        f.dateFormat = "MMM d, HH:mm"
        return f.string(from: Date(timeIntervalSince1970: TimeInterval(ms) / 1000.0))
    }
}

final class MetricsCLIRunner: @unchecked Sendable {
    let cliURL: URL

    init(cliURL: URL) {
        self.cliURL = cliURL
    }

    func runJSON<T: Decodable>(_ args: [String], as type: T.Type) -> T? {
        let process = Process()
        process.executableURL = cliURL
        process.arguments = args
        let out = Pipe()
        process.standardOutput = out
        process.standardError = FileHandle.nullDevice
        do { try process.run() } catch { return nil }
        let data = out.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        guard process.terminationStatus == 0 else { return nil }
        return try? JSONDecoder().decode(T.self, from: data)
    }
}
