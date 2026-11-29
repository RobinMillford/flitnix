import Cocoa
import UniformTypeIdentifiers

/// Flitnix Share Extension (NSExtensionRequestHandling) for macOS Finder / Share Sheet.
/// Extracts selected local file/folder URLs safely and hands them to the main Flitnix
/// bundle via LaunchServices (`NSWorkspace.shared.open`), preserving single-instance coalescing
/// without spawning shell subcommands.
class ShareViewController: NSViewController {
    private let hostBundleID = "io.github.robinmillford.flitnix"

    override func loadView() {
        self.view = NSView(frame: NSRect(x: 0, y: 0, width: 320, height: 120))
    }

    override func viewDidAppear() {
        super.viewDidAppear()
        forwardSelectedFiles()
    }

    private func forwardSelectedFiles() {
        guard let items = extensionContext?.inputItems as? [NSExtensionItem] else {
            completeRequest()
            return
        }

        let group = DispatchGroup()
        let lock = NSLock()
        var urls: [URL] = []
        let fileURLType = UTType.fileURL.identifier

        for item in items {
            guard let attachments = item.attachments else { continue }
            for provider in attachments where provider.hasItemConformingToTypeIdentifier(fileURLType) {
                group.enter()
                provider.loadItem(forTypeIdentifier: fileURLType, options: nil) { data, _ in
                    defer { group.leave() }
                    if let url = data as? URL, url.isFileURL {
                        lock.lock()
                        urls.append(url)
                        lock.unlock()
                    } else if let rawData = data as? Data,
                              let str = String(data: rawData, encoding: .utf8),
                              let url = URL(string: str), url.isFileURL {
                        lock.lock()
                        urls.append(url)
                        lock.unlock()
                    }
                }
            }
        }

        group.notify(queue: .main) { [weak self] in
            guard let self = self else { return }
            if !urls.isEmpty,
               let appURL = NSWorkspace.shared.urlForApplication(withBundleIdentifier: self.hostBundleID) {
                let cfg = NSWorkspace.OpenConfiguration()
                cfg.activates = true
                NSWorkspace.shared.open(urls, withApplicationAt: appURL, configuration: cfg) { _, _ in
                    self.completeRequest()
                }
            } else {
                self.completeRequest()
            }
        }
    }

    private func completeRequest() {
        extensionContext?.completeRequest(returningItems: nil, completionHandler: nil)
    }
}
