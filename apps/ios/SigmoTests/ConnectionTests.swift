import XCTest
@testable import Sigmo

@MainActor
final class ConnectionTests: XCTestCase {
    private let profileID = "se-a:8986000000000000001"

    func testInvalidatedReadCannotReleaseTheWriteConfirmation() {
        let reads = ConnectionReadState()
        let old = reads.begin(showLoading: true)
        reads.invalidate()
        let confirmation = reads.begin(showLoading: true)
        reads.finish(old)
        XCTAssertFalse(reads.owns(old))
        XCTAssertTrue(reads.owns(confirmation))
        XCTAssertTrue(reads.loading)
        reads.finish(confirmation)
        XCTAssertFalse(reads.inFlight)
        XCTAssertFalse(reads.loading)
    }

    func testWiFiProxyPasteParsesSupportedAddresses() {
        let inputs: [(String, WiFiProxyAddress)] = [
            (" SOCKS5H://u%40ser:p:%2F%E6%B5%8B@[2001:db8::1]:1081\n",
             .init(host: "2001:db8::1", port: 1081, username: "u@ser", password: "p:/测")),
            ("socks5://192.0.2.1", .init(host: "192.0.2.1", port: 1080, username: "", password: "")),
            ("socks5://xn--bcher-kva.example/", .init(host: "xn--bcher-kva.example", port: 1080, username: "", password: "")),
            ("proxy.test:9000", .init(host: "proxy.test", port: 9000, username: "", password: "")),
            ("[2001:db8::2]:9000", .init(host: "2001:db8::2", port: 9000, username: "", password: ""))
        ]
        for (input, address) in inputs {
            XCTAssertEqual(WiFiProxyPaste(input), .address(address))
        }
    }

    func testWiFiProxyPasteDistinguishesInvalidAddressesFromPlainHosts() {
        let invalid = [
            "http://other:secret@proxy.test:1080", "socks5://user@proxy.test", "socks5://user:%GG@proxy.test",
            "socks5://[2001:::1]:1080", "socks5://proxy.test/path", "socks5://proxy.test:",
            "socks5://proxy.test:999999999999999999999", "socks5:/user:secret@proxy.test",
            "proxy.test:1080:8080", "proxy.test:65536", "socks5://user:line%0Aend@proxy.test",
            "socks5://user:\(String(repeating: "%E5%AF%86", count: 86))@proxy.test"
        ]
        for input in invalid {
            XCTAssertEqual(WiFiProxyPaste(input), .invalid)
        }
        for input in ["proxy.test", "192.0.2.1", "2001:db8::1", "fe80::1%eth0"] {
            XCTAssertEqual(WiFiProxyPaste(input), .text)
        }
    }

    private func make(_ server: DetailFixtureServer, host: String = "connections.example") async throws -> ModemDetailState {
        let configuration = BackendConfiguration(name: host, address: try BackendAddress.normalize("https://\(host)/prefix"))
        let session = BackendSession(configuration: configuration, credentials: MemoryCredentials().store,
                                     api: BackendAPI(configuration: configuration, transport: { try await server.respond($0) }))
        await session.refresh(force: true)
        let detail = ModemDetailState(session: session, modemID: "device-1")
        await detail.load()
        if detail.esim { XCTAssertTrue(detail.isActiveProfile(profileID)) }
        return detail
    }

    private func writes(_ server: DetailFixtureServer, suffix: String) async -> [URLRequest] {
        await server.allRequests().filter { $0.httpMethod != "GET" && $0.url?.path.hasSuffix(suffix) == true }
    }

