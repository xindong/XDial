import XCTest
@testable import XDial

final class MobileConfigurationSupportTests: XCTestCase {
    func testOnDemandErrorsFollowSelectedLanguageAndKeepSystemDetails() {
        let cases = [
            ("无法安全保存系统级按需重连启动包", "Could not securely save the on-demand reconnect configuration"),
            ("启用系统级按需重连失败：detail (NEVPNErrorDomain 5)", "Could not enable on-demand reconnect: detail (NEVPNErrorDomain 5)"),
            ("无法停用系统级按需重连：detail (NEVPNErrorDomain 5)", "Could not disable on-demand reconnect: detail (NEVPNErrorDomain 5)"),
            ("unknown detail", "unknown detail"),
        ]
        for (chinese, english) in cases {
            XCTAssertEqual(systemOnDemandFailureText(chinese, isChinese: false), english)
            XCTAssertEqual(systemOnDemandFailureText(chinese, isChinese: true), chinese)
        }
    }

    func testChinaListsAreRecognizedByFileName() {
        let china = [
            "https://e.test/geosite-cn.srs", "https://e.test/a/geoip-cn.srs?v=1", "https://e.test/geo/geosite/cn.srs",
            "https://e.test/china_ip_list.txt", "https://e.test/accelerated-domains.china.conf", "https://e.test/chnroutes2.txt",
        ]
        let other = [
            "https://e.test/geosite/geolocation-!cn.srs", "https://e.test/geosite/geolocation-%21cn.srs", "https://e.test/geosite-geolocation-not-cn.srs",
            "https://e.test/restricted.srs", "https://e.test/cnn.srs", "https://cn.e.test/rules.srs", "",
        ]
        for url in china { XCTAssertTrue(RuleSet(id: "r", name: "r", type: "url", url: url).isChinaList, url) }
        for url in other { XCTAssertFalse(RuleSet(id: "r", name: "r", type: "url", url: url).isChinaList, url) }
        XCTAssertFalse(RuleSet(id: "r", name: "geosite-cn.srs", type: "manual").isChinaList)
        var inverted = RuleSet(id: "r", name: "r", type: "url", url: china[0])
        inverted.invert = true
        XCTAssertFalse(inverted.isChinaList, "取反后匹配的是国内以外")
    }

    func testDomesticTemplatesSendChinaListsDirect() {
        func remote(_ id: String, _ file: String) -> RuleSet {
            RuleSet(id: id, name: id, type: "url", url: "https://e.test/\(file)")
        }
        func routes(_ scenario: Scenario) -> [String] {
            scenario.bindings.filter { !RuleSet.isConnectivityTestRuleID($0.ruleSetID) }
                .map { "\($0.ruleSetID)>\($0.lineID)" }
        }
        let preset = [
            remote("sites", "geosite-cn.srs"), remote("overseas", "geolocation-!cn.srs"), remote("ips", "geoip-cn.srs"),
        ]
        let domestic = Profile.templateDomestic(
            ruleSetIDs: ["intranet"], remoteRuleSets: preset, vpnLineID: "vpn", directLineID: "direct")
        XCTAssertEqual(routes(domestic), ["intranet>vpn", "sites>direct", "overseas>vpn", "ips>direct"])
        XCTAssertEqual(domestic.defaultLineID, "vpn")

        let withProxy = Profile.templateDomesticSS(
            ruleSetIDs: ["intranet"], remoteRuleSets: preset, vpnLineID: "vpn", ssLineID: "ss", directLineID: "direct")
        XCTAssertEqual(routes(withProxy), ["intranet>vpn", "sites>direct", "overseas>ss", "ips>direct"])
        XCTAssertEqual(withProxy.defaultLineID, "ss")

        var outside = remote("outside", "geosite-cn.srs")
        outside.invert = true
        let inverted = Profile.templateDomestic(
            ruleSetIDs: [], remoteRuleSets: [outside], vpnLineID: "vpn", directLineID: "direct")
        XCTAssertEqual(routes(inverted), ["outside>vpn"])
        XCTAssertEqual(inverted.defaultLineID, "direct")

        // 没有国内名单时保持原来的含义：第一条远程规则走 VPN，其余直连。
        let blocked = Profile.templateDomestic(
            ruleSetIDs: [], remoteRuleSets: [remote("restricted", "restricted.srs"), remote("more", "more.srs")],
            vpnLineID: "vpn", directLineID: "direct")
        XCTAssertEqual(routes(blocked), ["restricted>vpn"])
        XCTAssertEqual(blocked.defaultLineID, "direct")
    }

