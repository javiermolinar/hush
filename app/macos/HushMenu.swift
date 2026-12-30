// Hush menu bar app: shows the user service's state, 7-day metrics summary,
// and threads that need attention, opens threads in a terminal, and opens an
// on-demand SwiftUI metrics window. It reads state through the bundled CLI
// (`hush service status --json`, `hush thread list --json`,
// `hush metrics ... --json`) when the menu or metrics window opens and sends
// nothing while closed.
import AppKit
import ServiceManagement

struct Attention: Decodable {
    let title: String
    let status: String
    let threadId: String?
}

struct Sessions: Decodable {
    let open: Int
    let running: Int
}

struct ServiceStatus: Decodable {
    let state: String
    let sessions: Sessions?
    let attention: [Attention]
    let moreAttention: Int
    let startedAtMs: Int64?
    let log: String?
}

struct ThreadRow: Decodable {
    let id: String
    let title: String
    let status: String
}

struct ThreadPage: Decodable {
    let threads: [ThreadRow]
}

struct UpgradeStatus: Decodable {
    let currentVersion: String
    let latestVersion: String?
    let updateAvailable: Bool
    let releaseUrl: String?
    let installMode: String
    let target: String?
    let canUpgrade: Bool
    let reason: String?
    let stale: Bool
}

struct DeferredUpgradeResult: Decodable {
    let ok: Bool
    let version: String?
    let message: String?
}

final class HushMenu: NSObject, NSApplicationDelegate, NSMenuDelegate {
    private let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    private let menu = NSMenu()
    private var status: ServiceStatus?
    private var active: [ThreadRow] = []
    private var metricsSummary7d: MetricsSummary?
    private var topWorkspaces7d: [MetricsBreakdownRow] = []
    private var metricsWindow: MetricsWindowController?
    private var setupWindow: SetupWizardController?
    private var upgradeStatus: UpgradeStatus?
    private var upgradeStatusGen = 0
    private var checkingUpdate = false
    private var updatingToVersion: String?
    private var loading = false

