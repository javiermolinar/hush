// Hush setup wizard: automatically installs the command line tool and required
// background service, then proposes PATH changes for the detected login shell.
// Every step is re-runnable and the state is
// re-read after each action, so what the window shows is what the CLI reports.
import AppKit
import ServiceManagement
import SwiftUI

// MARK: - Wire types for `hush setup status --json`

struct SetupApp: Decodable {
    let path: String
    let bundle: String?
    let inApplications: Bool
    let onImage: Bool
    let translocated: Bool
    let mountedFrom: String?
    let problem: String?
    let fix: String?
}

struct SetupNode: Decodable {
    let path: String?
    let version: String?
    let bundled: Bool
    let ok: Bool
    let problem: String?
}

struct SetupCLI: Decodable {
    let link: String
    let exists: Bool
    let pointsHere: Bool
    // Points at another Hush.app's CLI: install repoints it instead of refusing.
    let replaceable: Bool?
    let target: String?
    let problem: String?
}

struct SetupShell: Decodable {
    let shell: String
    let file: String?
    let inPath: Bool
    let change: String?
    let problem: String?
}

struct SetupPath: Decodable {
    let dir: String
    let shell: String
    let known: Bool
    let inPath: Bool
    let shells: [SetupShell]
    let problem: String?
}

struct SetupBlocker: Decodable {
    let standalone: Bool
    let socket: String
    let problem: String?
}

// The setup service object is the existing service status shape plus the
// installed flag, so the wizard can tell a missing service from a paused one.
struct SetupService: Decodable {
    let state: String
    let sessions: Sessions?
    let attention: [Attention]
    let moreAttention: Int
    let startedAtMs: Int64?
    let log: String?
    let installed: Bool
}

struct SetupStatus: Decodable {
    let app: SetupApp
    let node: SetupNode
    let cli: SetupCLI
    let path: SetupPath
    let service: SetupService
    let blocker: SetupBlocker
    let missing: [String]
    let ready: Bool
}

// The one JSON error shape `hush setup` prints: {"error": CODE, "message": TEXT}.
struct SetupError: Decodable, Error {
    let error: String
    let message: String
}

// MARK: - CLI runner (off the main thread)

/// Runs the bundled CLI and decodes its JSON. Like MetricsCLIRunner, nothing
/// on the main thread waits for a process.
final class SetupCLIRunner: @unchecked Sendable {
    let cliURL: URL

    init(cliURL: URL) {
        self.cliURL = cliURL
    }

    private func run(_ args: [String]) -> (status: Int32, stdout: Data) {
        let process = Process()
        process.executableURL = cliURL
        process.arguments = args
        let out = Pipe()
        process.standardOutput = out
        process.standardError = FileHandle.nullDevice
        do { try process.run() } catch { return (-1, Data()) }
        let data = out.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        return (process.terminationStatus, data)
    }

    func status() -> Result<SetupStatus, SetupError> {
        let (code, data) = run(["setup", "status", "--json"])
        guard code == 0 else {
            return .failure(decodeError(data) ?? SetupError(error: "status_failed", message: "Could not read the setup state."))
        }
        do {
            return .success(try JSONDecoder().decode(SetupStatus.self, from: data))
        } catch {
            return .failure(SetupError(error: "status_failed", message: "Could not read the setup state: \(error.localizedDescription)"))
        }
    }

    /// Runs one setup action. Success decodes the step's JSON result; a
    /// failure decodes the stable error code so the wizard can word it.
    func run(_ action: String) -> Result<Data, SetupError> {
        let (code, data) = run(["setup", action])
        if code == 0 { return .success(data) }
        return .failure(decodeError(data) ?? SetupError(error: "setup_failed", message: "The step failed. Try again or run 'hush setup \(action)' in a terminal."))
    }

    private func decodeError(_ data: Data) -> SetupError? {
        try? JSONDecoder().decode(SetupError.self, from: data)
    }
}