    func testExportMarksAndRemovesSensitiveConfiguration() throws {
        var profile = Profile.bootstrap()
        let privateGroup = try JSONDecoder().decode(
            SubProxyGroup.self,
            from: Data(#"{"name":"Auto","type":"urltest","proxies":["Imported line"],"url":"https://probe.example.com/check?token=probe-secret"}"#.utf8)
        )
        let privateRule = try JSONDecoder().decode(
            SubRule.self,
            from: Data(#"{"type":"rule-set","value":"https://rules.example.com/list?token=rule-secret","group":"Auto"}"#.utf8)
        )
        profile.lines[1].vpnServer = "gateway.example.com"
        profile.lines[1].vpnUsername = "sensitive-user"
        profile.lines[1].vpnPassword = "sensitive-password"
        profile.lines[2].trojanPassword = "sensitive-node-key"
        profile.lines[2].vmessUUID = "sensitive-uuid"
        profile.ruleSets.append(RuleSet(
            id: "remote-policy",
            name: "Remote Policy",
            type: "url",
            url: "https://rule-user:rule-password@rules.example.com/rule-path-secret/list.srs?token=rule-query"
        ))
        profile.subscriptions = [
            Subscription(
                id: "sub-1",
                name: "Private subscription",
                url: "https://subscription.example.com/list?token=sensitive-token",
                lines: [
                    Line(
                        id: "sub-line",
                        name: "Imported line",
                        type: "shadowsocks",
                        ssPassword: "nested-password"
                    ),
                ],
                proxyGroups: [privateGroup],
                rules: [privateRule]
            ),
        ]
        profile.subscriptions[0].testURL = "https://health.example.com/ping?token=health-secret"
        profile.subscriptions[0].geoIPRuleSetURLTemplate =
            "https://geo.example.com/{code}.srs?token=geo-secret"

        let data = try MobileConfigurationService.exportData(for: profile)
        let text = try XCTUnwrap(String(data: data, encoding: .utf8))
        let root = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])

        XCTAssertEqual(root["contains_credentials"] as? Bool, false)
        XCTAssertEqual(root["contains_subscription_urls"] as? Bool, false)
        XCTAssertFalse(text.contains("sensitive-user"))
        XCTAssertFalse(text.contains("sensitive-password"))
        XCTAssertFalse(text.contains("sensitive-node-key"))
        XCTAssertFalse(text.contains("sensitive-uuid"))
        XCTAssertFalse(text.contains("sensitive-token"))
        XCTAssertFalse(text.contains("nested-password"))
        XCTAssertFalse(text.contains("rule-user"))
        XCTAssertFalse(text.contains("rule-password"))
        XCTAssertFalse(text.contains("rule-path-secret"))
        XCTAssertFalse(text.contains("rule-query"))
        XCTAssertFalse(text.contains("probe-secret"))
        XCTAssertFalse(text.contains("rule-secret"))
        XCTAssertFalse(text.contains("health-secret"))
        XCTAssertFalse(text.contains("geo-secret"))

        let imported = try MobileConfigurationService.importProfile(from: data)
        XCTAssertEqual(imported.lines[1].vpnServer, "gateway.example.com")
        XCTAssertEqual(imported.lines[1].vpnUsername, "")
        XCTAssertEqual(imported.lines[1].vpnPassword, "")
        XCTAssertEqual(imported.subscriptions[0].url, "")
        XCTAssertEqual(imported.subscriptions[0].lines[0].ssPassword, "")
        XCTAssertEqual(imported.subscriptions[0].testURL, "")
        XCTAssertEqual(imported.subscriptions[0].geoIPRuleSetURLTemplate, "")
        XCTAssertEqual(imported.subscriptions[0].proxyGroups[0].url, "")
        XCTAssertTrue(imported.subscriptions[0].rules.isEmpty)
        let remotePolicy = try XCTUnwrap(
            imported.ruleSets.first { $0.id == "remote-policy" }
        )
        XCTAssertEqual(remotePolicy.url, "")
        XCTAssertFalse(remotePolicy.enabled)
    }

