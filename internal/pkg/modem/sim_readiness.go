package modem

import (
	"strings"

	devicewwan "github.com/damonto/sigmo/internal/pkg/modem/wwan"
	wwanmodem "github.com/damonto/wwan-go/modem"
)

func activeSIMTargetReady(modem *Modem, target SIMTarget) bool {
	if modem == nil {
		return false
	}
	snapshot := modem.Snapshot()
	return target.matchesIdentity(snapshot) && target.matchesKind(snapshot.SIMKind())
}

func (target SIMTarget) matchesKind(kind SIMKind) bool {
	if target.RequireEUICC {
		return kind == SIMKindEUICC
	}
	return !target.RequireClassified || kind != SIMKindUnknown
}

func (target SIMTarget) matchesIdentity(snapshot ModemSnapshot) bool {
	if (target.Slot != 0 && snapshot.PrimarySIMSlot != target.Slot) || snapshot.SIM == nil {
		return false
	}
	if snapshot.Status.SIM != wwanmodem.SIMStateReady &&
		(!target.AllowLocked || snapshot.Status.SIM != wwanmodem.SIMStateLocked) {
		return false
	}
	identifier := strings.TrimSpace(snapshot.SIM.Identifier)
	return identifier != "" && devicewwan.ICCIDMatches(identifier, target.ICCID)
}

func lockedSIMTargetReady(modem *Modem, target SIMTarget) bool {
	if modem == nil || !target.AllowLocked || strings.TrimSpace(target.ICCID) == "" {
		return false
	}
	snapshot := modem.Snapshot()
	if snapshot.Status.SIM != wwanmodem.SIMStateLocked || snapshot.SIM == nil ||
		strings.TrimSpace(snapshot.SIM.Identifier) != "" {
		return false
	}
	return target.matchesKind(snapshot.SIMKind())
}

func shouldRefreshSIMClassification(modem *Modem, target SIMTarget) bool {
	if modem == nil || modem.core == nil || !targetRequiresClassification(target) {
		return false
	}
	snapshot := modem.Snapshot()
	return target.matchesIdentity(snapshot) && snapshot.SIMKind() == SIMKindUnknown
}

func targetRequiresClassification(target SIMTarget) bool {
	return target.RequireClassified || target.RequireEUICC
}