    private func wait(_ predicate: @MainActor () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(3))
        while !predicate(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(5)) }
        XCTAssertTrue(predicate(), "The pending connection did not settle")
    }

    func testConnectionWritesReadOnlyTheirSettingsAndOneModemSnapshot() async throws {
        for kind in ["internet", "network", "wifi", "volte"] {
            let server = DetailFixtureServer()
            let detail = try await make(server)
            let internet = InternetState(detail: detail, profileID: profileID)
            let network = NetworkSelectionState(detail: detail, profileID: profileID)
            let wifi = WiFiCallingState(detail: detail, profileID: profileID)
            let volte = VoLTEState(detail: detail, profileID: profileID)
            await internet.load()
            await network.load()
            await network.setAutomatic(false)
            await wifi.load()
            await volte.load()
            let before = await server.allRequests().count
            switch kind {
            case "internet": await internet.setConnected(false)
            case "network": await network.select(try XCTUnwrap(network.networks.last))
            case "wifi": await wifi.setEnabled(true)
            default: await volte.setEnabled(false)
            }
            let requests = await server.allRequests().dropFirst(before)
            let reads = requests.filter { $0.httpMethod == "GET" }
            XCTAssertEqual(reads.count, 2, kind)
            XCTAssertEqual(reads.filter { $0.url?.path.hasSuffix("/modems/device-1") == true }.count, 1, kind)
            XCTAssertFalse(reads.contains { $0.url?.path.hasSuffix("/secure-elements") == true || $0.url?.path.hasSuffix("/esim-profiles") == true }, kind)
            XCTAssertTrue(detail.isActiveProfile(profileID), "Connection readback must retain unchanged profile inventory")
            XCTAssertNil(internet.failure)
            XCTAssertNil(network.failure)
            XCTAssertNil(wifi.failure)
            XCTAssertNil(volte.failure)
        }
    }

    func testWiFiObservationPresentsSetupAfterDelayedConnection() async throws {
        var fixture = ConnectionFixture()
        fixture.wifiRequiresSetup = true
        fixture.wifiPendingReads = 2
        let server = DetailFixtureServer(initialConnection: fixture)
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        await state.setEnabled(true)
        XCTAssertEqual(state.settings?.state, "connecting")
        XCTAssertNil(state.websheet)
        let observer = Task { await state.observePending(interval: .milliseconds(5)) }
        defer { observer.cancel() }
        try await wait { state.websheet != nil }
        XCTAssertTrue(state.setupRequired)
        XCTAssertNil(state.failure)
        let changes = await writes(server, suffix: "/wifi-calling/settings")
        XCTAssertEqual(changes.count, 1)
        observer.cancel()
        await observer.value
    }

    func testVoLTEObservationSettlesWithoutRepeatingWritesOrPollingIdleState() async throws {
        var fixture = ConnectionFixture()
        fixture.volte.enabled = false
        fixture.volte.connected = false
        fixture.volte.state = "disconnected"
        fixture.voltePendingReads = 2
        let server = DetailFixtureServer(initialConnection: fixture)
        let detail = try await make(server)
        let state = VoLTEState(detail: detail, profileID: profileID)
        await state.load()
        await state.setEnabled(true)
        XCTAssertEqual(state.settings?.state, "connecting")
        let observer = Task { await state.observePending(interval: .milliseconds(5)) }
        defer { observer.cancel() }
        try await wait { state.settings?.connected == true && !state.loading }
        let settled = await server.allRequests().count
        try await Task.sleep(for: .milliseconds(30))
        let after = await server.allRequests().count
        XCTAssertEqual(after, settled)
        let changes = await writes(server, suffix: "/volte/settings")
        XCTAssertEqual(changes.count, 1)
        observer.cancel()
        await observer.value
    }

    func testIMSObservationPausesInBackgroundAndStopsAfterCancellation() async throws {
        var fixture = ConnectionFixture()
        fixture.wifi.enabled = true
        fixture.wifi.state = "connecting"
        fixture.wifiPendingReads = 100
        let server = DetailFixtureServer(initialConnection: fixture)
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        detail.session.foreground = false
        let before = await server.allRequests().count
        await state.observePending(interval: .milliseconds(5))
        let background = await server.allRequests().count
        XCTAssertEqual(background, before)
        detail.session.foreground = true
        let observer = Task { await state.observePending(interval: .milliseconds(5)) }
        try await Task.sleep(for: .milliseconds(30))
        observer.cancel()
        await observer.value
        let cancelled = await server.allRequests().count
        try await Task.sleep(for: .milliseconds(30))
        let after = await server.allRequests().count
        XCTAssertGreaterThan(cancelled, background)
        XCTAssertEqual(after, cancelled)
    }

    func testIMSObservationAndManualRefreshDoNotDuplicateASlowRead() async throws {
        for useWiFi in [true, false] {
            var fixture = ConnectionFixture()
            fixture.wifi.enabled = true
            fixture.wifi.state = "connecting"
            fixture.wifiPendingReads = 100
            fixture.volte.connected = false
            fixture.volte.state = "connecting"
            fixture.voltePendingReads = 100
            let server = DetailFixtureServer(initialConnection: fixture)
            let detail = try await make(server)
            let wifi = WiFiCallingState(detail: detail, profileID: profileID)
            let volte = VoLTEState(detail: detail, profileID: profileID)
            let suffix = useWiFi ? "/wifi-calling/settings" : "/volte/settings"
            let reload: @MainActor () async -> Void = {
                if useWiFi { await wifi.reload() } else { await volte.reload() }
            }
            await reload()
            let before = await server.allRequests().count
            await server.holdNext(suffix)
            let refresh = Task { await reload() }
            await server.waitForHeldRequest()
            let observer = Task {
                if useWiFi { await wifi.observePending(interval: .milliseconds(5)) }
                else { await volte.observePending(interval: .milliseconds(5)) }
            }
            await reload()
            await reload()
            try await Task.sleep(for: .milliseconds(50))
            let pending = await server.allRequests().dropFirst(before)
            XCTAssertEqual(pending.filter { $0.url?.path.hasSuffix(suffix) == true }.count, 1, suffix)
            XCTAssertEqual(pending.filter { $0.url?.path.hasSuffix("/modems/device-1") == true }.count, 1, suffix)
            observer.cancel()
            await observer.value
            refresh.cancel()
            await server.release()
            await refresh.value

            let afterCancellation = await server.allRequests().count
            await reload()
            let resumed = await server.allRequests().dropFirst(afterCancellation)
            XCTAssertEqual(resumed.filter { $0.url?.path.hasSuffix(suffix) == true }.count, 1,
                           "Cancellation must release the in-flight read marker")
            XCTAssertNil(useWiFi ? wifi.failure : volte.failure)
        }
    }

    func testWiFiWriteReconcilesWhileAnOlderReadIsHeld() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        await server.holdNext("/wifi-calling/settings")
        let oldRead = Task { await state.reload() }
        await server.waitForHeldRequest()
        await state.setEnabled(true)
        XCTAssertEqual(state.settings?.enabled, true)
        XCTAssertEqual(state.settings?.connected, true)
        await server.release()
        await oldRead.value
        XCTAssertEqual(state.settings?.enabled, true)
        XCTAssertEqual(state.settings?.connected, true)
        XCTAssertNil(state.failure)
        let requests = await writes(server, suffix: "/wifi-calling/settings")
        XCTAssertEqual(requests.count, 1)
    }

    func testEarlierWiFiReloadCannotClearDisconnectFailure() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        await state.setEnabled(true)
        await server.holdNext("/wifi-calling/settings")
        let oldRead = Task { await state.reload() }
        await server.waitForHeldRequest()

        await server.setStatus("/wifi-calling/sessions/current", 503)
        await state.disconnect()
        XCTAssertNil(state.loadFailure)
        XCTAssertEqual(state.failure?.status, 503)
        await server.release()
        await oldRead.value
        XCTAssertEqual(state.failure?.status, 503)
    }

    func testPhysicalSIMConnectionsAndSlotChange() async throws {
        let server = DetailFixtureServer(physical: true)
        let detail = try await make(server)
        let network = NetworkSelectionState(detail: detail, profileID: nil)
        let internet = InternetState(detail: detail, profileID: nil)
        let wifi = WiFiCallingState(detail: detail, profileID: nil)
        let volte = VoLTEState(detail: detail, profileID: nil)
        await network.load()
        await internet.load()
        await wifi.load()
        await volte.load()
        XCTAssertTrue(network.canChange)
        XCTAssertTrue(internet.canChange)
        XCTAssertTrue(wifi.canChange)
        XCTAssertTrue(volte.canChange)

        await network.setAutomatic(false)
        await network.select(try XCTUnwrap(network.networks.last))
        await internet.setConnected(false)
        await wifi.setEnabled(true)
        await volte.setEnabled(false)
        XCTAssertEqual(network.registration?.operatorCode, "23410")
        XCTAssertFalse(internet.connected)
        XCTAssertEqual(wifi.settings?.enabled, true)
        XCTAssertEqual(volte.settings?.enabled, false)
        XCTAssertNil(network.failure)
        XCTAssertNil(internet.failure)
        XCTAssertNil(wifi.failure)
        XCTAssertNil(volte.failure)

        let switched = await detail.switchSlot(2)
        XCTAssertTrue(switched)
        let before = await server.allRequests().count
        await network.setAutomatic(true)
        await internet.setConnected(true)
        await wifi.setEnabled(false)
        await volte.setEnabled(true)
        let after = await server.allRequests().count
        XCTAssertEqual(after, before, "Retained pages must not write to the replacement SIM")
        await network.load()
        await internet.load()
        await wifi.load()
        await volte.load()
        XCTAssertFalse(internet.scope.available)
        XCTAssertNil(network.registration)
        XCTAssertNil(internet.connection)
        XCTAssertNil(wifi.settings)
        XCTAssertNil(volte.settings)
        XCTAssertTrue(ProfileConnectionScope(detail: detail, profileID: nil).available)
    }

    func testConnectionScopeRequiresMatchingSIMKindAndCapabilities() async throws {
        for physical in [false, true] {
            let server = DetailFixtureServer(physical: physical)
            await server.setCapabilities([])
            let detail = try await make(server)
            for (id, available) in [(Optional<String>.none, physical), (Optional(profileID), !physical),
                                    (Optional("se-a:8986000000000000002"), false)] {
                XCTAssertEqual(ProfileConnectionScope(detail: detail, profileID: id).available, available)
                for capability in ["wifiCalling", "volte"] {
                    XCTAssertFalse(ProfileConnectionScope(detail: detail, profileID: id, capability: capability).available)
                }
            }
        }
    }

    func testReadFailureAlertsPreserveUnavailableControlsAfterDismissal() async throws {
        let detail = try await make(DetailFixtureServer(scenario: .connectionReadFailure))
        let internet = InternetState(detail: detail, profileID: profileID)
        await internet.reload()
        XCTAssertEqual(internet.failure?.status, 503)
        internet.failure = nil
        XCTAssertNotNil(internet.loadFailure)
        XCTAssertFalse(internet.canChange)

        let network = NetworkSelectionState(detail: detail, profileID: profileID)
        await network.reload()
        XCTAssertEqual(network.failure?.status, 503)
        network.failure = nil
        XCTAssertNotNil(network.loadFailure)
        XCTAssertFalse(network.canChange)

        let wifi = WiFiCallingState(detail: detail, profileID: profileID)
        await wifi.reload()
        XCTAssertEqual(wifi.failure?.status, 503)
        wifi.failure = nil
        XCTAssertNotNil(wifi.loadFailure)
        XCTAssertFalse(wifi.canChange)

        let volte = VoLTEState(detail: detail, profileID: profileID)
        await volte.reload()
        XCTAssertEqual(volte.failure?.status, 503)
        volte.failure = nil
        XCTAssertNotNil(volte.loadFailure)
        XCTAssertFalse(volte.canChange)
    }

    func testManualSelectionCommitsOnlyAfterChoosingAnOperator() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = NetworkSelectionState(detail: detail, profileID: profileID)
        await state.load()
        XCTAssertFalse(state.manual)
        await state.setAutomatic(false)
        XCTAssertTrue(state.manual)
        XCTAssertEqual(state.registration?.mode, "automatic")
        XCTAssertEqual(state.networks.count, 2)
        XCTAssertEqual(state.networks.last?.accessTechnologies, ["LTE", "5G SA"])
        await state.reload()
        XCTAssertTrue(state.manual)
        XCTAssertEqual(state.registration?.mode, "automatic")
        XCTAssertEqual(state.networks.count, 2)
        let pendingWrites = await writes(server, suffix: "/network-settings/registration")
        XCTAssertTrue(pendingWrites.isEmpty)
        state.leave()
        await state.load()
        XCTAssertFalse(state.manual)

        await state.setAutomatic(false)
        await state.select(try XCTUnwrap(state.networks.last))
        XCTAssertEqual(state.registration?.operatorCode, "23410")
        XCTAssertEqual(detail.modem?.networkSelectionName, "Travel Mobile")
        await state.setAutomatic(true)
        XCTAssertFalse(state.manual)
        let requests = await writes(server, suffix: "/network-settings/registration")
        XCTAssertEqual(requests.count, 2)
        XCTAssertTrue(requests.allSatisfy { $0.timeoutInterval == 600 })
        let payload = try JSONDecoder().decode(NetworkRegistration.self, from: XCTUnwrap(requests.last?.httpBody))
        XCTAssertEqual(payload.mode, "automatic")
        XCTAssertNil(payload.operatorCode)
    }

    func testSavedManualModeAndAsynchronousScan() async throws {
        let server = DetailFixtureServer()
        var fixture = ConnectionFixture()
        fixture.registration = .init(mode: "manual", operatorCode: "23410")
        fixture.scanPolls = 1
        await server.setConnectionFixture(fixture)
        let detail = try await make(server)
        // Bootstrap metadata uses the standard timeout. Only the following
        // modem registration and scan operations require the hardware timeout.
        let before = await server.allRequests().count
        let state = NetworkSelectionState(detail: detail, profileID: profileID)
        await state.load()
        XCTAssertTrue(state.manual)
        XCTAssertEqual(state.selectedOperator, "23410")
        await state.scan()
        XCTAssertEqual(state.networks.count, 2)
        let requests = await server.allRequests().dropFirst(before)
        XCTAssertTrue(requests.contains { $0.httpMethod == "GET" && $0.url?.path.hasSuffix("/network-scans/scan-1") == true })
        for request in requests {
            XCTAssertEqual(request.timeoutInterval, 600, request.url?.path ?? "")
        }
    }

    func testScanFailuresAndEmptyResultsPreserveRegistration() async throws {
        for outcome in ["failed", "canceled", "unexpected", "completed"] {
            let server = DetailFixtureServer()
            var fixture = ConnectionFixture()
            fixture.scanOutcome = outcome
            fixture.networks = []
            await server.setConnectionFixture(fixture)
            let detail = try await make(server)
            let state = NetworkSelectionState(detail: detail, profileID: profileID)
            await state.load()
            await state.setAutomatic(false)
            XCTAssertTrue(state.networks.isEmpty, outcome)
            XCTAssertEqual(state.scanFailure == nil, outcome == "completed", outcome)
            XCTAssertEqual(state.failure, state.scanFailure, outcome)
            XCTAssertEqual(state.registration?.mode, "automatic", outcome)
        }
    }

    func testLeavingManualSelectionDiscardsLateScanResults() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = NetworkSelectionState(detail: detail, profileID: profileID)
        await state.load()
        await server.holdNext("/network-scans")
        let scan = Task { await state.setAutomatic(false) }
        await server.waitForHeldRequest()
        state.leave()
        scan.cancel()
        await server.release()
        await scan.value
        XCTAssertFalse(state.scanning)
        XCTAssertFalse(state.manual)
        XCTAssertTrue(state.networks.isEmpty)
        let requests = await writes(server, suffix: "/network-settings/registration")
        XCTAssertTrue(requests.isEmpty)
        let fixture = await server.currentConnections()
        XCTAssertTrue(fixture.scanStarted)
    }

    func testRegistrationTimeoutReadsAppliedStateWithoutRepeatingWrite() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = NetworkSelectionState(detail: detail, profileID: profileID)
        await state.load()
        await state.setAutomatic(false)
        var fixture = await server.currentConnections()
        fixture.disconnectAfterWrite = true
        await server.setConnectionFixture(fixture)
        await state.select(try XCTUnwrap(state.networks.last))
        XCTAssertEqual(state.registration?.mode, "manual")
        XCTAssertEqual(state.registration?.operatorCode, "23410")
        XCTAssertNotNil(state.failure)
        let requests = await writes(server, suffix: "/network-settings/registration")
        XCTAssertEqual(requests.count, 1)
    }

    func testUnknownModeAndRegistrationFailureDoNotInventASelection() async throws {
        let server = DetailFixtureServer()
        var fixture = ConnectionFixture()
        fixture.registration = .init(mode: "new_mode", operatorCode: nil)
        await server.setConnectionFixture(fixture)
        let detail = try await make(server)
        let state = NetworkSelectionState(detail: detail, profileID: profileID)
        await state.load()
        XCTAssertNil(state.registration?.automatic)
        XCTAssertFalse(state.canChange)
        XCTAssertNotNil(state.loadFailure)
        fixture.registration = .init(mode: "automatic", operatorCode: nil)
        fixture.statuses["PUT /network-settings/registration"] = 503
        await server.setConnectionFixture(fixture)
        await state.load()
        await state.setAutomatic(false)
        await state.select(try XCTUnwrap(state.networks.last))
        XCTAssertEqual(state.registration?.mode, "automatic")
        XCTAssertEqual(state.failure?.status, 503)
    }

    func testNetworkSummaryDoesNotUseSIMBrandWhenUnregistered() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        var fixture = ConnectionFixture()
        fixture.registeredOperator = .init(name: "", code: "")
        for (state, key) in [("Searching", "modem.value.searching"), ("searching", "modem.value.searching"),
                             ("Idle", "connection.noService"), ("Denied", "connection.noService"),
                             ("Unknown", "common.unknown"), ("", "common.unknown"), ("future", "common.unknown")] {
            fixture.registrationState = state
            await server.setConnectionFixture(fixture)
            await detail.session.refreshModem(detail.modemID)
            XCTAssertNotEqual(detail.modem?.networkSelectionName, "Example Mobile", state)
            XCTAssertEqual(detail.modem?.networkSelectionName, detailText(key), state)
        }
    }

    func testNetworkSummaryUsesBackendRegistrationStatesAndOperator() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        var fixture = ConnectionFixture()
        for state in ["Home", "Roaming", "home", "roaming", "registered", "Unknown", ""] {
            fixture.registrationState = state
            fixture.registeredOperator = .init(name: "Travel Mobile", code: "23410")
            await server.setConnectionFixture(fixture)
            await detail.session.refreshModem(detail.modemID)
            XCTAssertEqual(detail.modem?.networkSelectionName, "Travel Mobile", state)
        }
        fixture.registeredOperator = .init(name: "  ", code: "23410")
        await server.setConnectionFixture(fixture)
        await detail.session.refreshModem(detail.modemID)
        XCTAssertEqual(detail.modem?.networkSelectionName, "23410")
    }

    func testOpeningDisconnectedInternetDoesNotRequireAnActiveSession() async throws {
        var fixture = ConnectionFixture()
        fixture.internet.connected = false
        let server = DetailFixtureServer(initialConnection: fixture)
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)

        await state.reload()

        XCTAssertEqual(state.connection?.status, "disconnected")
        XCTAssertNil(state.connection?.sessionID)
        XCTAssertNil(state.failure)
        XCTAssertTrue(state.canChange)
        XCTAssertTrue(state.canEditAPN)
        XCTAssertFalse(state.canRunSpeedTest)
        let requests = await server.allRequests()
        XCTAssertFalse(requests.contains { $0.url?.path.hasSuffix("/internet-connections/public") == true })
    }

    func testInternetDraftSurvivesReadsAndSubmitsCompletePreferences() async throws {
        let server = DetailFixtureServer()
        var fixture = ConnectionFixture()
        fixture.internet.connected = false
        await server.setConnectionFixture(fixture)
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        state.draft.apn = ""
        state.draft.apnUsername = " alice "
        state.draft.apnPassword = " secret with spaces "
        state.draft.apnAuth = "default"
        state.draft.ipType = "ipv6"
        state.customDNSText = "9.9.9.9"
        XCTAssertNil(state.commitDNSEdit())
        await state.updateOptions(.init(defaultRoute: true, proxyEnabled: false, alwaysOn: true))
        let draft = state.draft
        await state.load()
        XCTAssertEqual(state.draft, draft)
        XCTAssertEqual(state.customDNSServers, ["9.9.9.9"])
        let preferenceWrites = await writes(server, suffix: "/current/preferences")
        XCTAssertTrue(preferenceWrites.isEmpty)
        await state.setConnected(true)
        XCTAssertTrue(state.connected)
        XCTAssertFalse(state.canEditAPN)
        let requests = await writes(server, suffix: "/internet-connections")
        let request = try XCTUnwrap(requests.last)
        let sent = try JSONDecoder().decode(InternetPreferences.self, from: XCTUnwrap(request.httpBody))
        var expected = draft.submission
        expected.customDNS = ["9.9.9.9"]
        XCTAssertEqual(sent, expected)
        XCTAssertEqual(sent.apnPassword, " secret with spaces ")
        XCTAssertEqual(sent.apnAuth, "")
        XCTAssertEqual(request.timeoutInterval, 600)
        await state.setConnected(false)
        XCTAssertFalse(state.connected)
        XCTAssertEqual(state.draft.apnPassword, sent.apnPassword)
        XCTAssertTrue(state.draft.alwaysOn)
    }

    func testInternetRefreshRetriesBusyReadsWithoutAlertingOrLosingDraft() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        state.draft.apn = "draft.apn"
        let before = await server.allRequests().count
        var fixture = await server.currentConnections()
        fixture.busyInternetReads = ["/internet-connections/current": 2, "/internet-connections/public": 1]
        await server.setConnectionFixture(fixture)

        await state.reload()

        XCTAssertTrue(state.connected)
        XCTAssertTrue(state.canChange)
        XCTAssertEqual(state.draft.apn, "draft.apn")
        XCTAssertEqual(state.publicInfo?.ip, "203.0.113.1")
        XCTAssertNil(state.failure)
        XCTAssertNil(state.loadFailure)
        XCTAssertNil(state.publicFailure)
        let requests = await server.allRequests().dropFirst(before)
        XCTAssertEqual(requests.filter { $0.url?.path.hasSuffix("/internet-connections/current") == true }.count, 3)
        XCTAssertEqual(requests.filter { $0.url?.path.hasSuffix("/internet-connections/public") == true }.count, 2)
        XCTAssertTrue(requests.allSatisfy { $0.httpMethod == "GET" })
    }

    func testInternetBusyReadRetriesAreBounded() async throws {
        for resource in ["current", "public"] {
            let server = DetailFixtureServer()
            var fixture = ConnectionFixture()
            let suffix = "/internet-connections/" + resource
            fixture.busyInternetReads[suffix] = 10
            await server.setConnectionFixture(fixture)
            let api = BackendAPI(configuration: try testConfiguration()) { try await server.respond($0) }

            do {
                if resource == "current" { _ = try await api.detailInternet("device-1", token: nil) }
                else { _ = try await api.internetPublicInfo("device-1", token: nil) }
                XCTFail("Expected persistent contention to remain an error")
            } catch let failure as BackendFailure {
                XCTAssertEqual(failure.status, 409)
                XCTAssertEqual(failure.code, "internet_operation_in_progress")
            }
            let requests = await server.allRequests()
            XCTAssertEqual(requests.count, 5, resource)
            XCTAssertTrue(requests.allSatisfy { $0.httpMethod == "GET" && $0.url?.path.hasSuffix(suffix) == true })
        }
    }

    func testInternetRefreshDoesNotRetryUnrelatedFailures() async throws {
        for status in [409, 503] {
            let server = DetailFixtureServer()
            let detail = try await make(server)
            let state = InternetState(detail: detail, profileID: profileID)
            await state.load()
            let before = await server.allRequests().count
            var fixture = await server.currentConnections()
            fixture.statuses["GET /internet-connections/current"] = status
            await server.setConnectionFixture(fixture)

            await state.reload()

            XCTAssertEqual(state.failure?.status, status)
            XCTAssertFalse(state.canChange)
            XCTAssertFalse(state.loading)
            XCTAssertTrue(state.connected)
            let requests = await server.allRequests().dropFirst(before)
            XCTAssertEqual(requests.filter { $0.url?.path.hasSuffix("/internet-connections/current") == true }.count, 1)
        }
    }

    func testCancelingInternetBusyReadStopsRetries() async throws {
        let server = DetailFixtureServer()
        var fixture = ConnectionFixture()
        fixture.busyInternetReads["/internet-connections/current"] = 10
        await server.setConnectionFixture(fixture)
        let receivedBusy = expectation(description: "received busy response")
        let api = BackendAPI(configuration: try testConfiguration()) { request in
            let response = try await server.respond(request)
            receivedBusy.fulfill()
            return response
        }
        let read = Task { try await api.detailInternet("device-1", token: nil) }
        await fulfillment(of: [receivedBusy], timeout: 2)
        read.cancel()
        do {
            _ = try await read.value
            XCTFail("Expected cancellation")
        } catch is CancellationError {}
        let requests = await server.allRequests()
        XCTAssertEqual(requests.count, 1)
    }

    func testInternetRefreshDoesNotOverlapAnExistingRead() async throws {
        for hasSnapshot in [false, true] {
            let server = DetailFixtureServer()
            let detail = try await make(server)
            let state = InternetState(detail: detail, profileID: profileID)
            if hasSnapshot { await state.load() }
            let before = await server.allRequests().count
            await server.holdNext("/internet-connections/current")
            let first = Task { await state.reload() }
            await server.waitForHeldRequest()
            XCTAssertTrue(state.loading)
            await state.reload()
            await state.reload()
            let requests = await server.allRequests().dropFirst(before)
            XCTAssertEqual(requests.filter { $0.url?.path.hasSuffix("/internet-connections/current") == true }.count, 1)
            XCTAssertFalse(requests.contains { $0.url?.path.hasSuffix("/internet-connections/public") == true })
            await server.release()
            await first.value
            XCTAssertFalse(state.loading)
            XCTAssertTrue(state.connected)
            XCTAssertNotNil(state.publicInfo)
            XCTAssertNil(state.failure)
        }
    }

    func testInternetSpeedTestSendsSelectedSize() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        await state.loadSpeedTest()
        XCTAssertTrue(state.canRunSpeedTest)
        guard state.canRunSpeedTest else { return }

        let path = "/internet-connections/speed-tests"
        await server.holdNext(path)
        let test = Task { await state.runSpeedTest(size: .mb50, mode: .multi) }
        await server.waitForHeldRequest()
        XCTAssertTrue(state.speedTesting)
        XCTAssertFalse(state.canRunSpeedTest)
        await state.runSpeedTest(size: .mb100)
        await server.release()
        await test.value

        let requests = await writes(server, suffix: path)
        XCTAssertEqual(requests.count, 1)
        let request = try XCTUnwrap(requests.first)
        XCTAssertEqual(request.timeoutInterval, 210)
        let body = try JSONDecoder().decode(InternetSpeedTestRequest.self, from: XCTUnwrap(request.httpBody))
        XCTAssertEqual(body.sizeMB, 50)
        XCTAssertEqual(body.mode, .multi)
        XCTAssertEqual(state.speedTest?.mode, .multi)
        XCTAssertEqual(body.iccid, detail.simIdentity?.iccid)
        XCTAssertFalse(state.speedTesting)
        XCTAssertNotNil(state.speedTest)
    }

    func testInternetMutationReconcilesWhileAnOldReadIsPending() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        await server.holdNext("/internet-connections/current")
        let oldRead = Task { await state.reload() }
        await server.waitForHeldRequest()
        let next = InternetConnectionOptions(defaultRoute: true, proxyEnabled: false, alwaysOn: false)
        await state.updateOptions(next)
        XCTAssertEqual(state.options, next)
        await server.release()
        await oldRead.value
        XCTAssertEqual(state.options, next)
        XCTAssertNil(state.failure)
    }

    func testOldInternetRefreshDoesNotClearAMutationFailure() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        await server.holdNext("/internet-connections/current")
        let oldRead = Task { await state.reload() }
        await server.waitForHeldRequest()
        var fixture = await server.currentConnections()
        fixture.statuses["PUT /internet-connections/current/preferences"] = 503
        await server.setConnectionFixture(fixture)
        await state.updateOptions(.init(defaultRoute: true, proxyEnabled: false, alwaysOn: false))
        XCTAssertEqual(state.failure?.status, 503)
        await server.release()
        await oldRead.value
        XCTAssertEqual(state.failure?.status, 503)
    }

    func testInternetOptionFailurePreservesConfirmedValuesAndAPN() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        let original = state.options
        var fixture = await server.currentConnections()
        fixture.statuses["PUT /internet-connections/current/preferences"] = 503
        await server.setConnectionFixture(fixture)
        await state.updateOptions(.init(defaultRoute: true, proxyEnabled: false, alwaysOn: false))
        XCTAssertEqual(state.options, original)
        XCTAssertEqual(state.failure?.status, 503)
        fixture.statuses = [:]
        await server.setConnectionFixture(fixture)
        let next = InternetConnectionOptions(defaultRoute: true, proxyEnabled: false, alwaysOn: true)
        await state.updateOptions(next)
        XCTAssertEqual(state.options, next)
        XCTAssertEqual(state.connection?.preferences.apn, "example.apn")
        XCTAssertEqual(state.connection?.preferences.apnPassword, "secret")
        let requests = await writes(server, suffix: "/current/preferences")
        let body = try JSONDecoder().decode([String: Bool].self, from: XCTUnwrap(requests.last?.httpBody))
        XCTAssertEqual(Set(body.keys), ["defaultRoute", "proxyEnabled", "alwaysOn"])
    }

    func testInternetCustomDNSSavesAndClearsOnTheSameSession() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        let session = try XCTUnwrap(state.connection?.sessionID)
        let custom = ["9.9.9.9", "2001:db8::53"]
        state.customDNSText = "9.9.9.9， 2001:db8::53"
        let save = try XCTUnwrap(state.commitDNSEdit())
        let saved = await save.value
        XCTAssertTrue(saved)
        XCTAssertNil(state.failure)
        XCTAssertEqual(state.connection?.dns, custom)
        XCTAssertEqual(state.connection?.sessionID, session)
        XCTAssertEqual(state.customDNSServers, custom)

        state.customDNSText = ""
        let clear = try XCTUnwrap(state.commitDNSEdit())
        let cleared = await clear.value
        XCTAssertTrue(cleared)
        XCTAssertEqual(state.connection?.dns, ["1.1.1.1"])
        XCTAssertEqual(state.connection?.sessionID, session)
        let requests = await writes(server, suffix: "/current/preferences")
        let payloads = try requests.map {
            try JSONDecoder().decode(InternetConnectionOptions.self, from: XCTUnwrap($0.httpBody))
        }
        XCTAssertEqual(payloads.compactMap(\.customDNS), [custom, []])
    }

    func testInternetDNSFailedSaveKeepsInputAndConcurrentCommitsShareRetry() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        let suffix = "/internet-connections/current/preferences"
        var fixture = await server.currentConnections()
        fixture.statuses["PUT " + suffix] = 503
        await server.setConnectionFixture(fixture)

        state.customDNSText = "9.9.9.9"
        let save = try XCTUnwrap(state.commitDNSEdit())
        let saved = await save.value
        XCTAssertFalse(saved)
        XCTAssertEqual(state.failure?.status, 503)
        XCTAssertEqual(state.customDNSText, "9.9.9.9")
        XCTAssertEqual(state.connection?.dns, ["1.1.1.1"])

        fixture.statuses = [:]
        await server.setConnectionFixture(fixture)
        await server.holdNext(suffix)
        let retry = try XCTUnwrap(state.commitDNSEdit())
        await server.waitForHeldRequest()
        let concurrent = state.commitDNSEdit()
        await server.release()
        let retried = await retry.value
        let sharedResult = await concurrent?.value
        XCTAssertTrue(retried)
        XCTAssertEqual(sharedResult, true)
        XCTAssertEqual(state.connection?.dns, ["9.9.9.9"])
        let requests = await writes(server, suffix: suffix)
        XCTAssertEqual(requests.count, 2)
    }

    func testDualDialDefaultsAndUnknownPolicy() throws {
        var draft = InternetPreferences.automatic
        XCTAssertNil(draft.secondaryProfile)
        let legacyJSON = """
        {"apn":"web","ipType":"ipv4","apnUsername":"","apnPassword":"","apnAuth":"","customDNS":[],
         "defaultRoute":false,"alwaysOn":false,"proxyEnabled":false,"dualDialEnabled":true}
        """
        var legacy = try JSONDecoder().decode(InternetPreferences.self, from: Data(legacyJSON.utf8))
        XCTAssertNil(legacy.secondaryProfile)
        legacy.primaryProfile.apnUsername = "edited"
        XCTAssertEqual(legacy.secondaryDraftProfile.apnUsername, "")
        draft.apn = "primary.apn"
        draft.apnUsername = "original"
        draft.apnPassword = "primary password"
        draft.usesDualDial = true
        XCTAssertEqual(draft.secondaryAPNText, "primary.apn")
        XCTAssertEqual(draft.secondaryProfile, draft.primaryProfile)
        draft.apn = "updated.apn"
        XCTAssertEqual(draft.secondaryAPNText, "primary.apn")
        draft.apnUsername = "new"
        XCTAssertEqual(draft.secondaryDraftProfile.apnUsername, "original")
        draft.secondaryDraftProfile.apnPassword = ""
        draft.secondaryAPNText = "secondary"
        draft.usesDualDial = false
        draft.usesDualDial = true
        XCTAssertEqual(draft.secondaryDraftProfile.apnPassword, "")
        XCTAssertEqual(draft.apnPassword, "primary password")
        XCTAssertEqual(draft.secondaryAPNText, "secondary")
        draft.secondaryAPNText = ""
        draft.usesDualDial = false
        draft.usesDualDial = true
        XCTAssertTrue(draft.missingSecondaryAPN)
        let policy = try JSONDecoder().decode(InternetDialPolicy.self, from: Data(#""futurePolicy""#.utf8))
        XCTAssertEqual(policy, .unknown)
    }

    func testDualDialIPInformationUsesConnectedPathsAndReportsOnlyConflicts() throws {
        // Older responses include per-path rates. Newer responses omit them.
        func snapshot(secondaryConnected: Bool) throws -> InternetDualDial {
            let json = """
            {"primary":{"apn":"internet","interfaceName":"mux0","connected":true,"ipv4Addresses":["10.0.0.2/32"],
            "ipv6Addresses":[],"rxBytes":120,"txBytes":30,"rxBytesPerSecond":60,"txBytesPerSecond":15},
            "secondary":{"apn":"internet","interfaceName":"mux1","connected":\(secondaryConnected),"ipv4Addresses":[],
            "ipv6Addresses":["2001:db8::2/64"],"rxBytes":100,"txBytes":40},"ipv4":"unavailable","ipv6":"hashConflict"}
            """
            return try JSONDecoder().decode(InternetDualDial.self, from: Data(json.utf8))
        }
        let online = try snapshot(secondaryConnected: true)
        XCTAssertEqual(online.connectedPaths.map(\.interfaceName), ["mux0", "mux1"])
        XCTAssertEqual(online.connectedPaths.flatMap(\.ipv4Addresses), ["10.0.0.2/32"])
        XCTAssertEqual(online.connectedPaths.flatMap(\.ipv6Addresses), ["2001:db8::2/64"])
        let offline = try snapshot(secondaryConnected: false)
        XCTAssertEqual(offline.connectedPaths.map(\.interfaceName), ["mux0"])
        XCTAssertTrue(offline.connectedPaths.flatMap(\.ipv6Addresses).isEmpty)
        for policy in [InternetDialPolicy.defaultConflict, .hashConflict, .routeConflict] {
            XCTAssertEqual(policy.conflictMessageKey, "connection.dual." + policy.rawValue)
        }
        for policy in [InternetDialPolicy.active, .unavailable, .unknown] {
            XCTAssertNil(policy.conflictMessageKey)
        }
    }

    func testDualDialDraftAndStatus() async throws {
        let server = DetailFixtureServer()
        var fixture = ConnectionFixture()
        fixture.internet.connected = false
        await server.setConnectionFixture(fixture)
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        XCTAssertTrue(state.connection?.dualDialSupported == true)
        state.draft.ipType = "ipv4"
        state.draft.usesDualDial = true
        XCTAssertEqual(state.draft.secondaryAPNText, "example.apn")
        state.draft.secondaryAPNText = "  "
        await state.setConnected(true)
        XCTAssertFalse(state.connected)
        XCTAssertFalse(state.draft.valid)
        let attempted = await writes(server, suffix: "/internet-connections")
        XCTAssertTrue(attempted.isEmpty)
        state.draft.secondaryAPNText = "  second.apn  "
        state.draft.secondaryDraftProfile = .init(ipType: "ipv6", apnUsername: "", apnPassword: "", apnAuth: "none")
        await state.setConnected(true)
        XCTAssertFalse(state.canEditAPN)
        XCTAssertEqual(state.connection?.preferences.secondaryProfile, state.draft.secondaryProfile)
        XCTAssertEqual(state.connection?.dualDial?.secondary.apn, "second.apn")
        XCTAssertEqual(state.connection?.dualDial?.primary.ipv6Addresses, [])
        XCTAssertEqual(state.connection?.dualDial?.secondary.ipv4Addresses, [])
        XCTAssertEqual(state.connection?.dualDial?.secondary.ipv6Addresses, ["2001:db8:1::2/64"])
        XCTAssertEqual(state.connection?.dualDial?.ipv4, .unavailable)
        XCTAssertEqual(state.connection?.dualDial?.ipv6, .unavailable)
        XCTAssertEqual(state.connection?.preferences.secondaryProfile?.apnPassword, "")
        XCTAssertEqual(state.connection?.preferences.secondaryProfile?.apnAuth, "none")
        XCTAssertEqual(state.connection?.preferences.apnPassword, "secret")
    }

    func testInternetTimeoutReconcilesWithoutConnectingAgain() async throws {
        let server = DetailFixtureServer()
        var fixture = ConnectionFixture()
        fixture.internet.connected = false
        fixture.disconnectAfterWrite = true
        await server.setConnectionFixture(fixture)
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        await state.setConnected(true)
        XCTAssertTrue(state.connected)
        XCTAssertNotNil(state.failure)
        let requests = await writes(server, suffix: "/internet-connections")
        XCTAssertEqual(requests.count, 1)
    }

    func testPublicInformationRejectsOldBearerAndRecoversOnRefresh() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        await server.holdNext("/internet-connections/public")
        let oldRead = Task { await state.loadPublic() }
        await server.waitForHeldRequest()
        var fixture = await server.currentConnections()
        fixture.internet.bearer = 9
        await server.setConnectionFixture(fixture)
        await state.load()
        await server.release()
        await oldRead.value
        XCTAssertNil(state.publicInfo)
        fixture.statuses["GET /internet-connections/public"] = 503
        await server.setConnectionFixture(fixture)
        await state.loadPublic()
        XCTAssertNotNil(state.publicFailure)
        XCTAssertNil(state.failure)
        XCTAssertTrue(state.connected)
        XCTAssertTrue(state.canChange)
        fixture.statuses = [:]
        await server.setConnectionFixture(fixture)
        await state.reload()
        XCTAssertEqual(state.publicInfo?.ip, "203.0.113.9")
        XCTAssertNil(state.publicFailure)
        await state.setConnected(false)
        XCTAssertNil(state.publicInfo)
    }

    func testInternetOptionWriteKeepsPublicLookupForSameConnection() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()

        await server.holdNext("/internet-connections/public")
        let lookup = Task { await state.loadPublic() }
        await server.waitForHeldRequest()
        var options = state.options
        options.defaultRoute.toggle()
        await state.updateOptions(options)
        XCTAssertTrue(state.publicLoading)
        XCTAssertEqual(state.options.defaultRoute, options.defaultRoute)

        await server.release()
        await lookup.value
        XCTAssertEqual(state.publicInfo?.ip, "203.0.113.1")
    }

    func testProxyURLPreservesIPv6AndEscapesCredentials() throws {
        let proxy = InternetProxy(enabled: true, username: "user:name@domain", password: "a:/?#%测试", httpAddress: "192.0.2.1:8080", socks5Address: "[2001:db8::1]:1080")
        for socks in [false, true] {
            let text = try XCTUnwrap(proxy.url(socks: socks))
            let url = try XCTUnwrap(URLComponents(string: text))
            XCTAssertEqual(url.user, "user:name@domain")
            XCTAssertEqual(url.password, "a:/?#%测试")
            XCTAssertEqual(url.scheme, socks ? "socks5h" : "http")
            XCTAssertEqual(url.port, socks ? 1080 : 8080)
        }
        let unavailable = InternetProxy(enabled: false, username: "user", password: "secret", httpAddress: "host:80", socks5Address: nil)
        XCTAssertNil(unavailable.url(socks: false))
    }

    func testAPNValidationAcceptsAutomaticAndPreservesPasswordWhitespace() {
        var preferences = InternetPreferences.automatic
        XCTAssertTrue(preferences.valid)
        preferences.apn = String(repeating: "a", count: 101)
        XCTAssertFalse(preferences.valid)
        preferences.apn = " carrier.apn "
        preferences.apnPassword = " password "
        XCTAssertEqual(preferences.submission.apn, "carrier.apn")
        XCTAssertEqual(preferences.submission.apnPassword, " password ")
        preferences.ipType = "future-ip"
        XCTAssertFalse(preferences.valid)
    }

    func testWiFiEnableDisconnectAndReconnectHaveDistinctRequests() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        await state.setEnabled(true)
        XCTAssertTrue(state.settings?.connected == true)
        let sessionsBeforeReconnect = await writes(server, suffix: "/wifi-calling/sessions")
        XCTAssertTrue(sessionsBeforeReconnect.isEmpty)
        await state.disconnect()
        XCTAssertTrue(state.settings?.enabled == true)
        XCTAssertFalse(state.settings?.connected ?? true)
        await state.reconnect()
        XCTAssertTrue(state.settings?.connected == true)
        await state.setEnabled(false)
        XCTAssertFalse(state.settings?.enabled ?? true)
        XCTAssertEqual(state.settings?.underlay, WiFiUnderlay(mode: "modem", modemId: "device-2"))
        let settings = await writes(server, suffix: "/wifi-calling/settings")
        let sessions = await writes(server, suffix: "/wifi-calling/sessions")
        XCTAssertEqual(settings.count, 2)
        XCTAssertEqual(sessions.count, 1)
    }

    func testWiFiProxyCheckDoesNotChangeTheSIMUplink() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        let original = state.settings?.underlay
        let proxy = try await state.scope.read { api, token in
            try await api.saveWiFiProxy(nil, settings: .init(name: "Office", host: "proxy.example", port: 1080,
                                                          username: "user", password: "fixture-password"), token: token)
        }
        XCTAssertTrue(proxy.hasPassword)
        let check = try await state.scope.read { api, token in
            try await api.checkWiFiProxy("device-1", proxyId: proxy.id, token: token)
        }
        XCTAssertEqual(check.tcp.ip, "203.0.113.4")
        XCTAssertEqual(check.udp.ipAndPort, "[2001:db8::4]:40300")
        XCTAssertEqual(state.settings?.underlay, original)
        let before = await writes(server, suffix: "/wifi-calling/settings")
        XCTAssertTrue(before.isEmpty)

        await state.selectProxy(proxy.id)
        XCTAssertTrue(state.usesProxy)
        XCTAssertEqual(state.settings?.underlay.directUnderlay, WiFiDirectUnderlay(mode: "modem", modemId: "device-2"))
        await state.selectProxy(nil)
        XCTAssertFalse(state.usesProxy)
        XCTAssertEqual(state.settings?.underlay, WiFiUnderlay(mode: "modem", modemId: "device-2", proxyId: proxy.id))
        await state.load()
        XCTAssertEqual(state.settings?.underlay.proxyId, proxy.id)
        XCTAssertNil(state.failure)
    }

    func testWiFiProxyCheckIgnoresAnEarlierRequestForTheSameProxy() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let connection = WiFiCallingState(detail: detail, profileID: profileID)
        let proxy = WiFiProxyState(scope: connection.scope)
        try await proxy.save(nil, .init(name: "Office", host: "proxy.example", port: 1080, username: "", password: ""))
        let selectedID = proxy.selectedID

        await server.holdNext("/wifi-calling/connectivity-checks")
        proxy.requestCheck()
        let firstCheck = try XCTUnwrap(proxy.check)
        let original = Task { try await proxy.runCheck(firstCheck) }
        await server.waitForHeldRequest()

        proxy.select("")
        proxy.select(selectedID)
        proxy.requestCheck()
        let replacement = try XCTUnwrap(proxy.check)
        await server.release()
        try await original.value

        XCTAssertNil(proxy.result)
        XCTAssertEqual(proxy.check?.id, replacement.id)
        try await proxy.runCheck(replacement)
        XCTAssertEqual(proxy.result?.tcp.ip, "203.0.113.4")
    }

    func testWiFiProxyCatalogCanRetryATransientFailure() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let connection = WiFiCallingState(detail: detail, profileID: profileID)
        let proxy = WiFiProxyState(scope: connection.scope)

        await server.setStatus("/wifi-calling/proxies", 503)
        await proxy.loadCatalog()
        guard case .failed(let failure) = proxy.catalog else {
            return XCTFail("Expected the proxy catalog to report a server error")
        }
        XCTAssertEqual(failure.status, 503)

        await server.setStatus("/wifi-calling/proxies", 200)
        await proxy.loadCatalog()
        XCTAssertEqual(proxy.catalog, .loaded)
        XCTAssertTrue(proxy.proxies.isEmpty)
    }

    func testUnavailableUplinkRemainsSelectedWithoutImplicitFallback() async throws {
        let server = DetailFixtureServer()
        var other = ConnectionFixture()
        other.internet.connected = false
        await server.setConnectionFixture(other, modemID: "device-2")
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        let selected = try XCTUnwrap(state.settings?.underlay)
        XCTAssertEqual(state.uplinks.first { $0.underlay == selected }?.available, false)
        await state.selectUplink(selected)
        let before = await writes(server, suffix: "/wifi-calling/settings")
        XCTAssertTrue(before.isEmpty)
        await state.selectUplink(.system)
        XCTAssertEqual(state.settings?.underlay, .system)
        XCTAssertFalse(state.settings?.enabled ?? true)
        let unchanged = await server.currentConnections("device-2")
        XCTAssertEqual(unchanged.wifi.underlay.mode, "modem")
    }

    func testCarrierSetupIsOfferedOnceAndWaitsForTerminalCallback() async throws {
        let server = DetailFixtureServer(scenario: .connectionSetup)
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        await state.setEnabled(true)
        XCTAssertTrue(state.setupRequired)
        XCTAssertNotNil(state.websheet)
        state.closeWebsheet()
        await state.load()
        XCTAssertNil(state.websheet)
        XCTAssertTrue(state.settings?.enabled == true)
        await state.openWebsheet()
        let progress = CarrierCallback(event: "progress")
        await state.completeWebsheet(progress)
        XCTAssertNotNil(state.websheet)
        await state.completeWebsheet(progress)
        let callbacks = await writes(server, suffix: "/callback")
        XCTAssertEqual(callbacks.count, 1)
        await state.completeWebsheet(.init(event: "entitlementChanged"))
        XCTAssertNil(state.websheet)
        XCTAssertTrue(state.settings?.connected == true)
        XCTAssertFalse(state.setupRequired)
    }

    func testCarrierCallbackFailureAllowsLaterCarrierEvent() async throws {
        let server = DetailFixtureServer(scenario: .connectionSetup)
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        await state.setEnabled(true)
        await server.setStatus("/callback", 503)
        let callback = CarrierCallback(event: "entitlementChanged")
        await state.completeWebsheet(callback)
        XCTAssertNotNil(state.websheet)
        XCTAssertEqual(state.failure?.status, 503)
        await server.setStatus("/callback", 200)
        await state.completeWebsheet(callback)
        XCTAssertNil(state.websheet)
        XCTAssertNil(state.failure)
    }

    func testSubmittedCarrierCallbackClosesWithoutASecondPOST() async throws {
        let server = DetailFixtureServer(scenario: .connectionSetup)
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        await state.setEnabled(true)
        let sheet = try XCTUnwrap(state.websheet)
        let callback = CarrierCallback(event: "entitlementChanged")
        // The resource loader already received the HTTP acknowledgment from the bridge's POST.
        try await detail.session.protectedRequest { api, token in
            try await api.carrierCallback(sheet.id, callback: callback, token: token)
        }
        await server.setStatus("/callback", 404)
        await state.completeWebsheet(callback, delivery: .submitted)
        XCTAssertNil(state.websheet)
        XCTAssertNil(state.failure)
        XCTAssertEqual(state.settings?.connected, true)
        let callbacks = await writes(server, suffix: "/callback")
        XCTAssertEqual(callbacks.count, 1)
    }

    func testFailedCarrierDeliveryDoesNotReplayItsUncertainWrite() async throws {
        let server = DetailFixtureServer(scenario: .connectionSetup)
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        await state.setEnabled(true)
        let before = await server.allRequests().count
        await state.completeWebsheet(.init(event: "entitlementChanged"), delivery: .failed)
        XCTAssertNotNil(state.websheet)
        let after = await server.allRequests().count
        XCTAssertEqual(after, before)
    }

    func testEmergencyAddressAvailabilityAndTerminalEventClassification() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = WiFiCallingState(detail: detail, profileID: profileID)
        await state.load()
        await state.openWebsheet(emergencyAddress: true)
        XCTAssertNil(state.websheet)
        var fixture = await server.currentConnections()
        fixture.wifi.emergencyAddressUpdateAvailable = true
        await server.setConnectionFixture(fixture)
        await state.load()
        await state.openWebsheet(emergencyAddress: true)
        XCTAssertEqual(state.websheet?.id, "e911-device-1")
        let requests = await writes(server, suffix: "/emergency-address-websheets")
        XCTAssertEqual(requests.count, 1)
        XCTAssertEqual(requests.first?.timeoutInterval, 600)
        for event in ["phoneServicesAccountStatusChanged", "FinishFlow", "cancel-button-clicked", "workflowCompleted"] {
            XCTAssertTrue(WiFiCallingState.terminalCallback(.init(event: event)), event)
        }
        XCTAssertFalse(WiFiCallingState.terminalCallback(.init(event: "progress")))
        XCTAssertFalse(WiFiCallingState.terminalCallback(.init()))
    }

    func testVoLTEDataPathChangesOnlyWhileDisabled() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = VoLTEState(detail: detail, profileID: profileID)
        await state.load()
        await state.selectDataPath(.legacy)
        XCTAssertEqual(state.settings?.dataPath, "qmap")
        await state.setEnabled(false)
        await state.selectDataPath(.legacy)
        XCTAssertEqual(state.settings?.dataPath, "legacy_bam_dmux")
        await state.setEnabled(true)
        XCTAssertTrue(state.settings?.enabled == true)
        XCTAssertEqual(state.settings?.dataPath, "legacy_bam_dmux")
        let requests = await writes(server, suffix: "/volte/settings")
        XCTAssertEqual(requests.count, 3)
        XCTAssertTrue(requests.allSatisfy { $0.timeoutInterval == 600 })
    }

    func testMBIMOmitsQMIDataPathAndModemManagedStatusIsDistinct() async throws {
        let server = DetailFixtureServer(scenario: .connectionMBIM)
        let detail = try await make(server)
        let state = VoLTEState(detail: detail, profileID: profileID)
        await state.load()
        XCTAssertFalse(state.canChangeDataPath)
        await state.setEnabled(false)
        let requests = await writes(server, suffix: "/volte/settings")
        let payload = try JSONDecoder().decode([String: Bool].self, from: XCTUnwrap(requests.first?.httpBody))
        XCTAssertEqual(payload, ["enabled": false])
        var fixture = await server.currentConnections()
        fixture.volte.modemRegistered = true
        await server.setConnectionFixture(fixture)
        await state.load()
        XCTAssertTrue(state.settings?.modemManaged == true)
        XCTAssertEqual(state.settings?.status, .modemManaged)
    }

    func testVoLTEWriteRejectsOlderPollAndDuplicateSubmission() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = VoLTEState(detail: detail, profileID: profileID)
        await state.load()
        await server.holdNext("/volte/settings")
        let oldRead = Task { await state.load() }
        await server.waitForHeldRequest()
        await state.setEnabled(false)
        await server.release()
        await oldRead.value
        XCTAssertFalse(state.settings?.enabled ?? true)
        await server.holdNext("/volte/settings")
        let write = Task { await state.setEnabled(true) }
        await server.waitForHeldRequest()
        await state.setEnabled(true)
        await server.release()
        await write.value
        let requests = await writes(server, suffix: "/volte/settings")
        XCTAssertEqual(requests.count, 2)
    }

    func testAirplaneModeBlocksCellularActionsButKeepsWiFiCalling() async throws {
        let server = DetailFixtureServer()
        var radio = ModemSettingsFixture()
        radio.airplaneEnabled = true
        await server.setModemSettings(radio)
        let detail = try await make(server)
        let network = NetworkSelectionState(detail: detail, profileID: profileID)
        let internet = InternetState(detail: detail, profileID: profileID)
        let wifi = WiFiCallingState(detail: detail, profileID: profileID)
        let volte = VoLTEState(detail: detail, profileID: profileID)
        await network.load(); await internet.load(); await wifi.load(); await volte.load()
        XCTAssertFalse(network.canChange)
        XCTAssertFalse(internet.canChange)
        XCTAssertFalse(volte.canChange)
        XCTAssertTrue(internet.canEditAPN)
        XCTAssertTrue(wifi.canChange)
        await network.setAutomatic(false)
        await internet.setConnected(true)
        await volte.setEnabled(false)
        await wifi.setEnabled(true)
        let writes = await server.allRequests().filter { $0.httpMethod != "GET" }
        XCTAssertEqual(writes.count, 1)
        XCTAssertTrue(writes.first?.url?.path.hasSuffix("/wifi-calling/settings") == true)
    }

    func testProfileSwitchInvalidatesEveryConnectionPage() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let network = NetworkSelectionState(detail: detail, profileID: profileID)
        let internet = InternetState(detail: detail, profileID: profileID)
        let wifi = WiFiCallingState(detail: detail, profileID: profileID)
        let volte = VoLTEState(detail: detail, profileID: profileID)
        await network.load(); await internet.load(); await wifi.load(); await volte.load()
        internet.draft.usesDualDial = true
        internet.draft.secondaryDraftProfile.apnPassword = "secondary secret"
        let profile = try XCTUnwrap(detail.currentProfile("se-a:8986000000000000002"))
        let enabled = await detail.enable(profile)
        XCTAssertTrue(enabled)
        await network.load(); await internet.load(); await wifi.load(); await volte.load()
        XCTAssertFalse(internet.scope.available)
        XCTAssertNil(network.registration)
        XCTAssertNil(internet.connection)
        XCTAssertEqual(internet.draft.apnPassword, "")
        XCTAssertNil(internet.draft.secondaryProfile)
        XCTAssertNil(wifi.settings)
        XCTAssertNil(volte.settings)
    }

    func testConnection401RevokesOnlyOwningBackend() async throws {
        let firstServer = DetailFixtureServer(scenario: .connectionSetup)
        let first = try await make(firstServer)
        let other = try await make(DetailFixtureServer(), host: "other.example")
        let state = WiFiCallingState(detail: first, profileID: profileID)
        await state.load()
        await state.setEnabled(true)
        await firstServer.setStatus("/callback", 401)
        await state.completeWebsheet(.init(event: "entitlementChanged"))
        XCTAssertFalse(first.session.canAccessDevices)
        XCTAssertTrue(other.session.canAccessDevices)
        XCTAssertNil(state.websheet)
        XCTAssertNil(state.settings)
    }

    func testCanceledReadDoesNotReplaceSnapshotAndForegroundReloads() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let state = InternetState(detail: detail, profileID: profileID)
        await state.load()
        var fixture = await server.currentConnections()
        fixture.internet.connected = false
        await server.setConnectionFixture(fixture)
        await server.holdNext("/internet-connections/current")
        let read = Task { await state.load() }
        await server.waitForHeldRequest()
        read.cancel()
        await server.release()
        await read.value
        XCTAssertTrue(state.connected)
        await state.load()
        XCTAssertFalse(state.connected)
        XCTAssertNil(state.loadFailure)
    }
}