// MARK: - Moving the app into Applications

/// Copies the running Hush.app into /Applications, or into ~/Applications when
/// /Applications is not writable, replacing an older copy at the same path.
/// The copy is staged beside the destination and its signature verified before
/// the swap; the replaced copy goes to the Trash. Returns the installed bundle.
private func installApplicationCopy(from source: URL) -> Result<URL, SetupError> {
    let fm = FileManager.default
    let name = source.lastPathComponent
    let parent: URL
    let system = URL(fileURLWithPath: "/Applications", isDirectory: true)
    if fm.isWritableFile(atPath: system.path) {
        parent = system
    } else {
        parent = fm.homeDirectoryForCurrentUser.appendingPathComponent("Applications", isDirectory: true)
        do {
            try fm.createDirectory(at: parent, withIntermediateDirectories: true)
        } catch {
            return .failure(SetupError(error: "destination_unwritable", message: "Could not create \(parent.path): \(error.localizedDescription)"))
        }
    }
    let destination = parent.appendingPathComponent(name)
    if destination.standardizedFileURL.path == source.standardizedFileURL.path {
        return .success(destination)
    }
    let staging = parent.appendingPathComponent(".\(name).installing-\(getpid())")
    let previous = parent.appendingPathComponent(".\(name).previous-\(getpid())")
    _ = try? fm.removeItem(at: staging)
    _ = try? fm.removeItem(at: previous)
    do {
        // ditto keeps the bundle's signature and attributes; codesign proves
        // the copy is intact before it takes the app's place.
        try runTool("/usr/bin/ditto", [source.path, staging.path])
        try runTool("/usr/bin/codesign", ["--verify", "--deep", "--strict", staging.path])
    } catch {
        _ = try? fm.removeItem(at: staging)
        return .failure(SetupError(error: "copy_failed", message: error.localizedDescription))
    }
    // Quit any other Hush running from the destination: its files are about to
    // be replaced.
    let bundleId = Bundle.main.bundleIdentifier ?? ""
    for app in NSRunningApplication.runningApplications(withBundleIdentifier: bundleId) where app.processIdentifier != getpid() {
        guard app.bundleURL?.standardizedFileURL.path == destination.standardizedFileURL.path else { continue }
        if app.terminate() {
            let deadline = Date().addingTimeInterval(2)
            while !app.isTerminated && Date() < deadline { usleep(50_000) }
        }
    }
    var moved: URL?
    if fm.fileExists(atPath: destination.path) {
        do {
            try fm.moveItem(at: destination, to: previous)
            moved = previous
        } catch {
            _ = try? fm.removeItem(at: staging)
            return .failure(SetupError(error: "replace_failed", message: "Could not move the old \(name) aside: \(error.localizedDescription)"))
        }
    }
    do {
        try fm.moveItem(at: staging, to: destination)
    } catch {
        if let moved { try? fm.moveItem(at: moved, to: destination) }
        _ = try? fm.removeItem(at: staging)
        return .failure(SetupError(error: "move_failed", message: "Could not install \(destination.path): \(error.localizedDescription)"))
    }
    if let moved {
        // Trash keeps the replaced copy recoverable; fall back to deleting it.
        do { try fm.trashItem(at: moved, resultingItemURL: nil) } catch { _ = try? fm.removeItem(at: moved) }
    }
    return .success(destination)
}

/// Runs a tool and throws its stderr as the error message when it fails.
private func runTool(_ path: String, _ arguments: [String]) throws {
    let process = Process()
    process.executableURL = URL(fileURLWithPath: path)
    process.arguments = arguments
    let err = Pipe()
    process.standardError = err
    process.standardOutput = FileHandle.nullDevice
    do {
        try process.run()
    } catch {
        throw SetupError(error: "tool_failed", message: "Could not run \(path): \(error.localizedDescription)")
    }
    let data = err.fileHandleForReading.readDataToEndOfFile()
    process.waitUntilExit()
    guard process.terminationStatus == 0 else {
        let text = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        throw SetupError(error: "tool_failed", message: text.isEmpty ? "\(URL(fileURLWithPath: path).lastPathComponent) exited with status \(process.terminationStatus)." : text)
    }
}