    func testImportAcceptsRawProfileAndKeepsStructure() throws {
        var profile = Profile.bootstrap()
        profile.scenarios = [Scenario(id: "scenario-1", name: "Scenario", defaultLineID: "direct")]
        profile.activeScenarioID = "scenario-1"
        let data = try JSONEncoder().encode(profile)

        let imported = try MobileConfigurationService.importProfile(from: data)

        XCTAssertEqual(imported.lines.count, profile.lines.count)
        XCTAssertEqual(imported.ruleSets.count, profile.ruleSets.count)
        XCTAssertEqual(imported.scenarios.first?.id, "scenario-1")
        XCTAssertEqual(imported.activeScenarioID, "scenario-1")
    }

    func testImportRejectsMissingStructure() throws {
        let data = try JSONSerialization.data(withJSONObject: [:])

        XCTAssertThrowsError(try MobileConfigurationService.importProfile(from: data)) { error in
            XCTAssertEqual(error as? MobileConfigurationError, .missingField("lines"))
        }
    }

    func testImportRejectsDuplicateIdentifiers() throws {
        var profile = Profile.bootstrap()
        profile.lines.append(profile.lines[0])
        let data = try JSONEncoder().encode(profile)

        XCTAssertThrowsError(try MobileConfigurationService.importProfile(from: data)) { error in
            XCTAssertEqual(error as? MobileConfigurationError, .duplicateIdentifier("line"))
        }
    }

    func testImportRejectsDanglingActiveScenario() throws {
        var profile = Profile.bootstrap()
        profile.activeScenarioID = "missing-scenario"
        let data = try JSONEncoder().encode(profile)

        XCTAssertThrowsError(try MobileConfigurationService.importProfile(from: data)) { error in
            XCTAssertEqual(error as? MobileConfigurationError, .invalidActiveScenario)
        }
    }

    func testImportRejectsAmbiguousBindingTarget() throws {
        var profile = Profile.bootstrap()
        profile.scenarios = [
            Scenario(
                id: "scenario-1",
                name: "Scenario",
                bindings: [
                    RuleBinding(ruleSetID: "internal", lineID: "direct", subscriptionID: "sub-1")
                ],
                defaultLineID: "direct"
            ),
        ]
        profile.subscriptions = [
            Subscription(id: "sub-1", name: "Subscription", url: "https://example.com/sub")
        ]
        profile.activeScenarioID = "scenario-1"
        let data = try JSONEncoder().encode(profile)

        XCTAssertThrowsError(try MobileConfigurationService.importProfile(from: data)) { error in
            XCTAssertEqual(error as? MobileConfigurationError, .invalidReference("binding.target"))
        }
    }

    func testImportRejectsOversizedFile() {
        let data = Data(repeating: 0x20, count: MobileConfigurationService.maxImportBytes + 1)

        XCTAssertThrowsError(try MobileConfigurationService.importProfile(from: data)) { error in
            XCTAssertEqual(error as? MobileConfigurationError, .fileTooLarge)
        }
    }

