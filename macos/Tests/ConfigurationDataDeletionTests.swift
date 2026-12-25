import Foundation
import XCTest

final class ConfigurationDataDeletionTests: XCTestCase {
    func testSystemDeletionIncludesCurrentExtensionStateDirectory() {
        let expected = "/private/var/root/Library/Group Containers/"
            + XDialBuildIdentity.appGroupIdentifier + "/NetworkExtension"
        XCTAssertTrue(SystemDataDeletion.paths.contains(expected))
    }

    func testSystemDeletionStopsWhenAdministratorAuthorizationFails() {
        var command: String?
        XCTAssertThrowsError(try SystemDataDeletion.run { shell in
            command = shell
            return false
        }) { error in
            XCTAssertEqual(
                (error as NSError).localizedDescription,
                "删除 XDial 配置、密码和扩展状态失败（用户取消授权或权限不足），已停止卸载"
            )
        }
        XCTAssertTrue(command?.contains("NetworkExtension") == true)
    }

    func testCheckboxControlsRemovalOfCurrentAndAllLegacyConfiguration() throws {
        let home = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: home) }
        var paths = ConfigurationStorage.legacyLocations.flatMap { [$0.preferencesPath, $0.dataPath + "/vault.json"] }
        paths.append(ConfigurationStorage.directoryPath + "/profiles.enc")
        for path in paths + [".unrelated/keep.txt"] {
            let url = home.appendingPathComponent(path)
            try FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
            try Data("saved data".utf8).write(to: url)
        }
        var domains: [String] = []
        var services: [String] = []
        try ConfigurationDataDeletion.run(deleteData: false, home: home,
            removePreferences: { domains.append($0) }, removeKeychain: { services.append($0) })
        XCTAssertTrue(domains.isEmpty)
        XCTAssertTrue(services.isEmpty)
        for path in paths { XCTAssertTrue(FileManager.default.fileExists(atPath: home.appendingPathComponent(path).path)) }
        try ConfigurationDataDeletion.run(deleteData: true, home: home,
            removePreferences: { domains.append($0) }, removeKeychain: { services.append($0) })
        for path in paths { XCTAssertFalse(FileManager.default.fileExists(atPath: home.appendingPathComponent(path).path), path) }
        XCTAssertTrue(FileManager.default.fileExists(atPath: home.appendingPathComponent(".unrelated/keep.txt").path))
        XCTAssertEqual(Set(domains), Set(ConfigurationStorage.preferenceDomains))
        XCTAssertEqual(Set(services), Set(ConfigurationStorage.keychainServices))
    }

    func testOtherRunningVersionsBlockSharedDataDeletion() throws {
        // A running retired Next can still write its data back, so it blocks too.
        XCTAssertTrue(ConfigurationDataDeletion.applicationIdentifiers.contains("com.kafeifei.xdial.next"))
        for current in ["com.xd.xdial.debug", "com.xd.xdial.app"] {
            XCTAssertNoThrow(try ConfigurationDataDeletion.validateExclusiveAccess(runningIdentifiers: [current, "com.apple.finder"], currentIdentifier: current))
            for other in ConfigurationDataDeletion.applicationIdentifiers where other != current {
                XCTAssertThrowsError(try ConfigurationDataDeletion.validateExclusiveAccess(runningIdentifiers: [current, other], currentIdentifier: current))
            }
        }
    }

    func testCredentialRemovalFailureIsReported() throws {
        let home = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        XCTAssertThrowsError(try ConfigurationDataDeletion.run(deleteData: true, home: home,
            removePreferences: { _ in }, removeKeychain: { _ in throw ProfileLibraryError.invalid("locked") }))
    }
}