// MARK: - Model

@MainActor
final class SetupWizardModel: ObservableObject {
    @Published var status: SetupStatus?
    @Published var busy: Set<String> = []
    @Published var error: SetupError?
    @Published var notice: String?
    @Published var loginItemOffered = false
    @Published var loginItemEnabled = SMAppService.mainApp.status == .enabled
    @Published var movingToApplications = false

    private let runner: SetupCLIRunner
    private var refreshGeneration = 0
    private var automaticSetup = false

    init(runner: SetupCLIRunner) {
        self.runner = runner
    }

    func refresh() {
        refreshGeneration += 1
        let generation = refreshGeneration
        let runner = self.runner
        DispatchQueue.global(qos: .userInitiated).async {
            let result = runner.status()
            DispatchQueue.main.async {
                guard generation == self.refreshGeneration else { return }
                switch result {
                case .success(let st):
                    self.status = st
                    self.continueAutomaticSetup()
                case .failure(let err): self.error = err
                }
            }
        }
    }

    /// Installs the CLI and required service without changing shell files.
    /// PATH remains an explicit, reviewable step in the wizard.
    func bootstrap() {
        automaticSetup = true
        refresh()
    }

    private func continueAutomaticSetup() {
        guard automaticSetup, busy.isEmpty, let status else { return }
        guard status.app.inApplications, !status.app.onImage, !status.app.translocated else {
            automaticSetup = false
            return
        }
        if !status.cli.pointsHere {
            guard !status.cli.exists || status.cli.replaceable == true else {
                automaticSetup = false
                return
            }
            runStep(SetupStep.cli.rawValue, action: "cli")
            return
        }
        if !status.service.installed || status.service.state != "running" {
            runStep(SetupStep.service.rawValue, action: "service")
            return
        }
        automaticSetup = false
    }

    func isBusy(_ step: String) -> Bool { busy.contains(step) }

    /// True when the app lives on a mounted image or in App Translocation:
    /// the CLI link and LoginAgent would pin a path that will disappear.
    var blockedByLocation: Bool {
        guard let app = status?.app else { return true }
        return app.onImage || app.translocated || !app.inApplications
    }

    /// True when this copy can move itself into Applications.
    var needsMoveToApplications: Bool {
        guard let app = status?.app else { return false }
        return app.bundle != nil && !app.inApplications
    }

    /// Copies Hush.app into /Applications (or ~/Applications when /Applications
    /// is not writable), replaces an older copy there, and relaunches from the
    /// new location. The CLI link and the LaunchAgent both pin where the app
    /// lives, so moving it is the only way to finish the Applications step.
    func moveToApplications() {
        guard !movingToApplications else { return }
        let source = Bundle.main.bundleURL
        guard source.pathExtension == "app" else {
            error = SetupError(error: "not_an_app_bundle", message: "Hush is not running from an app bundle, so there is nothing to move.")
            return
        }
        movingToApplications = true
        error = nil
        notice = nil
        DispatchQueue.global(qos: .userInitiated).async {
            let result = installApplicationCopy(from: source)
            DispatchQueue.main.async {
                self.movingToApplications = false
                switch result {
                case .failure(let err):
                    self.error = err
                case .success(let installed):
                    // Open the new copy before quitting this one, so the move
                    // never leaves the user without a menu bar item.
                    let config = NSWorkspace.OpenConfiguration()
                    config.createsNewApplicationInstance = true
                    config.activates = true
                    NSWorkspace.shared.openApplication(at: installed, configuration: config) { _, openError in
                        DispatchQueue.main.async {
                            if let openError {
                                self.error = SetupError(error: "relaunch_failed", message: "Hush is now at \(installed.path) but could not be opened: \(openError.localizedDescription)")
                            } else {
                                NSApp.terminate(nil)
                            }
                        }
                    }
                }
            }
        }
    }