    func testImportKeepsValidSubscriptionSelections() throws {
        var profile = Profile.bootstrap()
        profile.subscriptions = [Subscription(
            id: "sub-1",
            name: "Subscription",
            url: "",
            strategy: "selector",
            lines: [
                Line(
                    id: "node-1",
                    name: "Node One",
                    type: "shadowsocks",
                    ssServer: "node.example.com",
                    ssPassword: "secret"
                ),
            ],
            proxyGroups: [SubProxyGroup(
                name: "Manual",
                type: "select",
                proxies: ["Node One"],
                selected: "Node One"
            )],
            selected: "Node One"
        )]

        let imported = try MobileConfigurationService.importProfile(from: JSONEncoder().encode(profile))

        XCTAssertEqual(imported.subscriptions[0].selected, "Node One")
        XCTAssertEqual(imported.subscriptions[0].proxyGroups[0].selected, "Node One")
    }

    func testImportRejectsDanglingSubscriptionSelections() throws {
        var profile = Profile.bootstrap()
        profile.subscriptions = [Subscription(
            id: "sub-1",
            name: "Subscription",
            url: "",
            strategy: "selector",
            lines: [Line(id: "node-1", name: "Node One", type: "shadowsocks")],
            selected: "Missing Node"
        )]

        XCTAssertThrowsError(
            try MobileConfigurationService.importProfile(from: JSONEncoder().encode(profile))
        ) { error in
            XCTAssertEqual(error as? MobileConfigurationError, .invalidReference("subscription.selected"))
        }
    }

    func testDiagnosticsContainsRequiredFieldsAndRedactsSensitiveValues() {
        var profile = Profile.bootstrap()
        profile.lines[1].vpnServer = "private.gateway.example.com"
        profile.lines[1].vpnUsername = "private-user"
        profile.lines[1].vpnPassword = "private-password"
        profile.subscriptions = [
            Subscription(
                id: "sub-1",
                name: "Subscription",
                url: "https://subscription.example.com/list?token=private-token"
            ),
        ]
        let lastError = "private-user private-password private.gateway.example.com "
            + "https://subscription.example.com/list?token=private-token "
            + "https://unrelated.example.com/path VPN disconnected"

        let report = MobileDiagnosticsService.report(
            version: "1.2.3 (45)",
            status: "Not connected",
            systemProfileInstalled: true,
            profile: profile,
            lastError: lastError,
            dataPathSummary: "Direct: 203.0.113.1; AnyConnect: 198.51.100.2",
            isChinese: false
        )

        XCTAssertTrue(report.contains("Version: 1.2.3 (45)"))
        XCTAssertTrue(report.contains("Status: Not connected"))
        XCTAssertTrue(report.contains("System profile: Installed"))
        XCTAssertTrue(report.contains("Object counts: lines 3, rules 3, scenarios 0, subscriptions 1"))
        XCTAssertTrue(report.contains("Egress probe: Direct: 203.0.113.1; AnyConnect: 198.51.100.2"))
        XCTAssertTrue(report.contains("Last error:"))
        XCTAssertFalse(report.contains("private-user"))
        XCTAssertFalse(report.contains("private-password"))
        XCTAssertFalse(report.contains("private.gateway.example.com"))
        XCTAssertFalse(report.contains("private-token"))
        XCTAssertFalse(report.contains("unrelated.example.com"))
        XCTAssertFalse(report.lowercased().contains("vpn"))
    }

