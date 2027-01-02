import XCTest
@testable import Sigmo

@MainActor
final class ModemDetailTests: XCTestCase {
    func testProfileDownloadRecordIsScopedToCurrentSession() async throws {
        let server = DetailFixtureServer()
        let session = try await make(server).session
        let missing = try await session.protectedRequest { api, token in
            try await api.esimDownloadRecord("8986000000000000001", token: token)
        }
        XCTAssertNil(missing)
        let iccid = "8986000000000000002"
        let record = try await session.protectedRequest { api, token in try await api.esimDownloadRecord(iccid, token: token) }
        XCTAssertEqual(record?.matchingId, "000042")
        XCTAssertEqual(record?.confirmationCode, "")

        await server.holdNext("/esim-download-records/" + iccid)
        let pending = Task {
            try await session.protectedRequest { api, token in try await api.esimDownloadRecord(iccid, token: token) }
        }
        await server.waitForHeldRequest()
        session.stop()
        await server.release()
        do {
            _ = try await pending.value
            XCTFail("A retired session returned download credentials")
        } catch is CancellationError {}
    }

    func testTransferTransportClaimsEachStartOnce() throws {
        let transport = ESIMFlowSession()
        transport.prepare()
        let first = try XCTUnwrap(transport.runID)
        XCTAssertTrue(transport.claim(first))
        XCTAssertFalse(transport.claim(first))
        transport.prepare()
        XCTAssertFalse(transport.claim(first))
        XCTAssertTrue(transport.claim(try XCTUnwrap(transport.runID)))
        transport.interrupt()
        XCTAssertNil(transport.runID)
    }

    func testLeavingOverviewCancelsPreparationButNotPresentedInstallation() async throws {
        let detail = try await make()
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        var presentation = ESIMPresentation.discoveries(flow)
        presentation.cancelPreparation()
        XCTAssertFalse(presentation.active)
        presentation = .presenting(flow, showDiscoveries: true)
        presentation.cancelPreparation()
        XCTAssertTrue(presentation.presented === flow)
        XCTAssertTrue(presentation.showDiscoveries)
        XCTAssertNil(presentation.available)
    }

    func testInternetTrafficUsesSessionTimeAndKeepsThirtySeconds() {
        var history = InternetTrafficHistory()
        history.append(trafficSample(at: 500, received: 1_000, sent: 200), sessionID: "first")
        XCTAssertNil(history.rates)
        XCTAssertEqual(history.usedBytes, 1_200)

        history.append(trafficSample(at: 2_500, received: 3_000, sent: 700), sessionID: "first")
        XCTAssertEqual(history.rates, .init(download: 8_000, upload: 2_000))
        XCTAssertEqual(history.points.last?.bitsPerSecond, 10_000)
        history.append(trafficSample(at: 2_000, received: 100, sent: 100), sessionID: "first")
        XCTAssertEqual(history.usedBytes, 3_700)

        history.missSample()
        XCTAssertNil(history.rates)
        history.append(nil, sessionID: "first")
        XCTAssertEqual(history.usedBytes, 3_700)
        XCTAssertEqual(history.points.count, 1)
        history.append(trafficSample(at: 30_000, received: 3_000, sent: 700), sessionID: "first")
        XCTAssertEqual(history.rates, .init(download: 0, upload: 0))
        history.append(trafficSample(at: 33_000, received: 6_000, sent: 700), sessionID: "first")
        XCTAssertEqual(history.points.map(\.elapsedMilliseconds), [30_000, 33_000])
    }

    func testInternetTrafficResetsOnSessionCounterAndSampleChanges() {
        var history = InternetTrafficHistory()
        history.append(trafficSample(at: 1_000, received: 10, sent: 20), sessionID: "first")
        history.append(trafficSample(at: 2_000, received: 100, sent: 200), sessionID: "first")
        XCTAssertNotNil(history.rates)

        history.append(trafficSample(at: 500, received: 30, sent: 40), sessionID: "next")
        XCTAssertNil(history.rates)
        XCTAssertTrue(history.points.isEmpty)
        XCTAssertEqual(history.usedBytes, 70)

        history.append(trafficSample(at: 1_500, received: 29, sent: 80), sessionID: "next")
        XCTAssertNil(history.rates)
        XCTAssertEqual(history.usedBytes, 109)
        history.append(trafficSample(at: 32_000, received: .max, sent: 90), sessionID: "next")
        XCTAssertNil(history.rates)
        XCTAssertEqual(history.usedBytes, .max)

        history.append(nil, sessionID: "awaiting-counters")
        XCTAssertEqual(history.sessionID, "awaiting-counters")
        XCTAssertNil(history.usedBytes)
        XCTAssertTrue(history.points.isEmpty)
    }

    func testInternetTrafficObserverHidesDisconnectedSession() async throws {
        var fixture = ConnectionFixture()
        fixture.internet.trafficEnabled = true
        let server = DetailFixtureServer(initialConnection: fixture)
        let detail = try await make(server)
        let internet = InternetState(detail: detail, profileID: "se-a:8986000000000000001")
        await internet.load()
        let traffic = InternetTrafficState()
        let task = Task {
            await traffic.observe(detail, target: detail.simTarget, reconcileSession: internet.reconcileTrafficSession)
        }

        do {
            try await wait { traffic.history.rates?.upload == 200_000 }
            XCTAssertEqual(traffic.connectedTarget, detail.simTarget)
            XCTAssertNotNil(traffic.history.usedBytes)
            fixture.internet.bearer += 1
            await server.setConnectionFixture(fixture)
            try await wait { internet.connection?.sessionID == String(fixture.internet.bearer) }
            fixture.internet.connected = false
            await server.setConnectionFixture(fixture)
            try await wait { traffic.connectedTarget == nil && internet.connection?.status == "disconnected" }
            XCTAssertNil(traffic.history.usedBytes)
            XCTAssertTrue(traffic.history.points.isEmpty)
            let requests = await server.allRequests().filter {
                $0.url?.path.hasSuffix("/modems/device-1/internet-connections/current/traffic") == true
            }
            XCTAssertGreaterThanOrEqual(requests.count, 3)
            XCTAssertTrue(requests.allSatisfy { $0.httpMethod == "GET" && $0.timeoutInterval == 3 })
        } catch {
            task.cancel()
            await task.value
            throw error
        }
        task.cancel()
        await task.value
    }

    func testSupersededTrafficObserverStopsBeforeItsNextRequest() async throws {
        var fixture = ConnectionFixture()
        fixture.internet.trafficEnabled = true
        let server = DetailFixtureServer(initialConnection: fixture)
        let detail = try await make(server)
        let target = detail.simTarget
        let traffic = InternetTrafficState()
        let first = Task { await traffic.observe(detail, target: target) }

        do {
            try await wait { traffic.connectedTarget == target }
        } catch {
            first.cancel()
            await first.value
            throw error
        }
        let path = "/internet-connections/current/traffic"
        await server.holdNext(path)
        let replacement = Task { await traffic.observe(detail, target: target) }
        await server.waitForHeldRequest()
        await first.value
        let requests = await server.allRequests().filter { $0.url?.path.hasSuffix(path) == true }
        replacement.cancel()
        await server.release()
        await replacement.value
        XCTAssertEqual(requests.count, 2, "The superseded observer must not send another request")
    }

    private func trafficSample(at time: UInt64, received: UInt64, sent: UInt64) -> InternetTrafficSample {
        .init(elapsedMilliseconds: time, rxBytes: received, txBytes: sent)
    }