    /// Runs one step off the main thread, then re-reads the real state.
    func runStep(_ step: String, action: String) {
        guard !isBusy(step) else { return }
        // The CLI link and LoginAgent pin the app location. Never install from a
        // mounted image, an App Translocation path, or outside Applications.
        if blockedByLocation {
            error = SetupError(error: "app_not_in_applications", message: "Move Hush to Applications first, then open it from there.")
            return
        }
        busy.insert(step)
        error = nil
        notice = nil
        let runner = self.runner
        DispatchQueue.global(qos: .userInitiated).async {
            let result = runner.run(action)
            DispatchQueue.main.async {
                self.busy.remove(step)
                switch result {
                case .success:
                    self.refresh()
                    if step == SetupStep.service.rawValue {
                        // The service now starts the backend at login; offer to
                        // stop the menu app from doing the same.
                        self.loginItemOffered = SMAppService.mainApp.status == .enabled
                    }
                case .failure(let err):
                    self.automaticSetup = false
                    // Re-running an already-installed service is a busy refusal,
                    // not something to shout about: the state already says so.
                    if !(err.error == "service_profile_busy" && self.status?.service.installed == true) {
                        self.error = err
                    }
                    self.refresh()
                }
            }
        }
    }

    func disableLoginItem() {
        busy.insert("loginitem")
        do {
            try SMAppService.mainApp.unregister()
            loginItemEnabled = false
            loginItemOffered = false
            notice = "Open Menu at Login is off. The background service starts the backend at login."
        } catch {
            self.error = SetupError(error: "login_item_failed", message: error.localizedDescription)
        }
        busy.remove("loginitem")
    }
}

// MARK: - Steps

enum SetupStep: String, CaseIterable, Identifiable {
    case applications, cli, path, service, done
    var id: String { rawValue }
    var title: String {
        switch self {
        case .applications: return "Applications"
        case .cli: return "Command Line Tool"
        case .path: return "PATH"
        case .service: return "Background Service"
        case .done: return "Done"
        }
    }
    var icon: String {
        switch self {
        case .applications: return "folder"
        case .cli: return "terminal"
        case .path: return "arrow.triangle.branch"
        case .service: return "gearshape.2"
        case .done: return "checkmark.seal"
        }
    }
}

// MARK: - View

struct SetupWizardView: View {
    @ObservedObject var model: SetupWizardModel
    let onOpenTerminal: (SetupTerminalCommand) -> Void

    var body: some View {
        VStack(spacing: 0) {
            header
            Divider()
            ScrollView {
                VStack(alignment: .leading, spacing: 14) {
                    if let error = model.error {
                        errorBanner(error)
                    }
                    applicationsStep
                    cliStep
                    pathStep
                    serviceStep
                    doneStep
                }
                .padding(18)
            }
        }
        .frame(minWidth: 640, idealWidth: 700, minHeight: 620, idealHeight: 700)
        .onAppear { model.refresh() }
    }

    // A failed step's code and message, as `hush setup` reported them.
    private func errorBanner(_ error: SetupError) -> some View {
        HStack(alignment: .top, spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill").foregroundColor(.orange)
            VStack(alignment: .leading, spacing: 2) {
                Text(error.message).font(.callout)
                Text(error.error)
                    .font(.system(.caption2, design: .monospaced))
                    .foregroundColor(.secondary)
            }
            Spacer()
            Button("Dismiss") { model.error = nil }.font(.caption)
        }
        .padding(10)
        .background(Color.orange.opacity(0.12))
        .cornerRadius(6)
    }