    func testEngineRuntimeDiagnosticFormatterAndReportRemainBoundedAndRedacted() {
        let engine: [String: Any] = [
            "default_interface_name": "pdp_ip0",
            "default_interface_type": "cellular",
            "default_interface_ipv4": true,
            "default_interface_ipv6": true,
            "selected_stack": "gvisor",
            "tun_name": "utun4",
            "handshake_completed": true,
            "tun_in_packets": 1200,
            "tun_out_packets": 1180,
            "bridge": [
                "up_packets": 320,
                "down_packets": 310,
            ],
            "anyconnect_outbound": [
                "tcp_dial_errors": 1,
                "udp_dial_errors": 0,
                "ipv6_tcp_rejected": 2,
                "ipv6_udp_rejected": 0,
                "dns_resolve_errors": 0,
            ],
            "underlay_dns": [
                "queries": 85,
                "errors": 1,
                "timeouts": 1,
                "suppressed_aaaa": 0,
            ],
            "enterprise_dns": [
                "queries": 14,
                "errors": 2,
                "timeouts": 1,
                "aux_errors": 1,
            ],
            "rule_set_refresh": [
                "succeeded": 2,
                "failed": 0,
            ],
        ]

        let compact = EngineRuntimeDiagnosticFormatter.compactSummary(from: engine)
        XCTAssertEqual(
            compact,
            "if=pdp_ip0(cellular,v4+v6) flow=1200/1180 br=320/310 ac_err=1/0 ac_v6rej=2/0 dns_u=85/e1/t1/s0 dns_ac=14/e2/t1/a1 rs=2/0"
        )
        XCTAssertFalse(compact?.lowercased().contains("vpn") ?? true)

        let snapshot: [String: Any] = [
            "stage": "engine_started",
            "default_interface_name": "pdp_ip0",
            "engine": engine,
        ]
        let summary = TunnelDiagnosticFormatter.summary(snapshot)
        XCTAssertNotNil(summary)
        XCTAssertTrue(summary?.contains("if=pdp_ip0(cellular,v4+v6)") == true)
        XCTAssertTrue(summary?.contains("ac_v6rej=2/0") == true)
        XCTAssertTrue(summary?.contains("dns_u=85/e1/t1/s0") == true)
        XCTAssertTrue(summary?.contains("dns_ac=14/e2/t1/a1") == true)
        XCTAssertTrue(summary?.contains("rs=2/0") == true)

        let report = MobileDiagnosticsService.report(
            version: "1.2.3 (45)",
            status: "Connected",
            systemProfileInstalled: true,
            profile: Profile.bootstrap(),
            lastError: nil,
            dataPathSummary: nil,
            runtimeSummary: summary,
            isChinese: false
        )
        XCTAssertTrue(report.contains("Runtime stats: "))
        XCTAssertTrue(report.contains("if=pdp_ip0(cellular,v4+v6)"))
        XCTAssertTrue(report.contains("ac_v6rej=2/0"))
        XCTAssertFalse(report.lowercased().contains("vpn"))

        let wifiEngine: [String: Any] = [
            "default_interface_name": "en0",
            "default_interface_type": "wifi",
            "default_interface_ipv4": true,
            "default_interface_ipv6": false,
            "underlay_dns": [
                "queries": 10,
                "errors": 0,
                "timeouts": 0,
                "suppressed_aaaa": 5,
            ],
        ]
        XCTAssertEqual(
            EngineRuntimeDiagnosticFormatter.interfaceDescriptor(from: wifiEngine),
            "if=en0(wifi,v4)"
        )
        XCTAssertTrue(
            EngineRuntimeDiagnosticFormatter.compactSummary(from: wifiEngine)?
                .contains("dns_u=10/e0/t0/s5") == true
        )
    }