    func testReturningToSIMReusesInventoryUntilExplicitRefresh() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let initial = await server.allRequests().filter { $0.url?.path.hasSuffix("/esim-profiles") == true }.count
        await detail.load(force: false)
        await detail.load(force: false)
        let reused = await server.allRequests().filter { $0.url?.path.hasSuffix("/esim-profiles") == true }.count
        XCTAssertEqual(reused, initial)
        await detail.load()
        let refreshed = await server.allRequests().filter { $0.url?.path.hasSuffix("/esim-profiles") == true }.count
        XCTAssertEqual(refreshed, initial + 1)
    }

    func testUpdatingNumberRefreshesESIMList() async throws {
        let detail = try await make()
        let updated = await detail.updateNumber("+8613900000000")
        XCTAssertTrue(updated)
        let active = try XCTUnwrap(detail.groups.flatMap(\.profiles).first { $0.enabled })
        XCTAssertEqual(active.number, "+8613900000000")
        XCTAssertEqual(active.numberLabel, "+86 139 0000 0000")
        XCTAssertNil(detail.groups.flatMap(\.profiles).first { !$0.enabled }?.number)
    }

    func testRetainedNumberAndReminderTargetsRejectReplacementSIM() async throws {
        for physical in [false, true] {
            let server = DetailFixtureServer(physical: physical)
            let detail = try await make(server)
            let target = detail.simTarget
            let reminder = ReminderSubmission(scheduledAt: Date().addingTimeInterval(3600), repeatDays: nil, content: "Original SIM")
            let saved = await detail.saveReminder(profile: nil, value: reminder, target: target)
            XCTAssertTrue(saved)
            let switched = await detail.switchSlot(2)
            XCTAssertTrue(switched)
            let before = await server.allRequests().count
            let numberSaved = await detail.updateNumber("+12025550123", target: target)
            let reminderSaved = await detail.saveReminder(profile: nil, value: reminder, target: target)
            let reminderCleared = await detail.saveReminder(profile: nil, value: nil, target: target)
            XCTAssertFalse(numberSaved)
            XCTAssertFalse(reminderSaved)
            XCTAssertFalse(reminderCleared)
            let after = await server.allRequests().count
            XCTAssertEqual(after, before, "A retained draft must not issue requests against the replacement SIM")
        }
    }

    func testProfileNumberDecodingAndDisplay() throws {
        let withoutNumber = #"{"seId":"se-a","seLabel":"SE1","name":"Travel","serviceProviderName":"Carrier","iccid":"8901","icon":"","profileName":"Travel","profileState":0,"profileStateName":"disabled","profileClass":"operational","profileOwner":{"mcc":"310","mnc":"260"}}"#
        let original = try JSONDecoder().decode(ESIMProfile.self, from: Data(withoutNumber.utf8))
        XCTAssertNil(original.number)
        XCTAssertEqual(original.numberLabel, String(localized: "detail.noNumber"))
        let cases = [("", String(localized: "detail.noNumber")), ("  ", String(localized: "detail.noNumber")),
                     ("+12025550123", "+1 (202) 555-0123"), (" +12025550123 ", "+1 (202) 555-0123")]
        for (number, expected) in cases {
            var profile = original
            profile.number = number
            let decoded = try JSONDecoder().decode(ESIMProfile.self, from: JSONEncoder().encode(profile))
            XCTAssertEqual(decoded.numberLabel, expected)
            XCTAssertEqual(decoded.number, number)
            XCTAssertEqual(decoded.iccid, "8901")
        }
    }

    func testSecureElementStorageUsesAdaptiveBinaryUnits() {
        func storageText(_ bytes: Int64?) -> String? {
            SecureElement(id: "se-a", label: "eUICC A", aid: nil, eid: nil,
                          freeSpace: bytes, sasUp: nil, certificates: nil).freeSpaceText
        }

        XCTAssertNil(storageText(nil))
        for bytes: Int64 in [0, 1_023, 1_024, 1_536, 65_536, 1_048_576, 1_572_864] {
            XCTAssertEqual(storageText(bytes), ByteCountFormatter.string(fromByteCount: bytes, countStyle: .binary))
        }
    }

    private func make(_ server: DetailFixtureServer = DetailFixtureServer(), host: String = "detail.example") async throws -> ModemDetailState {
        let config = BackendConfiguration(name: host, address: try BackendAddress.normalize("https://\(host)/prefix"))
        let session = BackendSession(configuration: config, credentials: MemoryCredentials().store,
                                     api: BackendAPI(configuration: config, transport: { try await server.respond($0) }, socketFactory: { try await server.socket($0) }))
        await session.refresh(force: true)
        let detail = ModemDetailState(session: session, modemID: "device-1")
        await detail.load()
        return detail
    }
    private func wait(_ predicate: @MainActor () -> Bool, file: StaticString = #filePath, line: UInt = #line) async throws {
        for _ in 0..<400 {
            if predicate() { return }
            try await Task.sleep(for: .milliseconds(5))
        }
        XCTFail("State did not arrive", file: file, line: line)
    }
    private func event(_ text: String) throws -> ESIMServerMessage { try JSONDecoder().decode(ESIMServerMessage.self, from: Data(text.utf8)) }

    func testDataReadinessPreservesSnapshotDuringRefresh() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        detail.clear()
        XCTAssertFalse(detail.elementsLoaded)
        XCTAssertFalse(detail.profilesLoaded)

        await server.holdNext("/secure-elements")
        let initialLoad = Task { await detail.load() }
        await server.waitForHeldRequest()
        XCTAssertFalse(detail.elementsLoaded)
        XCTAssertFalse(detail.profilesLoaded)
        await server.release()
        await initialLoad.value
        XCTAssertTrue(detail.elementsLoaded)
        XCTAssertTrue(detail.profilesLoaded)

        let profileIDs = detail.groups.flatMap(\.profiles).map(\.id)
        await server.holdNext("/secure-elements")
        let refresh = Task { await detail.load() }
        await server.waitForHeldRequest()
        XCTAssertTrue(detail.elementsLoaded)
        XCTAssertTrue(detail.profilesLoaded)
        XCTAssertTrue(detail.loading)
        XCTAssertFalse(detail.canInstall)
        XCTAssertEqual(detail.groups.flatMap(\.profiles).map(\.id), profileIDs)
        await server.release()
        await refresh.value
        XCTAssertFalse(detail.loading)
        XCTAssertTrue(detail.canInstall)
    }

    func testEmptyAndFailedProfileReadsFinishLoading() async throws {
        for status in [200, 503] {
            let server = DetailFixtureServer()
            await server.setProfilesData(Data(#"{"ses":[]}"#.utf8))
            await server.setStatus("/esim-profiles", status)
            let detail = try await make(server)
            XCTAssertTrue(detail.elementsLoaded, "HTTP \(status)")
            XCTAssertTrue(detail.profilesLoaded, "HTTP \(status)")
            XCTAssertTrue(detail.groups.isEmpty, "HTTP \(status)")
            XCTAssertEqual(detail.profilesFailure?.status, status == 503 ? 503 : nil)

            await server.setProfilesData(nil)
            await server.setStatus("/esim-profiles", 200)
            await detail.load()
            XCTAssertNil(detail.profilesFailure)
            XCTAssertFalse(detail.groups.isEmpty)
        }
    }

    func testAutomationSummaryDoesNotBlockProfileActions() async throws {
        let server = DetailFixtureServer(scenario: .automations)
        let detail = try await make(server)
        XCTAssertEqual(detail.session.capabilities, [])
        detail.clear()
        await server.holdNext("/automations")
        let refresh = Task { await detail.load() }
        await server.waitForHeldRequest()
        try await wait { detail.profilesLoaded }

        XCTAssertTrue(detail.canInstall)
        XCTAssertNil(detail.automationSummary(profileID: "8986000000000000002", seID: "se-a"))
        await server.release()
        await refresh.value

        XCTAssertEqual(detail.automationSummary(profileID: "8986000000000000002", seID: "se-a")?.actionType, .data)
    }

    func testOldSIMReplyFailureDoesNotCloseReplacementSession() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let sim = SIMApplicationState(session: detail.session, modemID: detail.modemID)
        let oldStream = Task { await sim.observe() }
        try await wait { sim.available }
        await server.holdNextSocketSend()
        let reply = Task { await sim.send(.init(type: "menu_selection", itemId: 1)) }
        await server.waitForHeldRequest()
        sim.stop()
        let replacement = Task { await sim.observe() }
        try await wait { sim.available }
        await server.release()
        await reply.value
        XCTAssertTrue(sim.available)
        XCTAssertNotNil(sim.root)
        XCTAssertNil(sim.failure)
        sim.stop()
        await oldStream.value
        await replacement.value
    }

    func testLateSendFailureCannotDismissAnotherPromptInTheSamePhase() async throws {
        let server = DetailFixtureServer()
        let flow = ESIMFlowState(detail: try await make(server), seID: "se-a")
        flow.input.smdp = "smdp.example"
        flow.startDownload()
        let run = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        await flow.send(.init(type: .confirm, accept: true))
        try await wait { flow.phase == .confirmation }

        flow.confirmation = "1234"
        await server.holdNextSocketSend()
        let reply = Task { await flow.send(.init(type: .confirmationCode, code: flow.confirmation)) }
        await server.waitForHeldRequest()
        await server.emitRaw(#"{"type":"confirmation_code_required"}"#)
        try await wait { flow.confirmation.isEmpty }
        await server.release()
        await reply.value

        XCTAssertEqual(flow.phase, .confirmation)
        XCTAssertNil(flow.failure)
        XCTAssertFalse(flow.sending)
        await flow.cancel()
        await run.value
    }

    func testOldDownloadReplyFailureDoesNotChangeRestartedFlow() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")

        flow.input.smdp = "smdp.example"
        flow.startDownload()
        let oldRun = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        await server.holdNextSocketSend()
        let reply = Task { await flow.send(.init(type: .confirm, accept: true)) }
        await server.waitForHeldRequest()
        await server.emitRaw(#"{"type":"error","message":"Disconnected"}"#)
        try await wait { flow.phase == .failed }
        flow.backToForm()
        flow.input.smdp = "smdp.example"
        flow.startDownload()
        let replacement = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        await server.release()
        await reply.value
        XCTAssertEqual(flow.phase, .preview)
        XCTAssertNil(flow.failure)
        XCTAssertFalse(flow.sending)
        await flow.cancel()
        await oldRun.value
        await replacement.value
    }

    func testDuplicateWriteIsBlockedUntilSnapshotRefreshCompletes() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let profile = detail.groups[0].profiles[1]
        await server.holdNext("/esim-profiles")
        let request = Task { await detail.rename(profile, name: "First") }
        await server.waitForHeldRequest()

        XCTAssertTrue(detail.busy)
        let duplicate = await detail.rename(profile, name: "Second")
        XCTAssertFalse(duplicate)
        await server.release()
        let saved = await request.value
        XCTAssertTrue(saved)
        XCTAssertFalse(detail.busy)
        XCTAssertEqual(detail.currentProfile(profile.id)?.name, "First")
        let writes = await server.allRequests().filter { $0.url?.path.hasSuffix("/nickname") == true }
        XCTAssertEqual(writes.count, 1)
    }

    func testStaleDisabledProfileCannotEnableOrDeleteActiveLine() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let stale = detail.groups[0].profiles[1]
        let enabled = await detail.enable(stale)
        XCTAssertTrue(enabled)
        let count = await server.allRequests().count

        let duplicate = await detail.enable(stale)
        let deleted = await detail.delete(stale)
        XCTAssertFalse(duplicate)
        XCTAssertFalse(deleted)
        let updatedCount = await server.allRequests().count
        XCTAssertEqual(updatedCount, count)
        XCTAssertEqual(detail.currentProfile(stale.id)?.enabled, true)
    }

    func testNewConnectionReadWinsOverOlderResponse() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let internet = InternetState(detail: detail, profileID: "se-a:8986000000000000001")
        await server.holdNext("/internet-connections/current")
        let oldRead = Task { await internet.load() }
        await server.waitForHeldRequest()
        let id = detail.modemID
        // Simulate another client disconnecting without changing this view's operation revision.
        try await detail.session.protectedRequest { api, token in
            try await api.detailMutation(id, path: ["internet-connections", "current"], method: "DELETE", token: token)
        }
        await internet.load()
        XCTAssertEqual(internet.connection?.status, "disconnected")

        await server.release()
        await oldRead.value
        XCTAssertEqual(internet.connection?.status, "disconnected")
        XCTAssertNil(internet.loadFailure)
    }

    func testSlotChangeDoesNotRetainPreviousSIMDataOnPartialFailure() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let internet = InternetState(detail: detail, profileID: "se-a:8986000000000000001")
        await internet.load()
        await server.setStatus("/secure-elements", 503)
        await server.setStatus("/esim-profiles", 503)

        let switched = await detail.switchSlot(2)
        XCTAssertTrue(switched)
        XCTAssertEqual(detail.modem?.sim.slot, 2)
        XCTAssertTrue(detail.elements.isEmpty)
        XCTAssertTrue(detail.groups.isEmpty)
        await internet.load()
        XCTAssertNil(internet.connection)
        XCTAssertFalse(internet.scope.available)
        XCTAssertEqual(detail.elementsFailure?.status, 503)
        XCTAssertEqual(detail.profilesFailure?.status, 503)
    }

    func testRemovedModemClearsSIMAndConnectionSnapshots() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let internet = InternetState(detail: detail, profileID: "se-a:8986000000000000001")
        await internet.load()
        await server.setStatus("/modems/device-1", 404)
        await detail.load()

        XCTAssertNil(detail.modem)
        XCTAssertTrue(detail.elements.isEmpty)
        XCTAssertTrue(detail.groups.isEmpty)
        await internet.load()
        XCTAssertNil(internet.connection)
        XCTAssertFalse(internet.scope.available)
        XCTAssertEqual(detail.failure?.status, 404)
    }

    func testOldCancellationDoesNotInterruptReplacementDownload() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")

        flow.input.smdp = "smdp.example"
        flow.startDownload()
        let oldRun = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        await server.holdNextSocketSend()
        let cancellation = Task { await flow.cancel() }
        await server.waitForHeldRequest()

        flow.interrupt()
        await oldRun.value
        flow.backToForm()
        flow.input.smdp = "smdp.example"
        flow.startDownload()
        let replacement = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        let replacementID = flow.runID
        await server.release()
        await cancellation.value

        XCTAssertEqual(flow.runID, replacementID)
        XCTAssertEqual(flow.phase, .preview)
        XCTAssertNil(flow.failure)
        await flow.cancel()
        await replacement.value
    }

    func testOldSIMDismissalDoesNotHideReplacementSession() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let sim = SIMApplicationState(session: detail.session, modemID: detail.modemID)
        let oldStream = Task { await sim.observe() }
        try await wait { sim.available }
        sim.open()
        await sim.send(.init(type: "menu_selection", itemId: 2))
        try await wait { if case .input = sim.page { true } else { false } }
        await server.holdNextSocketSend()
        let dismissal = Task { await sim.dismiss() }
        await server.waitForHeldRequest()

        sim.stop()
        await oldStream.value
        let replacement = Task { await sim.observe() }
        try await wait { sim.available }
        sim.open()
        await server.release()
        await dismissal.value

        XCTAssertTrue(sim.available)
        XCTAssertTrue(sim.presented)
        XCTAssertNotNil(sim.page)
        XCTAssertNil(sim.failure)
        sim.stop()
        await replacement.value
    }

    func testTransferProfilesIncludeOnlySupportedLines() async throws {
        let inactive = DetailFixtureServer.transferProfile("Inactive line", enabled: false)
        let active = DetailFixtureServer.transferProfile("Active line")
        let unsupported = DetailFixtureServer.transferProfile("Unsupported line", supported: false)
        let cases: [(name: String, profiles: [TransferProfile], ids: [String])] = [
            ("mixed", [unsupported, inactive, active], [inactive.id, active.id]),
            ("all supported", [active, inactive], [active.id, inactive.id]),
            ("all unsupported", [unsupported], []),
            ("empty", [], [])
        ]
        for sourceType in [TransferSource.Kind.modem, .ccid] {
            for item in cases {
                let server = DetailFixtureServer()
                await server.setTransferProfiles(item.profiles)
                let flow = ESIMFlowState(detail: try await make(server), seID: "se-a")
                await flow.loadSources()
                flow.selectSource(try XCTUnwrap(flow.sources.first { $0.type == sourceType }))
                await flow.loadProfiles()

                XCTAssertEqual(flow.profiles.map(\.id), item.ids, "\(sourceType.rawValue): \(item.name)")
                XCTAssertEqual(flow.phase, .profiles)
                XCTAssertNil(flow.failure)
                XCTAssertNil(flow.selectedProfile)
                XCTAssertFalse(flow.canTransfer)
                flow.selectProfile(unsupported)
                XCTAssertNil(flow.selectedProfile)
                if let profile = flow.profiles.first {
                    flow.selectProfile(profile)
                    XCTAssertTrue(flow.canTransfer)
                    await server.setTransferProfiles([unsupported])
                    await flow.loadProfiles()
                    XCTAssertTrue(flow.profiles.isEmpty)
                    XCTAssertNil(flow.selectedProfile)
                    XCTAssertFalse(flow.canTransfer)
                    flow.selectProfile(profile)
                    XCTAssertNil(flow.selectedProfile)
                }
                flow.startTransfer()
                XCTAssertEqual(flow.phase, .profiles)
                XCTAssertNil(flow.runID)
                flow.interrupt()
            }
        }
    }

    func testEditedTransferIMEIIgnoresObsoleteProfileResponsesAndErrors() async throws {
        for status in [200, 503] {
            let server = DetailFixtureServer()
            let detail = try await make(server)
            let flow = ESIMFlowState(detail: detail, seID: "se-a")

            await flow.loadSources()
            flow.selectSource(try XCTUnwrap(flow.sources.first { $0.requiresSourceImei }))
            flow.sourceIMEI = "123456789012345"
            await server.setStatus("/esim-transfers/source-profiles", status)
            await server.holdNext("/esim-transfers/source-profiles")
            let request = Task { await flow.loadProfiles() }
            await server.waitForHeldRequest()
            flow.sourceIMEI = "543210987654321"
            await server.release()
            await request.value

            XCTAssertTrue(flow.profiles.isEmpty, "HTTP \(status)")
            XCTAssertNil(flow.failure, "HTTP \(status)")
            XCTAssertFalse(flow.busy)
            XCTAssertFalse(flow.canTransfer)
        }
    }

    func testEditedTransferIMEIRequiresReloadBeforeStarting() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")

        await flow.loadSources()
        flow.selectSource(try XCTUnwrap(flow.sources.first { $0.requiresSourceImei }))
        flow.sourceIMEI = "123456789012345"
        await flow.loadProfiles()
        let stale = try XCTUnwrap(flow.profiles.first)
        flow.selectProfile(stale)
        XCTAssertTrue(flow.canTransfer)

        flow.sourceIMEI = "543210987654321"
        XCTAssertFalse(flow.canTransfer)
        flow.startTransfer()
        XCTAssertEqual(flow.phase, .profiles)
        XCTAssertNil(flow.runID)
        await flow.loadProfiles()
        XCTAssertNil(flow.selectedProfile)
        flow.selectProfile(try XCTUnwrap(flow.profiles.first))
        XCTAssertTrue(flow.canTransfer)
    }

    func testLeavingTransferSetupIgnoresLateSourceResponse() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")

        await server.holdNext("/esim-transfers/sources")
        let request = Task { await flow.loadSources() }
        await server.waitForHeldRequest()
        flow.backToForm()
        await server.release()
        await request.value

        XCTAssertEqual(flow.phase, .form)
        XCTAssertFalse(flow.transfer)
        XCTAssertFalse(flow.busy)
        XCTAssertTrue(flow.sources.isEmpty)
        XCTAssertNil(flow.failure)
    }

    func testLPAAndNicknameValidation() throws {
        let values: [(String, String, String, Bool)] = [
            ("LPA:1$smdp.example$code", "smdp.example", "code", false),
            (" LPA:1 $ smdp.example $ abc def $$1 ", "smdp.example", "abcdef", true),
            ("LPA:1$smdp.example$$oid$0", "smdp.example", "oid", false),
            ("LPA:1$smdp.example$", "smdp.example", "", false)
        ]
        for (raw, address, code, required) in values {
            let value = try XCTUnwrap(LPAInput.parse(raw))
            XCTAssertEqual(value.smdp, address); XCTAssertEqual(value.activationCode, code); XCTAssertEqual(value.confirmationRequired, required)
        }
        for invalid in ["", "https://example.com", "LPA:1$$code", "LPA:1$only"] { XCTAssertNil(LPAInput.parse(invalid)) }
        XCTAssertFalse(ModemDetailState.validNickname("  "))
        XCTAssertTrue(ModemDetailState.validNickname(String(repeating: "中", count: 21)))
        XCTAssertFalse(ModemDetailState.validNickname(String(repeating: "中", count: 22)))
        XCTAssertEqual(PhoneNumberDisplay.submission("138 0000 0000", regionCode: "CN"), "13800000000")
        XCTAssertEqual(PhoneNumberDisplay.submission("+86 138 0000 0000", regionCode: "CN"), "+8613800000000")
        XCTAssertEqual(PhoneNumberDisplay.submission("10086", regionCode: "CN"), "10086")
    }

    func testCompositeProfileIdentityAndMutations() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        XCTAssertEqual(detail.elements.count, 2)
        let profiles = detail.groups.flatMap(\.profiles)
        XCTAssertEqual(profiles.count, Set(profiles.map(\.id)).count)
        let first = try XCTUnwrap(profiles.first(where: { $0.enabled }))
        let rejected = await detail.delete(first)
        XCTAssertFalse(rejected)
        let second = profiles[1]
        let renamed = await detail.rename(second, name: "旅行")
        XCTAssertTrue(renamed)
        XCTAssertEqual(detail.groups[0].profiles[1].name, "旅行")
        XCTAssertEqual(detail.groups[1].profiles[0].name, "Backup")
        let enabled = await detail.enable(second)
        XCTAssertTrue(enabled)
        XCTAssertTrue(detail.groups[0].profiles[1].enabled)
        let removed = await detail.delete(detail.groups[1].profiles[0])
        XCTAssertTrue(removed)
        XCTAssertTrue(detail.groups[1].profiles.isEmpty)
        XCTAssertNil(detail.deletedHistoryProfileID)
        let requests = await server.allRequests()
        let rename = try XCTUnwrap(requests.first { $0.url?.path.hasSuffix("/nickname") == true })
        XCTAssertEqual(rename.httpMethod, "PUT")
        XCTAssertEqual(rename.url?.path, "/prefix/api/v1/modems/device-1/secure-elements/se-a/esim-profiles/8986000000000000002/nickname")
        detail.clear()
        XCTAssertNil(detail.deletedHistoryProfileID)
    }

    func testConfirmedDeletionRemovesProfileWhenRefreshFails() async throws {
        for suffix in ["/modems/device-1", "/secure-elements", "/esim-profiles"] {
            let server = DetailFixtureServer()
            let detail = try await make(server)
            let profile = detail.groups[0].profiles[1]
            let other = detail.groups[1].profiles[0]
            await server.setStatus(suffix, 503)

            let deleted = await detail.delete(profile)

            XCTAssertTrue(deleted, suffix)
            XCTAssertNil(detail.currentProfile(profile.id), suffix)
            XCTAssertNotNil(detail.currentProfile(other.id), suffix)
            XCTAssertEqual((detail.failure ?? detail.elementsFailure ?? detail.profilesFailure)?.status, 503, suffix)
            XCTAssertFalse(detail.busy)
            let count = await server.allRequests().count
            let enabled = await detail.enable(profile)
            let repeated = await detail.delete(profile)
            XCTAssertFalse(enabled)
            XCTAssertFalse(repeated)
            let updatedCount = await server.allRequests().count
            XCTAssertEqual(updatedCount, count)
        }
    }

    func testDeletionChecksFreshHistoryBeforePresentingAssignment() async throws {
        for counts in [(messages: 0, calls: 0), (messages: 1, calls: 0), (messages: 0, calls: 1)] {
            let server = DetailFixtureServer()
            let detail = try await make(server)
            let profile = detail.groups[0].profiles[1]
            await server.setCommunicationLines([
                CommunicationFixture.line(profile.iccid, available: false, messageCount: counts.messages, callCount: counts.calls)
            ])
            // Prime the cache with the live source; deletion must invalidate it before checking history.
            _ = try await detail.session.communicationLines()

            let deleted = await detail.delete(profile)

            XCTAssertTrue(deleted)
            XCTAssertNil(detail.currentProfile(profile.id))
            XCTAssertEqual(detail.deletedHistoryProfileID, counts.messages + counts.calls > 0 ? profile.iccid : nil)
            let reads = await server.allRequests().filter { $0.url?.path.hasSuffix("/sim-profiles") == true }
            XCTAssertEqual(reads.count, 2)
            XCTAssertTrue(reads.allSatisfy { $0.url?.query == "cached=true" })
        }
    }

    func testHistoryAssignmentOpensBeforeHardwareRefreshCompletes() async throws {
        let server = DetailFixtureServer(includesHistory: true)
        let detail = try await make(server)
        let profile = detail.groups[0].profiles[1]
        let other = detail.groups[1].profiles[0]
        await server.holdNext("/esim-profiles")
        let deletion = Task { await detail.delete(profile) }
        await server.waitForHeldRequest()

        XCTAssertEqual(detail.deletedHistoryProfileID, profile.iccid)
        XCTAssertNil(detail.currentProfile(profile.id))
        XCTAssertTrue(detail.busy)
        let duplicate = await detail.rename(other, name: "Changed")
        XCTAssertFalse(duplicate)

        await server.release()
        let deleted = await deletion.value
        XCTAssertTrue(deleted)
        XCTAssertFalse(detail.busy)
        XCTAssertEqual(detail.deletedHistoryProfileID, profile.iccid)
    }

    func testHistoryReadFailureDoesNotRetryConfirmedDeletion() async throws {
        let server = DetailFixtureServer(includesHistory: true)
        let detail = try await make(server)
        let profile = detail.groups[0].profiles[1]
        await server.setStatus("/sim-profiles", 503)

        let deleted = await detail.delete(profile)

        XCTAssertTrue(deleted)
        XCTAssertNil(detail.currentProfile(profile.id))
        XCTAssertNil(detail.deletedHistoryProfileID)
        let writes = await server.allRequests().filter { $0.httpMethod == "DELETE" }
        XCTAssertEqual(writes.count, 1)
    }

    func testLateHistoryReadCannotPresentAssignmentAfterClearingDevice() async throws {
        let server = DetailFixtureServer(includesHistory: true)
        let detail = try await make(server)
        let profile = detail.groups[0].profiles[1]
        await server.holdNext("/sim-profiles")
        let deletion = Task { await detail.delete(profile) }
        await server.waitForHeldRequest()

        detail.clear()
        await server.release()
        let deleted = await deletion.value

        XCTAssertFalse(deleted)
        XCTAssertNil(detail.deletedHistoryProfileID)
        XCTAssertTrue(detail.groups.isEmpty)
        XCTAssertFalse(detail.busy)
    }

    func testDeletingProfileBlocksMutationsAndFailureAllowsRetry() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let profile = detail.groups[0].profiles[1]
        let suffix = "/secure-elements/\(profile.seId)/esim-profiles/\(profile.iccid)"
        await server.setStatus(suffix, 503)
        await server.holdNext(suffix)
        let deletion = Task { await detail.delete(profile) }
        await server.waitForHeldRequest()

        XCTAssertTrue(detail.busy)
        XCTAssertNotNil(detail.currentProfile(profile.id))
        let count = await server.allRequests().count
        let enabled = await detail.enable(profile)
        let renamed = await detail.rename(profile, name: "Changed")
        let reminder = await detail.saveReminder(profile: profile, value: nil)
        let repeated = await detail.delete(profile)
        XCTAssertFalse(enabled)
        XCTAssertFalse(renamed)
        XCTAssertFalse(reminder)
        XCTAssertFalse(repeated)
        let updatedCount = await server.allRequests().count
        XCTAssertEqual(updatedCount, count)

        await server.release()
        let deleted = await deletion.value
        XCTAssertFalse(deleted)
        XCTAssertFalse(detail.busy)
        XCTAssertNotNil(detail.currentProfile(profile.id))
        XCTAssertEqual(detail.failure?.status, 503)

        await server.setStatus(suffix, 200)
        let retried = await detail.delete(profile)
        XCTAssertTrue(retried)
        XCTAssertNil(detail.currentProfile(profile.id))
    }

    func testConnectionsRetainPreferencesAndWiFiDisconnectDoesNotDisable() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let internet = InternetState(detail: detail, profileID: "se-a:8986000000000000001")
        let wifi = WiFiCallingState(detail: detail, profileID: "se-a:8986000000000000001")
        await internet.load()
        await wifi.load()
        await internet.setConnected(false)
        XCTAssertEqual(internet.connection?.status, "disconnected")
        await internet.setConnected(true)
        XCTAssertEqual(internet.connection?.status, "connected")
        await wifi.setEnabled(true)
        XCTAssertTrue(wifi.settings?.connected == true)
        await wifi.disconnect()
        XCTAssertTrue(wifi.settings?.enabled == true)
        XCTAssertFalse(wifi.settings?.connected ?? true)
        let requests = await server.allRequests()
        let connect = try XCTUnwrap(requests.first { $0.httpMethod == "POST" && $0.url?.path.hasSuffix("/internet-connections") == true })
        let preferences = try JSONDecoder().decode(InternetPreferences.self, from: XCTUnwrap(connect.httpBody))
        XCTAssertEqual(preferences.apn, "example.apn"); XCTAssertEqual(preferences.apnPassword, "secret")
        XCTAssertFalse(preferences.defaultRoute); XCTAssertTrue(preferences.proxyEnabled); XCTAssertTrue(preferences.alwaysOn)
        let settings = requests.filter { $0.httpMethod == "PUT" && $0.url?.path.hasSuffix("/wifi-calling/settings") == true }
        XCTAssertEqual(settings.count, 1)
        let payload = try JSONDecoder().decode(DetailWiFiPayload.self, from: XCTUnwrap(settings.first?.httpBody))
        XCTAssertEqual(payload.underlay.mode, "modem"); XCTAssertEqual(payload.underlay.modemId, "device-2")
    }

    func testPINSlotNumberAndReminders() async throws {
        let server = DetailFixtureServer(physical: true, locked: true), detail = try await make(server)
        XCTAssertTrue(detail.needsPIN)
        let badPIN = await detail.unlock("0000")
        XCTAssertFalse(badPIN)
        let unlocked = await detail.unlock("1234")
        XCTAssertTrue(unlocked); XCTAssertFalse(detail.needsPIN)
        let switched = await detail.switchSlot(2)
        XCTAssertTrue(switched); XCTAssertEqual(detail.modem?.sim.slot, 2)
        let updated = await detail.updateNumber("10086")
        XCTAssertTrue(updated); XCTAssertEqual(detail.modem?.number, "10086")
        let value = ReminderSubmission(scheduledAt: Date(timeIntervalSince1970: 1_900_000_000), repeatDays: 7, content: "Renew")
        let saved = await detail.saveReminder(profile: nil, value: value)
        XCTAssertTrue(saved); XCTAssertEqual(detail.modem?.sim.reminder?.repeatDays, 7)
        let cleared = await detail.saveReminder(profile: nil, value: nil)
        XCTAssertTrue(cleared); XCTAssertNil(detail.modem?.sim.reminder)
    }

    func testPartialFailuresRetainSnapshotAnd401IsIsolated() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let other = try await make(host: "other.example")
        await server.setStatus("/secure-elements", 503)
        await detail.load()
        XCTAssertEqual(detail.elements.count, 2)
        XCTAssertEqual(detail.elementsFailure?.status, 503)
        XCTAssertEqual(detail.groups.count, 2)
        await server.setStatus("/esim-profiles", 401)
        await detail.load()
        XCTAssertEqual(detail.session.authentication, .required)
        XCTAssertTrue(detail.session.modems.isEmpty)
        XCTAssertTrue(detail.elements.isEmpty)
        XCTAssertTrue(detail.groups.isEmpty)
        XCTAssertEqual(other.session.modems.count, 2)
    }

    func testClearedStateRejectsLateProfileResponse() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        await server.holdNext("/esim-profiles")
        let request = Task { await detail.load() }
        await server.waitForHeldRequest()
        detail.clear()
        await server.release()
        await request.value
        XCTAssertTrue(detail.groups.isEmpty); XCTAssertTrue(detail.elements.isEmpty)
    }

    func testDuplicateWritesDoNotRepeatSubmission() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let profile = detail.groups[0].profiles[1]
        await server.holdNext("/nickname")
        let request = Task { await detail.rename(profile, name: "First") }
        await server.waitForHeldRequest()
        let duplicate = await detail.rename(profile, name: "Second")
        XCTAssertFalse(duplicate)
        await server.release()
        let saved = await request.value
        XCTAssertTrue(saved)
        let writes = await server.allRequests().filter { $0.url?.path.hasSuffix("/nickname") == true }
        XCTAssertEqual(writes.count, 1); XCTAssertEqual(detail.groups[0].profiles[1].name, "First")
    }

    func testDiscoveryRunsOnceForTheOwningSecureElement() async throws {
        for seID in ["se-a", "se-b"] {
            let server = DetailFixtureServer()
            let detail = try await make(server)
            let flow = ESIMFlowState(detail: detail, seID: seID)
            await server.holdNext("/esim-discoveries")
            let request = Task { await flow.discover() }
            await server.waitForHeldRequest()
            await flow.discover()
            await server.release()
            await request.value
            XCTAssertEqual(flow.discoveries?.count, 1)
            XCTAssertNil(flow.runID)
            XCTAssertEqual(flow.phase, .form)

            flow.backToForm()
            await flow.discover()
            let requests = await server.allRequests().filter { $0.url?.path.hasSuffix("/esim-discoveries") == true }
            XCTAssertEqual(requests.count, 1)
            XCTAssertTrue(requests.first?.url?.path.hasSuffix("/secure-elements/\(seID)/esim-discoveries") == true)
            let messages = await server.allMessages()
            XCTAssertTrue(messages.isEmpty)

            let reopened = ESIMFlowState(detail: detail, seID: seID)
            await reopened.discover()
            let reopenedRequests = await server.allRequests().filter { $0.url?.path.hasSuffix("/esim-discoveries") == true }
            XCTAssertEqual(reopenedRequests.count, 2)
        }
    }

    func testEmptyOrFailedDiscoveryKeepsManualSetupAvailable() async throws {
        for status in [200, 503] {
            let server = DetailFixtureServer()
            await server.setDiscoveries([])
            await server.setStatus("/esim-discoveries", status)
            let detail = try await make(server)
            let flow = ESIMFlowState(detail: detail, seID: "se-a")
            await flow.discover()
            XCTAssertEqual(flow.phase, .form)
            XCTAssertNil(flow.runID)
            XCTAssertFalse(flow.busy)
            XCTAssertTrue(flow.didDiscover)
            XCTAssertEqual(flow.discoveries?.isEmpty, status == 200 ? true : nil)
            XCTAssertEqual(flow.failure?.status, status == 503 ? 503 : nil)
            flow.input = LPAInput(smdp: "smdp.example")
            XCTAssertTrue(flow.canStart)
            await flow.discover()
            let requests = await server.allRequests().filter { $0.url?.path.hasSuffix("/esim-discoveries") == true }
            XCTAssertEqual(requests.count, 1)
        }
    }

    func testInterruptedDiscoveryDiscardsLateResults() async throws {
        for status in [200, 503] {
            let server = DetailFixtureServer()
            await server.setStatus("/esim-discoveries", status)
            let detail = try await make(server)
            let flow = ESIMFlowState(detail: detail, seID: "se-b")
            await server.holdNext("/esim-discoveries")
            let request = Task { await flow.discover() }
            await server.waitForHeldRequest()
            flow.interrupt()
            await server.release()
            await request.value
            XCTAssertNil(flow.discoveries)
            XCTAssertNil(flow.failure)
            XCTAssertNil(flow.runID)
            XCTAssertFalse(flow.busy)
            XCTAssertEqual(flow.phase, .form)
        }
    }

    func testInvalidSecureElementCannotDiscoverOrDownload() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "missing")
        flow.input = LPAInput(smdp: "smdp.example")
        XCTAssertFalse(flow.validSE)
        XCTAssertFalse(flow.canStart)
        await flow.discover()
        flow.startDownload()
        XCTAssertFalse(flow.didDiscover)
        XCTAssertNil(flow.runID)
        let requests = await server.allRequests().filter { $0.url?.path.hasSuffix("/esim-discoveries") == true }
        XCTAssertTrue(requests.isEmpty)
    }

    func testDownloadRequiresNewSelectionWhenEIDBecomesKnown() async throws {
        func element(eid: String?) -> SecureElement {
            SecureElement(id: "se-a", label: "eUICC A", aid: nil, eid: eid,
                          freeSpace: nil, sasUp: nil, certificates: nil)
        }
        let server = DetailFixtureServer()
        await server.setElements([element(eid: nil)])
        let detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        flow.input.smdp = "smdp.example"
        XCTAssertTrue(flow.canStart)

        await server.setElements([element(eid: "")])
        await detail.load()
        XCTAssertTrue(flow.canStart, "An omitted and an empty EID both mean it is unavailable")

        await server.setElements([element(eid: "89049032000000000000000000000001")])
        await detail.load()
        flow.startDownload()
        XCTAssertNil(flow.runID, "A new EID requires selecting the card again")
        XCTAssertTrue(ESIMFlowState(detail: detail, seID: "se-a").validSE)
    }

    func testPreparedDownloadRejectsReplacementSIMWithSameSecureElementID() async throws {
        let server = DetailFixtureServer()
        let detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        flow.input.smdp = "smdp.example"
        flow.startDownload()
        let switched = await detail.switchSlot(2)
        XCTAssertTrue(switched)
        XCTAssertTrue(detail.elements.contains { $0.id == "se-a" })
        XCTAssertFalse(flow.validSE)

        await flow.run()
        XCTAssertEqual(flow.phase, .failed)
        XCTAssertEqual(flow.failure, .local("apiError.conflict"))
        let messages = await server.allMessages()
        XCTAssertTrue(messages.isEmpty)
    }

    func testDownloadPreviewConfirmationAndAuthoritativeCompletion() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-b")
        XCTAssertTrue(flow.validSE)
        await flow.discover()
        let discovery = try XCTUnwrap(flow.discoveries?.first)
        flow.selectDiscovery(discovery)
        XCTAssertEqual(flow.phase, .form)
        XCTAssertEqual(flow.input.smdp, "smdp.example")
        XCTAssertEqual(flow.discoveries?.first?.address, discovery.address)
        XCTAssertNil(flow.runID)
        flow.startDownload()
        let run = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        let preview = try XCTUnwrap(flow.preview)
        await flow.send(.init(type: .confirm, accept: true))
        try await wait { flow.phase == .confirmation }
        await flow.send(.init(type: .confirmationCode, code: "1234"))
        await run.value
        XCTAssertEqual(flow.phase, .completed)
        XCTAssertEqual(flow.preview?.iccid, preview.iccid)
        XCTAssertEqual(flow.preview?.profileName, preview.profileName)
        XCTAssertEqual(flow.preview?.profileOwner, preview.profileOwner)
        XCTAssertEqual(detail.groups[1].profiles.count, 2)
        XCTAssertTrue(flow.input.activationCode.isEmpty)
        let requests = await server.allRequests()
        let socketRequest = try XCTUnwrap(requests.first { $0.url?.scheme == "wss" })
        XCTAssertTrue(socketRequest.url!.absoluteString.contains("/prefix/api/v1/modems/device-1/esim-downloads/sessions"))
        let messages = await server.allMessages()
        let start = try JSONDecoder().decode(DetailStart.self, from: XCTUnwrap(messages.first))
        XCTAssertEqual(start.seId, "se-b"); XCTAssertEqual(start.activationCode, discovery.eventId)
    }

    func testDiscoveryDownloadPreservesSelectedEventAtSharedAddress() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        await server.setDiscoveries([
            .init(eventId: "first-event", address: "smdp.example"),
            .init(eventId: "selected-event", address: "smdp.example")
        ])
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        await flow.discover()
        flow.selectDiscovery(try XCTUnwrap(flow.discoveries?.last))
        flow.startDownload()
        let run = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        let messages = await server.allMessages()
        let start = try JSONDecoder().decode(DetailStart.self, from: XCTUnwrap(messages.first))
        XCTAssertEqual(start.activationCode, "selected-event")
        await flow.cancel()
        await run.value
    }

    func testDownloadCompletesWhileInBackgroundWithoutReplay() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-b")
        flow.input = LPAInput(smdp: "smdp.example")
        flow.startDownload()
        let run = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        await flow.send(.init(type: .confirm, accept: true))
        try await wait { flow.phase == .confirmation }
        detail.session.foreground = false
        await flow.send(.init(type: .confirmationCode, code: "1234"))
        await run.value
        XCTAssertEqual(flow.phase, .completed)
        XCTAssertEqual(detail.groups[1].profiles.count, 2)
        XCTAssertNil(flow.failure)
        detail.session.foreground = true
        let commands = try await server.allMessages().map { try JSONDecoder().decode(DetailCommand.self, from: $0).type }
        XCTAssertEqual(commands.filter { $0 == "start" }.count, 1)
    }

    func testCancellationDoesNotReplayDownload() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        flow.input = LPAInput(smdp: "smdp.example")
        flow.startDownload()
        let run = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        await flow.cancel()
        await run.value
        await flow.run()
        XCTAssertEqual(flow.phase, .cancelled)
        XCTAssertNil(flow.failure)
        XCTAssertNil(flow.runID)
        let commands = try await server.allMessages().map { try JSONDecoder().decode(DetailCommand.self, from: $0) }
        XCTAssertEqual(commands.filter { $0.type == "start" }.count, 1)
        XCTAssertEqual(commands.filter { $0.type == "confirm" && $0.accept == false }.count, 1)
        XCTAssertFalse(commands.contains { $0.type == "cancel" })
        XCTAssertEqual(detail.groups[0].profiles.count, 2)
    }

    func testPreviewCancellationWaitsForServerWithoutPublishingFailure() async throws {
        for response in [#"{"type":"completed"}"#, #"{"type":"error","message":"context canceled"}"#] {
            let server = DetailFixtureServer(), detail = try await make(server)
            await server.setPreviewCancellationResponse(nil)
            let flow = ESIMFlowState(detail: detail, seID: "se-a")
            flow.input = LPAInput(smdp: "smdp.example")
            flow.startDownload()
            let run = Task { await flow.run() }
            try await wait { flow.phase == .preview }

            let cancellation = Task { await flow.cancel() }
            await server.waitForPreviewRejection()
            XCTAssertTrue(flow.cancelling)
            XCTAssertEqual(flow.phase, .preview)
            XCTAssertNil(flow.failure)
            // A second tap or a late confirm must not resume a rejected download.
            await flow.cancel()
            await flow.send(.init(type: .confirm, accept: true))
            await server.emitRaw(response)
            await cancellation.value
            await run.value

            XCTAssertEqual(flow.phase, .cancelled)
            XCTAssertNil(flow.failure)
            XCTAssertFalse(flow.cancelling)
            XCTAssertEqual(detail.groups[0].profiles.count, 2)
            let commands = try await server.allMessages().map { try JSONDecoder().decode(DetailCommand.self, from: $0) }
            XCTAssertEqual(commands.map(\.type), ["start", "confirm"])
            XCTAssertEqual(commands.last?.accept, false)
        }
    }

    func testPreviewCancellationClosesUnresponsiveServerWithoutFailure() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        await server.setPreviewCancellationResponse(nil)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        flow.input = LPAInput(smdp: "smdp.example")
        flow.startDownload()
        let run = Task { await flow.run() }
        try await wait { flow.phase == .preview }

        await flow.cancel(gracePeriod: .milliseconds(50))
        await run.value
        XCTAssertEqual(flow.phase, .cancelled)
        XCTAssertNil(flow.failure)
        XCTAssertNil(flow.runID)
    }

    func testConfirmationCancellationStillSendsCancelWithoutFailure() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        flow.input = LPAInput(smdp: "smdp.example")
        flow.startDownload()
        let run = Task { await flow.run() }
        try await wait { flow.phase == .preview }
        await flow.send(.init(type: .confirm, accept: true))
        try await wait { flow.phase == .confirmation }

        await flow.cancel()
        await run.value
        XCTAssertEqual(flow.phase, .cancelled)
        XCTAssertNil(flow.failure)
        let commands = try await server.allMessages().map { try JSONDecoder().decode(DetailCommand.self, from: $0).type }
        XCTAssertEqual(commands, ["start", "confirm", "cancel"])
    }

    func testCancellationClosesSocketWhileSendIsSuspended() async throws {
        for cancelTask in [false, true] {
            let server = DetailFixtureServer(), detail = try await make(server)
            let flow = ESIMFlowState(detail: detail, seID: "se-a")
            flow.input = LPAInput(smdp: "smdp.example")
            flow.startDownload()
            let run = Task { await flow.run() }
            try await wait { flow.phase == .preview }

            await server.holdNextSocketSend()
            let cancellation = Task {
                await flow.cancel(gracePeriod: cancelTask ? .seconds(15) : .milliseconds(50))
            }
            await server.waitForHeldRequest()
            if cancelTask { cancellation.cancel() }

            // This fixture deliberately holds send even after close. The receive loop
            // must still terminate before send returns, on either timeout or task cancellation.
            try await wait { flow.phase == .cancelled }
            XCTAssertNil(flow.failure)
            await server.release()
            await cancellation.value
            await run.value
            XCTAssertEqual(flow.phase, .cancelled)
            XCTAssertNil(flow.failure)
            XCTAssertNil(flow.runID)
            XCTAssertFalse(flow.cancelling)
            XCTAssertEqual(detail.groups[0].profiles.count, 2)
        }
    }

    func testCancellationWhileConfirmationIsSendingCancelsSession() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        flow.input = LPAInput(smdp: "smdp.example")
        flow.startDownload()
        let run = Task { await flow.run() }
        try await wait { flow.phase == .preview }

        await server.holdNextSocketSend()
        let confirmation = Task { await flow.send(.init(type: .confirm, accept: true)) }
        await server.waitForHeldRequest()
        XCTAssertTrue(flow.sending)
        XCTAssertEqual(flow.phase, .preview)

        await flow.cancel()
        await server.release()
        await confirmation.value
        await run.value

        XCTAssertEqual(flow.phase, .cancelled)
        XCTAssertNil(flow.failure)
        XCTAssertNil(flow.runID)
        XCTAssertFalse(flow.sending)
        let commands = try await server.allMessages().map { try JSONDecoder().decode(DetailCommand.self, from: $0).type }
        XCTAssertEqual(commands, ["start", "cancel"])
    }

    func testTransferIncludesUserInputSourceDeletionAndSourceRefresh() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-b")

        await flow.loadSources()
        flow.selectSource(try XCTUnwrap(flow.sources.first))
        await flow.loadProfiles()
        flow.selectProfile(try XCTUnwrap(flow.profiles.first))
        flow.startTransfer()
        let run = Task { await flow.run() }
        try await wait { flow.phase == .userInput }
        await flow.send(.init(type: .sourceDeletion, accept: true))
        XCTAssertEqual(flow.phase, .userInput)
        await flow.send(.init(type: .userInput, accept: true, response: "1234"))
        try await wait { flow.phase == .sourceDeletion }
        XCTAssertThrowsError(try flow.consume(event(#"{"type":"source_deletion","iccid":"8901"}"#)))
        await flow.send(.init(type: .sourceDeletion, accept: true))
        await flow.send(.init(type: .sourceDeletion, accept: true))
        await run.value
        XCTAssertEqual(flow.phase, .completed)
        let requests = await server.allRequests()
        XCTAssertTrue(requests.contains { $0.url?.path.hasSuffix("/modems/device-2") == true })
        let messages = await server.allMessages()
        let start = try JSONDecoder().decode(DetailStart.self, from: XCTUnwrap(messages.first))
        XCTAssertEqual(start.seId, "se-b")
        XCTAssertEqual(messages.count, 3)
    }

    func testInterruptedTransferReconcilesOnlyItsOriginatingSession() async throws {
        enum Interruption: CaseIterable { case viewDisappeared, taskCancelled, userCancelled, sessionReplaced }
        for interruption in Interruption.allCases {
            let server = DetailFixtureServer(), detail = try await make(server)
            let flow = ESIMFlowState(detail: detail, seID: "se-b")
            await flow.loadSources()
            flow.selectSource(try XCTUnwrap(flow.sources.first { $0.type == .modem }))
            await flow.loadProfiles()
            flow.selectProfile(try XCTUnwrap(flow.profiles.first))
            flow.startTransfer()
            let run = Task { await flow.run() }
            try await wait { flow.phase == .userInput }
            let pendingRead: Task<Void, Never>?
            if interruption == .viewDisappeared {
                await server.holdNext("/esim-profiles")
                pendingRead = Task { await detail.load() }
                await server.waitForHeldRequest()
                await server.setProfilesData(Data(#"{"ses":[]}"#.utf8))
            } else { pendingRead = nil }
            let before = await server.allRequests().count
            switch interruption {
            case .viewDisappeared:
                flow.interrupt()
                run.cancel()
            case .taskCancelled:
                run.cancel()
            case .userCancelled:
                await flow.cancel()
            case .sessionReplaced:
                detail.session.stop()
            }
            await run.value
            if let pendingRead {
                await server.release()
                await pendingRead.value
                XCTAssertTrue(detail.groups.isEmpty, "An earlier profile read must not overwrite the refreshed inventory")
            }
            await flow.run()

            let requests = await server.allRequests().dropFirst(before)
            let expected = interruption == .sessionReplaced ? 0 : 1
            for suffix in ["/modems/device-1", "/modems/device-1/esim-profiles", "/modems/device-2"] {
                XCTAssertEqual(requests.filter { $0.url?.path.hasSuffix(suffix) == true }.count, expected,
                               "\(interruption): \(suffix)")
            }
            XCTAssertTrue(requests.allSatisfy { $0.httpMethod == "GET" })
            let commands = try await server.allMessages().map { try JSONDecoder().decode(DetailCommand.self, from: $0).type }
            XCTAssertEqual(commands, interruption == .userCancelled ? ["start", "cancel"] : ["start"])
        }
    }

    func testUnknownMessagesAndLateTerminalEvents() async throws {
        let detail = try await make(), flow = ESIMFlowState(detail: detail, seID: "se-a")
        flow.input = LPAInput(smdp: "smdp.example"); flow.startDownload()
        XCTAssertThrowsError(try flow.consume(event(#"{"type":"unexpected"}"#)))
        XCTAssertThrowsError(try flow.consume(event(#"{"type":"preview"}"#)))
        try flow.consume(event(#"{"type":"completed","notificationPending":true,"recordNotSaved":true}"#))
        try flow.consume(event(#"{"type":"error","message":"late"}"#))
        XCTAssertEqual(flow.phase, .completed)
        XCTAssertTrue(flow.notificationPending)
        XCTAssertTrue(flow.recordNotSaved)
    }

    func testSIMApplicationMessagesAndResponseTypes() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let sim = SIMApplicationState(session: detail.session, modemID: detail.modemID)
        let task = Task { await sim.observe() }
        try await wait { sim.available }
        sim.open()
        await sim.send(.init(type: "menu_selection", itemId: 2))
        try await wait { if case .input = sim.page { true } else { false } }
        for (type, json) in [
            ("display_text", #"{"type":"display_text","text":"hello"}"#),
            ("input", #"{"type":"input","text":"secret","hideInput":true,"minLength":1,"maxLength":8}"#),
            ("inkey", #"{"type":"inkey","yesNo":true}"#),
            ("confirm", #"{"type":"confirm","command":"send_sms"}"#),
            ("menu", #"{"type":"menu","kind":"select-item","items":[{"id":2,"label":"More"}]}"#)
        ] {
            try sim.consume(JSONDecoder().decode(SIMApplicationMessage.self, from: Data(json.utf8)))
            XCTAssertNotNil(sim.page, type); XCTAssertTrue(sim.presented, type)
        }
        await sim.send(.init(type: "input_response", text: "1234"))
        await sim.send(.init(type: "inkey_response", text: "Y"))
        await sim.send(.init(type: "confirm_response", accepted: false))
        sim.stop(); await task.value
        XCTAssertFalse(sim.available); XCTAssertNil(sim.page); XCTAssertTrue(sim.input.isEmpty)
        let commands = try await server.allMessages().map { try JSONDecoder().decode(DetailCommand.self, from: $0).type }
        XCTAssertTrue(commands.contains("input_response")); XCTAssertTrue(commands.contains("inkey_response")); XCTAssertTrue(commands.contains("confirm_response"))
    }

    func testNotificationsRetainFullSequenceAndScopedPaths() async throws {
        let server = DetailFixtureServer(scenario: .notifications), detail = try await make(server)
        let state = ESIMNotificationsState(session: detail.session, modemID: detail.modemID)
        await state.load()
        let item = try XCTUnwrap(state.groups.first?.notifications.first)
        XCTAssertEqual(item.sequenceNumber, "18446744073709551615")
        await state.perform(item, delete: false)
        XCTAssertEqual(state.groups.flatMap(\.notifications).count, 5)
        await state.perform(item, delete: true)
        let remaining = state.groups.flatMap(\.notifications)
        XCTAssertEqual(remaining.count, 4)
        XCTAssertFalse(remaining.contains { $0.id == item.id })
        XCTAssertTrue(remaining.contains { $0.seId == "se-b" && $0.sequenceNumber == item.sequenceNumber })
        let requests = await server.allRequests()
        XCTAssertTrue(requests.contains { $0.httpMethod == "POST" && $0.url?.path.hasSuffix("/secure-elements/se-a/notifications/18446744073709551615/deliveries") == true })
        XCTAssertTrue(requests.contains { $0.httpMethod == "DELETE" && $0.url?.path.hasSuffix("/secure-elements/se-a/notifications/18446744073709551615") == true })
    }

    func testInterruptedNotificationRefreshDoesNotPublishSavedMessage() async throws {
        for cancelling in [false, true] {
            let server = DetailFixtureServer(scenario: .notifications)
            let detail = try await make(server)
            let state = ESIMNotificationsState(session: detail.session, modemID: detail.modemID)
            await state.load()
            let item = try XCTUnwrap(state.groups.first?.notifications.first)
            await server.holdNext("/notifications")
            let operation = Task { await state.perform(item, delete: false) }
            await server.waitForHeldRequest()

            if cancelling { operation.cancel() }
            else { state.clear() }
            await server.release()
            await operation.value

            XCTAssertNil(state.message)
            XCTAssertFalse(state.busy)
            XCTAssertNil(state.failure)
            if !cancelling {
                XCTAssertTrue(state.groups.isEmpty)
                XCTAssertFalse(state.loaded)
            }
        }
    }

    func testUnknownHandshake401PreservesBackendAccess() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let other = try await make(host: "other.example")
        await server.setStatus("/esim-downloads/sessions", 401)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        flow.input = LPAInput(smdp: "smdp.example")
        flow.startDownload()
        await flow.run()
        // A handshake status has no verified Problem Details type to revoke login.
        XCTAssertEqual(flow.phase, .failed)
        XCTAssertEqual(flow.failure?.status, 401)
        XCTAssertEqual(flow.failure?.code, "socket_handshake")
        XCTAssertEqual(detail.session.authentication, .notRequired)
        XCTAssertEqual(detail.session.modems.count, 2)
        XCTAssertEqual(other.session.modems.count, 2)
    }

    func testMalformedStreamAndExplicitInterruption() async throws {
        for malformed in [true, false] {
            let server = DetailFixtureServer(), detail = try await make(server)
            let flow = ESIMFlowState(detail: detail, seID: "se-a")
            flow.input = LPAInput(smdp: "smdp.example")
            flow.startDownload()
            let run = Task { await flow.run() }
            try await wait { flow.phase == .preview }
            if malformed { await server.emitRaw("invalid json") }
            else { flow.interrupt(); detail.session.stop() }
            await run.value
            XCTAssertEqual(flow.phase, .failed)
            XCTAssertNotNil(flow.failure)
            let commands = try await server.allMessages().map { try JSONDecoder().decode(DetailCommand.self, from: $0).type }
            XCTAssertEqual(commands.filter { $0 == "start" }.count, 1)
        }
    }

    func testReplacedWebsheetIgnoresPreviousCallbackResult() async throws {
        let sheet = try event(#"{"type":"websheet","websheet":{"id":"sheet","embedUrl":"/api/v1/websheets/sheet","url":"https://carrier.example","method":"POST"}}"#)
        for status in [204, 503] {
            let server = DetailFixtureServer()
            let flow = ESIMFlowState(detail: try await make(server), seID: "se-a")
            await flow.loadSources()
            flow.selectSource(try XCTUnwrap(flow.sources.first))
            await flow.loadProfiles()
            flow.selectProfile(try XCTUnwrap(flow.profiles.first))
            flow.startTransfer()
            try flow.consume(sheet)

            await server.setStatus("/callback", status)
            await server.holdNext("/callback")
            let reply = Task { await flow.completeWebsheet(CarrierCallback(event: "finishFlow")) }
            await server.waitForHeldRequest()
            try flow.consume(sheet)
            XCTAssertFalse(flow.sending, "The new page must be ready for its own callback")
            await server.release()
            await reply.value

            XCTAssertEqual(flow.phase, .websheet)
            XCTAssertNil(flow.failure)
            XCTAssertFalse(flow.sending)
        }
    }

    func testTransferWebsheetCallbackUsesBackendAuthenticationBoundary() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")

        await flow.loadSources()
        flow.selectSource(try XCTUnwrap(flow.sources.first))
        await flow.loadProfiles()
        flow.selectProfile(try XCTUnwrap(flow.profiles.first))
        flow.startTransfer()
        try flow.consume(event(#"{"type":"websheet","websheet":{"id":"sheet","embedUrl":"/api/v1/websheets/sheet","url":"https://carrier.example","method":"POST"}}"#))
        XCTAssertEqual(flow.phase, .websheet)
        await flow.completeWebsheet(CarrierCallback(event: "finishFlow", nextAction: "acquireConfiguration"))
        XCTAssertEqual(flow.phase, .progress)
        let requests = await server.allRequests()
        let callback = try XCTUnwrap(requests.first { $0.url?.path.hasSuffix("/websheets/sheet/callback") == true })
        XCTAssertEqual(callback.httpMethod, "POST")
        XCTAssertEqual(callback.url?.path, "/prefix/api/v1/websheets/sheet/callback")

        try flow.consume(event(#"{"type":"websheet","websheet":{"id":"next","embedUrl":"/api/v1/websheets/next","url":"https://carrier.example","method":"POST"}}"#))
        detail.session.stop()
        await flow.completeWebsheet(CarrierCallback(event: "finishFlow"))
        let lateRequests = await server.allRequests().dropFirst(requests.count)
        XCTAssertFalse(lateRequests.contains { $0.url?.path.hasSuffix("/callback") == true })
    }

    func testTransferWebsheetSurvivesIntermediateCallbacksAndDownloadProgress() async throws {
        let server = DetailFixtureServer(), detail = try await make(server)
        let flow = ESIMFlowState(detail: detail, seID: "se-a")
        await flow.loadSources()
        flow.selectSource(try XCTUnwrap(flow.sources.first))
        await flow.loadProfiles()
        flow.selectProfile(try XCTUnwrap(flow.profiles.first))
        flow.startTransfer()
        try flow.consume(event(#"{"type":"websheet","websheet":{"id":"sheet","embedUrl":"/api/v1/websheets/sheet","url":"https://carrier.example","method":"POST"}}"#))

        for name in ["deleteToken", "checkProfileServiceStatus", "profileReadyWithActivationCode", "profileReadyWithDefaultSmdp"] {
            await flow.completeWebsheet(CarrierCallback(event: name))
            XCTAssertEqual(flow.phase, .websheet, name)
            XCTAssertEqual(flow.websheet?.id, "sheet", name)
        }
        try flow.consume(event(#"{"type":"progress","stage":"downloading"}"#))
        XCTAssertEqual(flow.phase, .websheet)
        XCTAssertEqual(flow.stage, .downloading)
        XCTAssertEqual(flow.websheet?.id, "sheet")

        await flow.completeWebsheet(CarrierCallback(event: "finishFlow"))
        XCTAssertEqual(flow.phase, .progress)
        XCTAssertNil(flow.websheet)
    }

    func testExpiredOrEmptyReminderCannotSubmit() {
        let future = Date().addingTimeInterval(3600)
        XCTAssertFalse(ReminderSubmission(scheduledAt: .distantPast, repeatDays: nil, content: "Renew").isValid())
        XCTAssertFalse(ReminderSubmission(scheduledAt: future, repeatDays: 0, content: "Renew").isValid())
        XCTAssertFalse(ReminderSubmission(scheduledAt: future, repeatDays: 3651, content: "Renew").isValid())
        XCTAssertFalse(ReminderSubmission(scheduledAt: future, repeatDays: nil, content: " ").isValid())
        XCTAssertTrue(ReminderSubmission(scheduledAt: future, repeatDays: 3650, content: "Renew").isValid())
    }

    func testWebsheetAndHTTPPathsPreservePrefixAndRejectOtherOrigins() async throws {
        let config = try testConfiguration()
        let api = BackendAPI(configuration: BackendConfiguration(name: "Proxy", address: try BackendAddress.normalize("https://proxy.example/sigmo")), transport: { _ in .init(data: Data(), status: 204) })
        let request = try api.makeRequest(["modems", "one/two ?", "secure-elements", "a/b"], token: "secret")
        XCTAssertTrue(request.url!.absoluteString.hasSuffix("/modems/one%2Ftwo%20%3F/secure-elements/a%2Fb"))
        XCTAssertEqual(request.value(forHTTPHeaderField: "Authorization"), "Bearer secret")
        let sheet = CarrierWebsheet(id: "sheet", embedUrl: "/api/v1/websheets/sheet", title: nil, url: "https://carrier.example", method: "GET")
        let url = try CarrierWebsheetAddress.url(sheet, api: api)
        XCTAssertEqual(url.path, "/sigmo/api/v1/websheets/sheet")
        XCTAssertNil(url.query)
        let evil = CarrierWebsheet(id: "sheet", embedUrl: "https://evil.example/api/v1/websheets/sheet", title: nil, url: "https://carrier.example", method: "GET")
        XCTAssertThrowsError(try CarrierWebsheetAddress.url(evil, api: api))
        XCTAssertNotEqual(config.id, api.backendID)
    }
}

private struct DetailWiFiPayload: Decodable { let enabled: Bool; let underlay: WiFiUnderlay }
private struct DetailStart: Decodable { let seId: String; let activationCode: String? }
private struct DetailCommand: Decodable { let type: String; let accept: Bool? }