    private var header: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            Text("Set Up Hush")
                .font(.title2.weight(.semibold))
            Spacer()
            if let st = model.status {
                Label(st.ready ? "Everything is set up" : "\(st.missing.count) step(s) left",
                      systemImage: st.ready ? "checkmark.circle.fill" : "circle.dashed")
                    .font(.caption)
                    .foregroundColor(st.ready ? .green : .secondary)
            }
            Button {
                model.refresh()
            } label: {
                Image(systemName: "arrow.clockwise")
            }
            .help("Refresh the setup state")
        }
        .padding(.horizontal, 18)
        .padding(.vertical, 12)
        .background(Color(nsColor: .windowBackgroundColor))
    }

    // Each step card: icon, state, explanation, the exact planned change, and
    // the action button. done is passed by the model's computed state below.
    private func stepCard<Content: View, Details: View>(_ step: SetupStep, done: Bool, state: String,
                                                        @ViewBuilder actions: () -> Content,
                                                        @ViewBuilder details: () -> Details) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                Image(systemName: done ? "checkmark.circle.fill" : step.icon)
                    .foregroundColor(done ? .green : .accentColor)
                Text(step.title).font(.headline)
                Spacer()
                Text(state)
                    .font(.caption.weight(.medium))
                    .foregroundColor(done ? .green : .orange)
            }
            details()
            HStack(spacing: 10) { actions() }
        }
        .padding(14)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor))
        .cornerRadius(8)
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color(nsColor: .separatorColor), lineWidth: 1))
    }

    private func monospacedBlock(_ text: String) -> some View {
        ScrollView(.horizontal, showsIndicators: false) {
            Text(text)
                .font(.system(.caption, design: .monospaced))
                .textSelection(.enabled)
                .padding(8)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color(nsColor: .textBackgroundColor))
                .cornerRadius(6)
        }
        .frame(maxHeight: 150)
    }

    // 1. Applications
    private var applicationsStep: some View {
        let app = model.status?.app
        let inPlace = app?.inApplications ?? true
        return stepCard(.applications, done: inPlace,
                        state: inPlace ? (app?.bundle == nil ? "Not applicable" : "In Applications") : "Action needed",
                        actions: {
            if model.needsMoveToApplications {
                Button("Move to Applications") { model.moveToApplications() }
                    .disabled(model.movingToApplications)
                if model.movingToApplications { ProgressView().controlSize(.small) }
            }
            Button("Open Applications") {
                NSWorkspace.shared.open(URL(fileURLWithPath: "/Applications"))
            }
        },
        details: {
            if let app {
                if app.onImage || app.translocated || !app.inApplications {
                    Text("Finish this step first: the command line link and background service pin where Hush lives.")
                        .font(.callout).foregroundColor(.orange)
                }
                if let bundle = app.bundle {
                    LabeledContent("Location", value: bundle).font(.callout)
                } else {
                    Text("Hush is not running from an app bundle, so there is nothing to move.")
                        .font(.callout).foregroundColor(.secondary)
                }
                if let problem = app.problem {
                    Text(problem).font(.callout).foregroundColor(.orange)
                }
                if let fix = app.fix {
                    Text(fix).font(.callout).foregroundColor(.secondary)
                }
                if app.onImage, let from = app.mountedFrom {
                    Text("Mounted from \(from). Drag Hush.app into Applications, eject the disk image, then open it there.")
                        .font(.callout).foregroundColor(.secondary)
                }
                if app.translocated {
                    Text("macOS translocated a quarantined app to a random read-only path. Copying it to Applications gives it a stable location.")
                        .font(.callout).foregroundColor(.secondary)
                }
            } else {
                Text("Reading the app location…").font(.callout).foregroundColor(.secondary)
            }
        })
    }

    // 2. Command line tool
    private var cliStep: some View {
        let cli = model.status?.cli
        let done = cli?.pointsHere ?? false
        return stepCard(.cli, done: done, state: done ? "Installed" : (cli?.problem != nil ? "Blocked" : "Not installed"),
                        actions: {
            Button(done ? "Reinstall" : "Install Command") {
                model.runStep("cli", action: "cli")
            }
            .disabled(model.isBusy("cli") || model.blockedByLocation ||
                (cli?.problem != nil && !(cli?.pointsHere ?? false) && !(cli?.replaceable ?? false)))
            if model.isBusy("cli") { ProgressView().controlSize(.small) }
        },
        details: {
            if let cli {
                LabeledContent("Link", value: cli.link).font(.callout)
                if let target = cli.target {
                    LabeledContent("Points to", value: target).font(.callout).foregroundColor(.secondary)
                }
                Text(cli.pointsHere
                     ? "The hush command is linked to this app."
                     : "Create ~/.local/bin/hush as a link to this app. Standalone Hush commands are replaced; unrelated commands are never replaced.")
                    .font(.callout).foregroundColor(.secondary)
                if let problem = cli.problem, !cli.pointsHere {
                    Text(problem).font(.callout).foregroundColor(.orange)
                }
            } else {
                Text("Reading the command link…").font(.callout).foregroundColor(.secondary)
            }
        })
    }

    // 3. PATH
    private var pathStep: some View {
        let path = model.status?.path
        let done = path?.inPath ?? false
        let shellName = path.map { URL(fileURLWithPath: $0.shell).lastPathComponent } ?? ""
        return stepCard(.path, done: done,
                        state: done ? "Already on PATH" : (path?.known == false ? "Needs manual setup" : "Not on PATH"),
                        actions: {
            Button("Fix PATH") { model.runStep("path", action: "path") }
                .disabled(model.isBusy("path") || model.blockedByLocation || (path?.known == false) || done)
            if model.isBusy("path") { ProgressView().controlSize(.small) }
        },
        details: {
            if let path {
                LabeledContent("Login shell", value: path.shell.isEmpty ? "Unknown" : path.shell).font(.callout)
                if done {
                    Text("\(path.dir) is already on PATH in \(shellName.isEmpty ? "your login shell" : shellName).")
                        .font(.callout).foregroundColor(.secondary)
                } else if let problem = path.problem {
                    Text(problem).font(.callout).foregroundColor(.orange)
                }
                ForEach(path.shells.filter { !$0.inPath }, id: \.shell) { shell in
                    if let file = shell.file {
                        Text("Adds \(path.dir) to \(file):").font(.callout).foregroundColor(.secondary)
                    }
                    if let change = shell.change {
                        monospacedBlock(change)
                    }
                    if let problem = shell.problem {
                        Text(problem).font(.callout).foregroundColor(.orange)
                    }
                }
                if !done, path.shells.allSatisfy({ $0.inPath }) {
                    Text("Run 'hush setup path' to understand why it is not detected yet.")
                        .font(.callout).foregroundColor(.secondary)
                }
            } else {
                Text("Reading the PATH state…").font(.callout).foregroundColor(.secondary)
            }
        })
    }

    // 4. Background service
    private var serviceStep: some View {
        let service = model.status?.service
        let installed = service?.installed ?? false
        let running = service?.state == "running"
        let state: String = {
            guard let service else { return "Checking…" }
            switch service.state {
            case "running": return "Running"
            case "paused": return "Paused"
            case "unavailable": return "Installed, not answering"
            default: return "Not installed"
            }
        }()
        let blocker = model.status?.blocker
        return stepCard(.service, done: running, state: state,
                        actions: {
            // Re-running is safe: the CLI reports the installed service as a
            // busy refusal instead of replacing it.
            Button(installed ? "Reinstall" : "Install") {
                model.runStep(SetupStep.service.rawValue, action: "service")
            }
            .disabled(model.isBusy(SetupStep.service.rawValue) || model.blockedByLocation)
            if model.isBusy(SetupStep.service.rawValue) { ProgressView().controlSize(.small) }
        },
        details: {
            Text("Automatically install a LaunchAgent for your account so the backend starts at login and stays available.")
                .font(.callout).foregroundColor(.secondary)
            if let blocker, blocker.standalone, !installed {
                Text("HushMenu is holding the backend through the default profile. Installing will ask that backend to stop first, which lets active runs finish.")
                    .font(.callout).foregroundColor(.orange)
            }
            if let blocker, let problem = blocker.problem {
                Text(problem).font(.callout).foregroundColor(.orange)
            }
            if let service, service.state == "unavailable", let log = service.log {
                Text("The service is installed but not answering. Check \(log).").font(.callout).foregroundColor(.orange)
            }
            if installed {
                Text("Manage it with 'hush service status', 'hush service restart', or 'hush service uninstall' in a terminal.")
                    .font(.callout).foregroundColor(.secondary)
            }
            if model.loginItemOffered {
                Divider()
                Text("The background service now starts the backend at login. Turn off Open Menu at Login so it is the only thing that starts it?")
                    .font(.callout).foregroundColor(.secondary)
                HStack(spacing: 10) {
                    Button("Turn Off Open Menu at Login") { model.disableLoginItem() }
                    Button("Keep It") { model.loginItemOffered = false }
                }
            }
        })
    }

    // 5. Done
    private var doneStep: some View {
        let ready = model.status?.ready ?? false
        return stepCard(.done, done: ready, state: ready ? "Ready" : "Not finished yet",
                        actions: {
            Button("Open a Terminal: hush auth status") {
                onOpenTerminal(.authStatus)
            }
            Button("Open a Terminal: hush") { onOpenTerminal(.hush) }
        },
        details: {
            if let st = model.status {
                if st.ready {
                    Text("Everything is installed. Use the buttons below to sign in to a provider or start Hush in a terminal.")
                        .font(.callout).foregroundColor(.secondary)
                } else {
                    Text("Still to do: \(st.missing.joined(separator: ", ")).").font(.callout).foregroundColor(.orange)
                }
                if let node = st.node.problem, !st.node.ok {
                    Text("Node: \(node)").font(.callout).foregroundColor(.orange)
                }
            } else {
                Text("Reading the setup state…").font(.callout).foregroundColor(.secondary)
            }
            if let notice = model.notice {
                Text(notice).font(.callout).foregroundColor(.secondary)
            }
        })
    }
}