    func testDecodeRuleSetRefreshRequestsParsesBoundedJSONArray() {
        let valid = """
        [
          {"rule_set_id":"cn-domains","url":"https://rules.example/cn.srs","local_path":"/tmp/xdial-rule-sets/a.srs","input_format":"binary","stored_format":"binary","outbound_tag":"direct","resolver_tag":"xdial-direct-dns","active_paths":["/tmp/xdial-rule-sets/a.srs","/tmp/xdial-rule-sets/b.srs"]},
          {"rule_set_id":"cn-ips","url":"https://rules.example/ip.srs","local_path":"/tmp/xdial-rule-sets/b.srs","input_format":"binary","stored_format":"binary","outbound_tag":"direct","resolver_tag":"xdial-direct-dns"}
        ]
        """
        let decoded = OnDemandStartEnvelope.decodeRuleSetRefreshRequests(valid)
        XCTAssertEqual(decoded.count, 2)
        XCTAssertTrue(decoded[0].contains("cn-domains"))
        XCTAssertTrue(decoded[1].contains("cn-ips"))
        XCTAssertTrue(decoded[1].contains("active_paths"))

        XCTAssertTrue(OnDemandStartEnvelope.decodeRuleSetRefreshRequests(nil).isEmpty)
        XCTAssertTrue(OnDemandStartEnvelope.decodeRuleSetRefreshRequests("").isEmpty)
        XCTAssertTrue(OnDemandStartEnvelope.decodeRuleSetRefreshRequests("not-json").isEmpty)
        XCTAssertTrue(OnDemandStartEnvelope.decodeRuleSetRefreshRequests("[]").isEmpty)

        // All items within the envelope byte budget are preserved without silent truncation.
        let many = (0..<40).map { index in
            """
            {"rule_set_id":"rule-\(index)","url":"https://rules.example/\(index).srs","local_path":"/tmp/r/\(index).srs","input_format":"binary","stored_format":"binary","outbound_tag":"direct","resolver_tag":"xdial-direct-dns"}
            """
        }.joined(separator: ",")
        XCTAssertEqual(OnDemandStartEnvelope.decodeRuleSetRefreshRequests("[\(many)]").count, 40)
    }

