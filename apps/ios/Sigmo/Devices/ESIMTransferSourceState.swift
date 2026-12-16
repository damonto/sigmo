import Foundation
import Observation

@MainActor @Observable
final class ESIMTransferSourceState {
    var sourceIMEI = ""
    var sources: [TransferSource] = []
    private(set) var source: TransferSource?
    private(set) var profiles: [TransferProfile] = []
    var selectedProfile: TransferProfile?
    @ObservationIgnored private var profilesIMEI: String?

    var imei: String { sourceIMEI.trimmingCharacters(in: .whitespacesAndNewlines) }

    var ready: Bool {
        selectedProfile?.supported == true && profilesIMEI == imei &&
            (source?.requiresSourceImei != true || !imei.isEmpty)
    }

    func select(_ value: TransferSource?, modemID: String) {
        source = value
        sourceIMEI = value?.requiresSourceImei == true ? modemID : ""
        clearProfiles()
    }

    func clearProfiles() {
        profiles = []
        profilesIMEI = nil
        selectedProfile = nil
    }

    func receive(_ result: [TransferProfile], imei: String) {
        profiles = result.filter(\.supported)
        profilesIMEI = imei
    }

    func selectProfile(_ value: TransferProfile) {
        guard profilesIMEI == imei, let profile = profiles.first(where: { $0.id == value.id }) else { return }
        selectedProfile = profile
    }
}