enum SetupTerminalCommand {
    case authStatus
    case hush
}

// MARK: - Window controller

@MainActor
final class SetupWizardController: NSObject, NSWindowDelegate {
    private var window: NSWindow?
    private let model: SetupWizardModel
    private let runner: SetupCLIRunner
    private let onOpenTerminal: (SetupTerminalCommand) -> Void

    init(cliURL: URL, onOpenTerminal: @escaping (SetupTerminalCommand) -> Void) {
        self.runner = SetupCLIRunner(cliURL: cliURL)
        self.model = SetupWizardModel(runner: self.runner)
        self.onOpenTerminal = onOpenTerminal
        super.init()
    }

    func show(automatically: Bool = false) {
        if let existing = window {
            existing.makeKeyAndOrderFront(nil)
            NSApp.activate(ignoringOtherApps: true)
            if automatically { model.bootstrap() } else { model.refresh() }
            return
        }
        let view = SetupWizardView(model: model, onOpenTerminal: onOpenTerminal)
        let hosting = NSHostingController(rootView: view)
        let win = NSWindow(contentViewController: hosting)
        win.title = "Set Up Hush"
        win.setContentSize(NSSize(width: 720, height: 720))
        win.styleMask = [.titled, .closable, .miniaturizable, .resizable]
        win.isReleasedWhenClosed = false
        win.delegate = self
        win.center()
        window = win
        win.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        if automatically { model.bootstrap() } else { model.refresh() }
    }

    func windowWillClose(_ notification: Notification) {
        // The model is small and holds no subscription; nothing to cancel.
    }
}