    func testMobileSeedSupportsFetchLineIDAndFetchLineHistoryUpgrade() throws {
        let seedJSON = """
        {
          "format": "xdial-mobile-seed",
          "schema_version": 1,
          "revision": 9,
          "rule_set_fetch_line_history": {
            "china-domains": ["direct"]
          },
          "profile": {
            "lines": [
              {"id": "direct", "name": "直连", "type": "direct", "enabled": true},
              {"id": "corp-vpn", "name": "公司 VPN", "type": "vpn", "enabled": true, "vpn_server": "vpn.example.com:8443"}
            ],
            "rule_sets": [
              {"id": "china-domains", "name": "国内网站", "type": "url", "enabled": true, "url": "https://rules.example/cn.srs", "format": "srs", "fetch_line_id": "corp-vpn", "domains": [], "cidrs": []}
            ],
            "subscriptions": [],
            "scenarios": [
              {"id": "domestic", "name": "国内", "default_line_id": "corp-vpn", "bindings": [{"rule_set_id": "china-domains", "line_id": "direct"}]}
            ],
            "active_scenario_id": "domestic"
          }
        }
        """
        let decoded = try MobileSeed.decode(Data(seedJSON.utf8))
        XCTAssertEqual(decoded.profileSeed.profile.ruleSets.first { $0.id == "china-domains" }?.fetchLineID, "corp-vpn")
        XCTAssertEqual(decoded.profileSeed.ruleSetFetchLineHistory, ["china-domains": ["direct"]])

        // Untouched existing profile upgrades fetch_line_id and remaps to reused VPN line ID.
        var existing = Profile()
        existing.lines = [
            Line(id: "direct", name: "直连", type: "direct"),
            Line(id: "saved-vpn", name: "旧公司 VPN", type: "vpn", vpnServer: "vpn.example.com:8443"),
            Line(id: "other", name: "其他", type: "trojan", trojanServer: "t.example.com", trojanPort: 443),
        ]
        existing.ruleSets = [
            RuleSet(id: "china-domains", name: "国内网站", type: "url", url: "https://rules.example/cn.srs", format: "srs", fetchLineID: "direct"),
        ]
        existing.scenarios = [
            Scenario(id: "domestic", name: "中国内地", bindings: [RuleBinding(ruleSetID: "china-domains", lineID: "direct")], defaultLineID: "saved-vpn"),
        ]
        existing.activeScenarioID = "domestic"
        existing.adding(
            seed: decoded.profileSeed.profile,
            ruleSetHistory: decoded.profileSeed.ruleSetHistory,
            ruleSetFetchLineHistory: decoded.profileSeed.ruleSetFetchLineHistory,
            scenarioHistory: decoded.profileSeed.scenarioHistory
        )
        XCTAssertEqual(existing.ruleSets.first { $0.id == "china-domains" }?.fetchLineID, "saved-vpn")

        // User-customized fetch_line_id is preserved.
        var customized = existing
        let idx = try XCTUnwrap(customized.ruleSets.firstIndex { $0.id == "china-domains" })
        customized.ruleSets[idx].fetchLineID = "other"
        customized.adding(
            seed: decoded.profileSeed.profile,
            ruleSetHistory: decoded.profileSeed.ruleSetHistory,
            ruleSetFetchLineHistory: decoded.profileSeed.ruleSetFetchLineHistory,
            scenarioHistory: decoded.profileSeed.scenarioHistory
        )
        XCTAssertEqual(customized.ruleSets.first { $0.id == "china-domains" }?.fetchLineID, "other")

        // Newly added URL rule remaps fetch_line_id to reused VPN line ID.
        var missingRule = Profile()
        missingRule.lines = [
            Line(id: "direct", name: "直连", type: "direct"),
            Line(id: "saved-vpn", name: "旧公司 VPN", type: "vpn", vpnServer: "vpn.example.com:8443"),
        ]
        missingRule.adding(
            seed: decoded.profileSeed.profile,
            ruleSetHistory: decoded.profileSeed.ruleSetHistory,
            ruleSetFetchLineHistory: decoded.profileSeed.ruleSetFetchLineHistory,
            scenarioHistory: decoded.profileSeed.scenarioHistory
        )
        XCTAssertEqual(missingRule.ruleSets.first { $0.id == "china-domains" }?.fetchLineID, "saved-vpn")

        // Invalid fetch_line_id and invalid rule_set_fetch_line_history are rejected.
        let badFetch = seedJSON.replacingOccurrences(of: #""fetch_line_id": "corp-vpn""#, with: #""fetch_line_id": "missing""#)
        XCTAssertThrowsError(try MobileSeed.decode(Data(badFetch.utf8)))
        let originalHistory = """
          "rule_set_fetch_line_history": {
            "china-domains": ["direct"]
          }
        """
        for badHistory in [
            #""rule_set_fetch_line_history": {"china-domains": ["missing"]}"#,
            #""rule_set_fetch_line_history": {"unknown": ["direct"]}"#,
            #""rule_set_fetch_line_history": {"china-domains": [null]}"#,
        ] {
            let mutated = seedJSON.replacingOccurrences(of: originalHistory, with: badHistory)
            XCTAssertNotEqual(mutated, seedJSON)
            XCTAssertThrowsError(try MobileSeed.decode(Data(mutated.utf8)), badHistory)
        }
    }

    func testSystemOnDemandStatusTextDistinguishesDisconnectedPendingFromActivePending() {
        XCTAssertEqual(
            MobileDiagnosticsService.systemOnDemandStatusText(state: .pending, tunnelActiveOrBusy: false, isChinese: true),
            "已开启（连接后生效）"
        )
        XCTAssertEqual(
            MobileDiagnosticsService.systemOnDemandStatusText(state: .pending, tunnelActiveOrBusy: false, isChinese: false),
            "On (active once connected)"
        )
        XCTAssertEqual(
            MobileDiagnosticsService.systemOnDemandStatusText(state: .pending, tunnelActiveOrBusy: true, isChinese: true),
            "等待系统接管"
        )
        XCTAssertEqual(
            MobileDiagnosticsService.systemOnDemandStatusText(state: .pending, tunnelActiveOrBusy: true, isChinese: false),
            "Waiting for system reconnect"
        )
        XCTAssertEqual(
            MobileDiagnosticsService.systemOnDemandStatusText(state: .active, tunnelActiveOrBusy: false, isChinese: true),
            "系统已启用"
        )
        XCTAssertEqual(
            MobileDiagnosticsService.systemOnDemandStatusText(state: .disabled, tunnelActiveOrBusy: false, isChinese: true),
            "未启用"
        )
    }
}