    private var cli: URL { Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS/hush") }

    func applicationDidFinishLaunching(_ notification: Notification) {
        if let image = Bundle.main.image(forResource: "MenuTemplate") {
            image.isTemplate = true
            image.size = NSSize(width: 18, height: 18)
            item.button?.image = image
        } else {
            item.button?.title = "Hush"
        }
        item.button?.toolTip = "Hush"
        menu.delegate = self
        menu.autoenablesItems = false
        item.menu = menu
        rebuild()
        offerSetupOnce()
        reportDeferredUpgradeResult()
    }

    func menuWillOpen(_ menu: NSMenu) { refresh() }

    // Runs the bundled CLI off the main thread and returns its stdout.
    private func run(_ args: [String]) -> Data? {
        let (status, out, _) = runCapture(args)
        return status == 0 ? out : nil
    }

    private func runCapture(_ args: [String]) -> (Int32, Data, String) {
        let process = Process()
        process.executableURL = cli
        process.arguments = args
        let out = Pipe()
        let err = Pipe()
        process.standardOutput = out
        process.standardError = err
        do { try process.run() } catch { return (-1, Data(), error.localizedDescription) }
        var outData = Data()
        var errData = Data()
        let group = DispatchGroup()
        group.enter()
        DispatchQueue.global(qos: .userInitiated).async {
            outData = out.fileHandleForReading.readDataToEndOfFile()
            group.leave()
        }
        group.enter()
        DispatchQueue.global(qos: .userInitiated).async {
            errData = err.fileHandleForReading.readDataToEndOfFile()
            group.leave()
        }
        group.wait()
        process.waitUntilExit()
        let errText = String(data: errData, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return (process.terminationStatus, outData, errText)
    }

    private func refresh() {
        guard !loading else { return }
        loading = true
        let startUpgradeGen = upgradeStatusGen
        let cliURL = self.cli
        let hasSocketEnv = ProcessInfo.processInfo.environment["HUSH_SOCKET"]?.isEmpty == false
        DispatchQueue.global(qos: .userInitiated).async {
            let status = self.run(["service", "status", "--json"]).flatMap { try? JSONDecoder().decode(ServiceStatus.self, from: $0) }
            let canQueryBackend = status?.state == "running" || hasSocketEnv
            let group = DispatchGroup()
            let lock = NSLock()
            var active: [ThreadRow] = []
            var summary7d: MetricsSummary?
            var workspaces7d: [MetricsBreakdownRow] = []
            var upgrade: UpgradeStatus?

            group.enter()
            DispatchQueue.global(qos: .userInitiated).async {
                if let data = self.run(["upgrade", "status", "--json"]),
                   let decoded = try? JSONDecoder().decode(UpgradeStatus.self, from: data) {
                    lock.lock(); upgrade = decoded; lock.unlock()
                }
                group.leave()
            }

            if status?.state == "running", (status?.sessions?.running ?? 0) > 0 {
                group.enter()
                DispatchQueue.global(qos: .userInitiated).async {
                    if let data = self.run(["thread", "list", "--limit", "50", "--json"]),
                       let page = try? JSONDecoder().decode(ThreadPage.self, from: data) {
                        let rows = page.threads.filter { $0.status == "running" }
                        lock.lock(); active = rows; lock.unlock()
                    }
                    group.leave()
                }
            }
            if canQueryBackend {
                let runner = MetricsCLIRunner(cliURL: cliURL)
                group.enter()
                DispatchQueue.global(qos: .userInitiated).async {
                    let res = runner.runJSON(["metrics", "summary", "--since", "7d", "--json"], as: MetricsSummary.self)
                    lock.lock(); summary7d = res; lock.unlock()
                    group.leave()
                }
                group.enter()
                DispatchQueue.global(qos: .userInitiated).async {
                    let res = runner.runJSON(["metrics", "breakdown", "--by", "workspace", "--since", "7d", "--json"], as: MetricsBreakdown.self)
                    lock.lock(); workspaces7d = res?.rows ?? []; lock.unlock()
                    group.leave()
                }
            }
            group.wait()

            DispatchQueue.main.async {
                self.status = status
                self.active = active
                self.metricsSummary7d = summary7d
                self.topWorkspaces7d = workspaces7d
                if let upgrade, self.upgradeStatusGen == startUpgradeGen {
                    self.upgradeStatus = upgrade
                }
                self.loading = false
                self.rebuild()
                self.refreshUpdateCacheIfStale()
            }
        }
    }

    private func header(_ title: String, _ detail: String, color: NSColor) -> NSMenuItem {
        let text = NSMutableAttributedString(string: title + "\n", attributes: [.font: NSFont.boldSystemFont(ofSize: 13)])
        text.append(NSAttributedString(string: "● ", attributes: [.foregroundColor: color, .font: NSFont.systemFont(ofSize: 12)]))
        text.append(NSAttributedString(string: detail, attributes: [.foregroundColor: NSColor.secondaryLabelColor, .font: NSFont.systemFont(ofSize: 12)]))
        let row = NSMenuItem()
        row.attributedTitle = text
        row.isEnabled = false
        return row
    }

    private func section(_ title: String) -> NSMenuItem {
        let row = NSMenuItem()
        row.attributedTitle = NSAttributedString(string: title, attributes: [.font: NSFont.systemFont(ofSize: 11, weight: .semibold), .foregroundColor: NSColor.secondaryLabelColor])
        row.isEnabled = false
        return row
    }

    private func action(_ title: String, _ selector: Selector, key: String = "", represented: Any? = nil) -> NSMenuItem {
        let row = NSMenuItem(title: title, action: selector, keyEquivalent: key)
        row.target = self
        row.representedObject = represented
        return row
    }

    private func detailRow(_ text: String) -> NSMenuItem {
        let row = NSMenuItem()
        row.attributedTitle = NSAttributedString(
            string: text,
            attributes: [.font: NSFont.monospacedDigitSystemFont(ofSize: 12, weight: .regular), .foregroundColor: NSColor.secondaryLabelColor]
        )
        row.isEnabled = false
        return row
    }

    private func rebuild() {
        menu.removeAllItems()
        let s = status
        switch s?.state {
        case "running":
            let n = s?.attention.count ?? 0, more = s?.moreAttention ?? 0
            let attention = n + more > 0 ? " · \(n + more) need attention" : ""
            menu.addItem(header("Hush", "Running · \(s?.sessions?.running ?? 0) active\(attention)",
                                color: n + more > 0 ? .systemOrange : .systemGreen))
        case "paused": menu.addItem(header("Hush", "Paused", color: .systemYellow))
        case "unavailable": menu.addItem(header("Hush", "Not responding", color: .systemRed))
        case "not_installed": menu.addItem(header("Hush", "Service not installed", color: .systemGray))
        default: menu.addItem(header("Hush", loading ? "Checking…" : "Status unknown", color: .systemGray))
        }
        if let started = s?.startedAtMs, s?.state == "running" {
            let date = Date(timeIntervalSince1970: TimeInterval(started) / 1000)
            let row = NSMenuItem(title: "Backend started " + RelativeDateTimeFormatter().localizedString(for: date, relativeTo: Date()), action: nil, keyEquivalent: "")
            row.isEnabled = false
            menu.addItem(row)
        }
        if let updating = updatingToVersion {
            menu.addItem(detailRow("Updating to \(updating)…"))
        } else if let u = upgradeStatus, u.updateAvailable, let latest = u.latestVersion {
            if u.canUpgrade {
                menu.addItem(action("Update to \(latest)…", #selector(installUpdate)))
            } else if u.releaseUrl != nil {
                menu.addItem(action("Update Available (\(latest))…", #selector(openReleasePage)))
            }
        }
        let attention = (s?.attention ?? []).filter { $0.threadId != nil }
        if !attention.isEmpty {
            menu.addItem(.separator())
            menu.addItem(section("Needs attention"))
            for a in attention { menu.addItem(action("\(a.title) — \(a.status)", #selector(openThread(_:)), represented: a.threadId)) }
        }
        if !active.isEmpty {
            menu.addItem(.separator())
            menu.addItem(section("Running"))
            for t in active.prefix(8) { menu.addItem(action(t.title.isEmpty ? "Thread \(t.id)" : t.title, #selector(openThread(_:)), represented: t.id)) }
        }
        if let m = metricsSummary7d {
            menu.addItem(.separator())
            menu.addItem(section("Last 7 days"))
            let costCue = MetricsFormat.shortCostCue(costUsd: m.costUsd, billed: m.billedCostUsd, estimated: m.estimatedCostUsd)
            menu.addItem(detailRow("\(costCue) · \(MetricsFormat.tokens(m.tokens.total)) tok · \(m.runs) runs"))
            let failRate: Double? = m.executionSuccessRate.map { max(0, 1.0 - $0) }
            menu.addItem(detailRow("Cache \(MetricsFormat.pct(m.cacheHitRate)) · Switch \(MetricsFormat.pct(m.switchedRate)) · Err \(MetricsFormat.pct(failRate))"))
            if !topWorkspaces7d.isEmpty {
                for ws in topWorkspaces7d.prefix(3) {
                    let line = "\(ws.displayName)  \(MetricsFormat.usd(ws.costUsd)) · \(MetricsFormat.pct(ws.cacheHitRate)) cache"
                    menu.addItem(action(line, #selector(openMetricsWorkspace(_:)), represented: ws.workspaceId))
                }
            }
        }
        menu.addItem(.separator())
        menu.addItem(action("Open Hush", #selector(openHush), key: "o"))
        menu.addItem(action("Metrics…", #selector(openMetrics), key: "m"))
        if updatingToVersion == nil {
            switch s?.state {
            case "running", "unavailable": menu.addItem(action("Restart Backend", #selector(restart)))
            case "paused": menu.addItem(action("Resume Backend", #selector(resume)))
            default: break
            }
            menu.addItem(action("Set Up Hush…", #selector(openSetup)))
            menu.addItem(action(checkingUpdate ? "Checking for Updates…" : "Check for Updates…", #selector(checkForUpdates)))
        }
        if s?.log != nil { menu.addItem(action("Show Service Log", #selector(showLog))) }
        menu.addItem(.separator())
        let openIn = NSMenuItem(title: "Open In", action: nil, keyEquivalent: "")
        let choices = NSMenu()
        for t in Terminal.allCases where available(t) {
            let row = action(t.title, #selector(chooseTerminal(_:)), represented: t.rawValue)
            row.state = t == terminal ? .on : .off
            choices.addItem(row)
        }
        openIn.submenu = choices
        menu.addItem(openIn)
        let login = action("Open Menu at Login", #selector(toggleLogin))
        login.state = SMAppService.mainApp.status == .enabled ? .on : .off
        menu.addItem(login)
        menu.addItem(action("Quit Hush Menu", #selector(quit), key: "q"))
    }

    // Terminals Hush can open in. Rex is driven through its CLI; the others
    // open a .command file, which needs no automation permission.
    private enum Terminal: String, CaseIterable {
        case rex, terminal, iterm, ghostty, system
        var title: String {
            switch self {
            case .rex: return "Rex"
            case .terminal: return "Terminal"
            case .iterm: return "iTerm"
            case .ghostty: return "Ghostty"
            case .system: return "Default App for .command Files"
            }
        }
        var bundleID: String? {
            switch self {
            case .rex: return "com.superlogical.rex"
            case .terminal: return "com.apple.Terminal"
            case .iterm: return "com.googlecode.iterm2"
            case .ghostty: return "com.mitchellh.ghostty"
            case .system: return nil
            }
        }
    }

    // The Rex CLI, which isn't on the PATH of an app started by Finder.
    private var rexCLI: URL? {
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        return [home + "/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex",
                home + "/.local/bin/rex", "/opt/homebrew/bin/rex", "/usr/local/bin/rex"]
            .first { FileManager.default.isExecutableFile(atPath: $0) }.map { URL(fileURLWithPath: $0) }
    }

    private func appURL(_ terminal: Terminal) -> URL? {
        terminal.bundleID.flatMap { NSWorkspace.shared.urlForApplication(withBundleIdentifier: $0) }
    }

    private func available(_ terminal: Terminal) -> Bool {
        switch terminal {
        case .system: return true
        case .rex: return rexCLI != nil && appURL(.rex) != nil
        default: return appURL(terminal) != nil
        }
    }

    private var terminal: Terminal {
        if let saved = UserDefaults.standard.string(forKey: "terminal").flatMap(Terminal.init(rawValue:)), available(saved) { return saved }
        return available(.rex) ? .rex : .terminal
    }

    private func openTerminal(_ args: [String]) {
        let command = [cli.path] + args
        if terminal == .rex, let rex = rexCLI {
            DispatchQueue.global(qos: .userInitiated).async {
                let process = Process()
                process.executableURL = rex
                process.arguments = ["run", "--label", "Hush", "--cwd", FileManager.default.homeDirectoryForCurrentUser.path, "--shell=none", "--"] + command
                process.standardOutput = FileHandle.nullDevice
                process.standardError = FileHandle.nullDevice
                let opened = (try? process.run()) != nil
                if opened { process.waitUntilExit() }
                DispatchQueue.main.async {
                    if opened && process.terminationStatus == 0, let app = self.appURL(.rex) {
                        NSWorkspace.shared.openApplication(at: app, configuration: NSWorkspace.OpenConfiguration())
                    } else {
                        self.openCommandFile(command, in: self.appURL(.terminal))
                    }
                }
            }
            return
        }
        if terminal == .ghostty, let app = appURL(.ghostty) {
            let config = NSWorkspace.OpenConfiguration()
            config.createsNewApplicationInstance = true
            config.arguments = ["-e"] + command
            NSWorkspace.shared.openApplication(at: app, configuration: config)
            return
        }
        openCommandFile(command, in: terminal == .system ? nil : appURL(terminal))
    }

    private func openCommandFile(_ command: [String], in app: URL?) {
        let quoted = command.map { "'" + $0.replacingOccurrences(of: "'", with: "'\\''") + "'" }.joined(separator: " ")
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("hush-menu", isDirectory: true)
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let script = dir.appendingPathComponent("open-\(UUID().uuidString).command")
        let body = "#!/bin/sh\nrm -f \"$0\"\ncd \"$HOME\"\nexec \(quoted)\n"
        guard FileManager.default.createFile(atPath: script.path, contents: Data(body.utf8), attributes: [.posixPermissions: 0o700]) else { return }
        if let app {
            NSWorkspace.shared.open([script], withApplicationAt: app, configuration: NSWorkspace.OpenConfiguration())
        } else {
            NSWorkspace.shared.open(script)
        }
    }

    @objc private func chooseTerminal(_ sender: NSMenuItem) {
        if let raw = sender.representedObject as? String { UserDefaults.standard.set(raw, forKey: "terminal") }
        rebuild()
    }

    @objc private func openHush() { openTerminal([]) }
    @objc private func openMetrics() { openMetricsWindow(workspaceId: nil) }
    @objc private func openMetricsWorkspace(_ sender: NSMenuItem) {
        openMetricsWindow(workspaceId: sender.representedObject as? String)
    }
    private func openMetricsWindow(workspaceId: String?) {
        Task { @MainActor [weak self] in
            guard let self else { return }
            let controller = self.metricsWindow ?? MetricsWindowController(cliURL: self.cli) { [weak self] threadId in
                self?.openTerminal(["--thread", threadId])
            }
            self.metricsWindow = controller
            controller.show(workspaceId: workspaceId)
        }
    }
    @objc private func openThread(_ sender: NSMenuItem) {
        if let id = sender.representedObject as? String { openTerminal(["--thread", id]) }
    }
    @objc private func restart() { background(["service", "restart"]) }
    @objc private func resume() { background(["service", "resume"]) }
    @objc private func showLog() {
        if let log = status?.log { NSWorkspace.shared.open(URL(fileURLWithPath: log)) }
    }
    /// Opens the setup wizard and automatically repairs the CLI link and
    /// required service. The wizard blocks those steps from a mounted image or
    /// App Translocation; PATH edits always remain explicit.
    @objc private func openSetup() { openSetupWindow() }

    private func safeGitHubURL(_ raw: String?) -> URL? {
        guard let raw, let url = URL(string: raw),
              url.scheme?.lowercased() == "https",
              url.host?.lowercased() == "github.com" else {
            return nil
        }
        return url
    }

    private func reportDeferredUpgradeResult() {
        let fm = FileManager.default
        let resultURL = fm.homeDirectoryForCurrentUser
            .appendingPathComponent(".hush/state/upgrade-result-v1.json")
        guard let data = try? Data(contentsOf: resultURL) else { return }
        try? fm.removeItem(at: resultURL)
        guard let result = try? JSONDecoder().decode(DeferredUpgradeResult.self, from: data), !result.ok else { return }
        DispatchQueue.main.async {
            NSApp.activate(ignoringOtherApps: true)
            let alert = NSAlert()
            alert.alertStyle = .warning
            alert.messageText = result.version.map { "Could not update Hush to \($0)" } ?? "Could not update Hush"
            alert.informativeText = result.message ?? "The previous version was restored."
            alert.runModal()
        }
    }

    private func refreshUpdateCacheIfStale() {
        guard !checkingUpdate, updatingToVersion == nil else { return }
        guard let u = upgradeStatus, u.stale, u.canUpgrade else { return }
        checkingUpdate = true
        DispatchQueue.global(qos: .utility).async {
            let (code, data, _) = self.runCapture(["upgrade", "check", "--json"])
            let decoded = code == 0 ? (try? JSONDecoder().decode(UpgradeStatus.self, from: data)) : nil
            DispatchQueue.main.async {
                self.checkingUpdate = false
                if let decoded {
                    self.upgradeStatusGen += 1
                    self.upgradeStatus = decoded
                    self.rebuild()
                }
            }
        }
    }

    @objc private func checkForUpdates() {
        guard !checkingUpdate, updatingToVersion == nil else { return }
        checkingUpdate = true
        rebuild()
        DispatchQueue.global(qos: .userInitiated).async {
            let (code, data, errText) = self.runCapture(["upgrade", "check", "--json"])
            let decoded = code == 0 ? (try? JSONDecoder().decode(UpgradeStatus.self, from: data)) : nil
            DispatchQueue.main.async {
                self.checkingUpdate = false
                if let decoded {
                    self.upgradeStatusGen += 1
                    self.upgradeStatus = decoded
                }
                self.rebuild()
                NSApp.activate(ignoringOtherApps: true)
                guard let st = decoded else {
                    let alert = NSAlert()
                    alert.alertStyle = .warning
                    alert.messageText = "Could not check for updates"
                    alert.informativeText = errText.isEmpty ? "GitHub Releases could not be reached." : errText
                    alert.runModal()
                    return
                }
                let releaseURL = self.safeGitHubURL(st.releaseUrl)
                if st.updateAvailable, let latest = st.latestVersion {
                    let alert = NSAlert()
                    alert.alertStyle = .informational
                    alert.messageText = "Hush \(latest) is available"
                    if st.canUpgrade {
                        alert.informativeText = "You are running \(st.currentVersion). Hush will download the release, pause the background service while replacing Hush.app, and reopen automatically."
                        alert.addButton(withTitle: "Update Now")
                        if releaseURL != nil { alert.addButton(withTitle: "Release Notes") }
                        alert.addButton(withTitle: "Later")
                        let response = alert.runModal()
                        if response == .alertFirstButtonReturn {
                            self.startUpgrade(to: latest)
                        } else if response == .alertSecondButtonReturn, let url = releaseURL {
                            NSWorkspace.shared.open(url)
                        }
                    } else {
                        alert.informativeText = st.reason ?? "Automatic upgrade is not available for this build."
                        if releaseURL != nil { alert.addButton(withTitle: "Open Release Page") }
                        alert.addButton(withTitle: "OK")
                        if alert.runModal() == .alertFirstButtonReturn, let url = releaseURL {
                            NSWorkspace.shared.open(url)
                        }
                    }
                    return
                }
                let alert = NSAlert()
                alert.alertStyle = .informational
                alert.messageText = "Hush is up to date"
                alert.informativeText = "You are running \(st.currentVersion)."
                alert.runModal()
            }
        }
    }

    @objc private func openReleasePage() {
        if let url = safeGitHubURL(upgradeStatus?.releaseUrl) {
            NSWorkspace.shared.open(url)
        }
    }

    @objc private func installUpdate() {
        guard updatingToVersion == nil, let latest = upgradeStatus?.latestVersion else { return }
        NSApp.activate(ignoringOtherApps: true)
        let alert = NSAlert()
        alert.alertStyle = .informational
        alert.messageText = "Update Hush to \(latest)?"
        alert.informativeText = "Hush will download the new release, pause the background service while replacing Hush.app, and reopen automatically. Active agent runs must finish first."
        alert.addButton(withTitle: "Update")
        alert.addButton(withTitle: "Cancel")
        if alert.runModal() == .alertFirstButtonReturn {
            startUpgrade(to: latest)
        }
    }

    private func startUpgrade(to version: String) {
        guard updatingToVersion == nil else { return }
        let fm = FileManager.default
        let logURL = fm.temporaryDirectory.appendingPathComponent("hush-upgrade-\(UUID().uuidString).log")
        _ = fm.createFile(atPath: logURL.path, contents: nil, attributes: [.posixPermissions: 0o600])

        updatingToVersion = version
        rebuild()

        // Run the bundled CLI directly so ServiceState sees the pinned
        // Hush.app executable path; once launched, its open inode stays valid
        // across the atomic bundle rename.
        let cliURL = self.cli
        let myPID = getpid()
        DispatchQueue.global(qos: .userInitiated).async {
            let logHandle = try? FileHandle(forWritingTo: logURL)
            let process = Process()
            process.executableURL = cliURL
            process.arguments = [
                "upgrade",
                "--to", version,
                "--quit-pid", "\(myPID)",
                "--relaunch-app",
            ]
            process.standardOutput = logHandle ?? FileHandle.nullDevice
            process.standardError = logHandle ?? FileHandle.nullDevice
            var launchError: Error?
            do {
                try process.run()
                process.waitUntilExit()
            } catch {
                launchError = error
            }
            try? logHandle?.close()

            let output = (try? String(contentsOf: logURL, encoding: .utf8))?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            try? fm.removeItem(at: logURL)

            // If the upgrade reached the swap phase, this HushMenu process was
            // terminated and any post-swap error is reported via
            // ~/.hush/state/upgrade-result-v1.json on relaunch. Reaching here
            // means upgrade exited before killing HushMenu.
            DispatchQueue.main.async {
                self.updatingToVersion = nil
                self.rebuild()
                if let launchError {
                    NSApp.activate(ignoringOtherApps: true)
                    NSAlert(error: launchError).runModal()
                } else if process.terminationStatus != 0 {
                    NSApp.activate(ignoringOtherApps: true)
                    let alert = NSAlert()
                    alert.alertStyle = .warning
                    alert.messageText = "Could not update Hush"
                    alert.informativeText = output.isEmpty ? "The updater exited with status \(process.terminationStatus)." : output
                    alert.runModal()
                }
            }
        }
    }

    /// Opens the wizard by itself the first time Hush runs with a step still
    /// missing, so a fresh install sees it without opening the menu. The offer
    /// is recorded once it counts, so a closed wizard is not reopened; the menu
    /// item stays available for later.
    private func offerSetupOnce() {
        let defaults = UserDefaults.standard
        guard !defaults.bool(forKey: "setupOffered") else { return }
        let cliURL = self.cli
        DispatchQueue.global(qos: .userInitiated).async {
            guard case .success(let status) = SetupCLIRunner(cliURL: cliURL).status(), !status.ready else { return }
            // The very first launch is usually from the disk image, where the
            // wizard can only say to move Hush to Applications. Count the offer
            // once Hush runs from /Applications or ~/Applications, so the first
            // launch there opens it again.
            let placed = status.app.inApplications && !status.app.onImage && !status.app.translocated
            DispatchQueue.main.async {
                guard !defaults.bool(forKey: "setupOffered") else { return }
                if placed { defaults.set(true, forKey: "setupOffered") }
                self.openSetupWindow()
            }
        }
    }

    private func openSetupWindow() {
        Task { @MainActor [weak self] in
            guard let self else { return }
            let controller = self.setupWindow ?? SetupWizardController(cliURL: self.cli) { [weak self] command in
                switch command {
                case .authStatus: self?.openTerminal(["auth", "status"])
                case .hush: self?.openTerminal([])
                }
            }
            self.setupWindow = controller
            controller.show(automatically: true)
        }
    }

    @objc private func toggleLogin() {
        do {
            if SMAppService.mainApp.status == .enabled { try SMAppService.mainApp.unregister() } else { try SMAppService.mainApp.register() }
        } catch {
            NSAlert(error: error).runModal()
        }
        rebuild()
    }
    @objc private func quit() { NSApp.terminate(nil) }

    private func background(_ args: [String]) {
        DispatchQueue.global(qos: .userInitiated).async { _ = self.run(args) }
    }
}

@main
enum HushMenuMain {
    static func main() {
        let app = NSApplication.shared
        let delegate = HushMenu()
        app.delegate = delegate
        app.setActivationPolicy(.accessory)
        app.run()
    }
}
