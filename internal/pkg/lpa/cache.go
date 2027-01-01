package lpa

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/modem/wwan"
	"github.com/damonto/wwan-go/qcom"
)

// cardReadCache is accessed under the pool entry's lease.
type cardReadCache struct {
	identity modem.SIMIdentity
	eid      *string
	profiles []*sgp22.ProfileInfo
	info     *Info
}

func (c *cardReadCache) invalidateProfileData() {
	if c == nil {
		return
	}
	// The card may have changed even if the operation returns a transport error.
	c.profiles = nil
	c.info = nil
}

func (c *cardReadCache) invalidateInfo() {
	if c != nil {
		c.info = nil
	}
}

// ProfileInventory is the EID and installed profiles of one secure element.
type ProfileInventory struct {
	SE       SE
	EID      string
	Profiles []*sgp22.ProfileInfo
}

// ProfileInventories returns the installed profiles for the active SIM's secure elements.
func (p *Pool) ProfileInventories(ctx context.Context, m *modem.Modem) ([]ProfileInventory, error) {
	return readCards(ctx, p, m, func(se SE, cache *cardReadCache) (ProfileInventory, bool) {
		if cache.eid == nil || cache.profiles == nil {
			return ProfileInventory{}, false
		}
		return ProfileInventory{SE: se, EID: *cache.eid, Profiles: cloneProfiles(cache.profiles)}, true
	}, func(client *clientView, cache *cardReadCache) error {
		if _, err := cache.readEID(client); err != nil {
			return err
		}
		profiles, err := client.ListProfile(nil, nil)
		if err != nil {
			return fmt.Errorf("read profiles: %w", err)
		}
		cache.profiles = profiles
		return nil
	})
}

// SecureElementInfo is the card information for one secure element.
type SecureElementInfo struct {
	SE   SE
	Info Info
}

// EUICCInfo returns the card information for the active SIM's secure elements.
func (p *Pool) EUICCInfo(ctx context.Context, m *modem.Modem) ([]SecureElementInfo, error) {
	return readCards(ctx, p, m, func(se SE, cache *cardReadCache) (SecureElementInfo, bool) {
		if cache.info == nil {
			return SecureElementInfo{}, false
		}
		info := *cache.info
		info.Certificates = slices.Clone(info.Certificates)
		return SecureElementInfo{SE: se, Info: info}, true
	}, func(client *clientView, cache *cardReadCache) error {
		eid, err := cache.readEID(client)
		if err != nil {
			return err
		}
		info, err := client.readInfo(eid)
		if err != nil {
			return err
		}
		cache.info = info
		return nil
	})
}

func (c *cardReadCache) readEID(client *clientView) (string, error) {
	if c.eid != nil {
		return *c.eid, nil
	}
	rawEID, err := client.EID()
	if err != nil {
		return "", fmt.Errorf("read EID: %w", err)
	}
	eid := hex.EncodeToString(rawEID)
	c.eid = &eid
	return eid, nil
}

func readCards[T any](ctx context.Context, p *Pool, m *modem.Modem, cached func(SE, *cardReadCache) (T, bool), load func(*clientView, *cardReadCache) error) ([]T, error) {
	if p == nil {
		return nil, errPoolRequired
	}
	if m == nil {
		return nil, errors.New("modem is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.Retired() || m.SIMReloadPending() {
		return nil, ErrModemRetired
	}
	identity := m.SIMIdentity()
	targets, err := p.targets(ctx, m)
	if err != nil {
		return nil, fmt.Errorf("discover eUICC secure elements: %w", err)
	}
	results := make([]T, 0, len(targets))
	for _, target := range targets {
		item, err := readTarget(ctx, p, m, target, identity, cached, load)
		if err != nil {
			return nil, fmt.Errorf("read secure element %s: %w", target.se.ID, err)
		}
		results = append(results, item)
	}
	if m.Retired() || m.SIMReloadPending() {
		return nil, ErrModemRetired
	}
	if m.SIMIdentity() != identity {
		return nil, errSIMSlotChanged
	}
	return results, nil
}

func readTarget[T any](ctx context.Context, p *Pool, m *modem.Modem, target poolTarget, identity modem.SIMIdentity, cached func(SE, *cardReadCache) (T, bool), load func(*clientView, *cardReadCache) error) (result T, err error) {
	if target.entry != nil {
		return readCard(ctx, target.entry, identity, target.se, cached, load)
	}
	// A managed reader can update its directory independently of a SIM change. Use
	// the current snapshot without retaining it beyond this operation.
	client, err := p.acquireTarget(ctx, target)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, client.Close()) }()
	if m.SIMIdentity() != identity {
		return result, errSIMSlotChanged
	}
	var snapshot cardReadCache
	if err := load(&client.clientView, &snapshot); err != nil {
		return result, err
	}
	result, _ = cached(target.se, &snapshot)
	return result, ctx.Err()
}

func readCard[T any](ctx context.Context, entry *poolEntry, identity modem.SIMIdentity, se SE, cached func(SE, *cardReadCache) (T, bool), load func(*clientView, *cardReadCache) error) (result T, err error) {
	// The entry gate protects both cached data and profile mutations. A verified
	// cache hit needs no modem I/O and can proceed during unrelated SIM work.
	select {
	case <-ctx.Done():
		return result, ctx.Err()
	case <-entry.done:
		return result, entry.err
	case <-entry.gate:
	}
	if entry.cache.identity == identity && entry.key.modem.MatchesSIMActivation(identity) {
		item, ok := cached(se, &entry.cache)
		entry.gate <- struct{}{}
		if ok {
			if err := entry.checkPhysicalOwner(ctx); err != nil {
				return result, err
			}
			return item, entry.checkCardIdentity(ctx, identity)
		}
	} else {
		entry.gate <- struct{}{}
	}
	client, err := lease(ctx, entry)
	if err != nil {
		return result, fmt.Errorf("acquire LPA client: %w", err)
	}
	release := client.Close
	defer func() {
		if closeErr := release(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("release LPA client: %w", closeErr))
		}
	}()
	if err := entry.checkCardIdentity(ctx, identity); err != nil {
		return result, err
	}
	// Stage reads until the current activation has been verified again.
	cache := entry.cache
	if cache.identity != identity {
		cache = cardReadCache{identity: identity}
	}
	item, ok := cached(se, &cache)
	if !ok {
		err = load(&client.clientView, &cache)
		if err != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
			errors.Is(err, qcom.ErrClientIDRevoked) || errors.Is(err, qcom.QMIErrorInvalidClientID) || wwan.IsTerminalError(err)) {
			// An interrupted APDU may have left a pending response on this channel.
			release = client.Invalidate
			return result, err
		}
		if err == nil {
			item, _ = cached(se, &cache)
		}
	}
	if checkErr := entry.checkCardIdentity(ctx, identity); checkErr != nil {
		return result, errors.Join(err, checkErr)
	}
	entry.cache = cache
	return item, err
}

func (entry *poolEntry) checkCardIdentity(ctx context.Context, identity modem.SIMIdentity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-entry.done:
		return entry.err
	case <-entry.key.modem.Done():
		return ErrModemRetired
	default:
	}
	if entry.key.modem.SIMReloadPending() {
		return ErrModemRetired
	}
	if entry.key.modem.SIMIdentity() != identity || max(identity.Slot, 1) != uint32(entry.key.slot) {
		return errSIMSlotChanged
	}
	return nil
}

func cloneProfiles(profiles []*sgp22.ProfileInfo) []*sgp22.ProfileInfo {
	result := slices.Clone(profiles)
	for i, profile := range profiles {
		cloned := *profile
		cloned.ICCID = slices.Clone(profile.ICCID)
		cloned.ISDPAID = slices.Clone(profile.ISDPAID)
		cloned.Icon = slices.Clone(profile.Icon)
		cloned.ProfileOwner.PLMN = slices.Clone(profile.ProfileOwner.PLMN)
		cloned.ProfileOwner.GID1 = slices.Clone(profile.ProfileOwner.GID1)
		cloned.ProfileOwner.GID2 = slices.Clone(profile.ProfileOwner.GID2)
		cloned.NotificationConfigurationInfo = slices.Clone(profile.NotificationConfigurationInfo)
		for j, configuration := range profile.NotificationConfigurationInfo {
			clonedConfig := *configuration
			clonedConfig.ProfileManagementOperations = slices.Clone(configuration.ProfileManagementOperations)
			cloned.NotificationConfigurationInfo[j] = &clonedConfig
		}
		if profile.SMDPProprietaryData != nil {
			data := *profile.SMDPProprietaryData
			data.AdditionalFields = slices.Clone(data.AdditionalFields)
			for j, field := range data.AdditionalFields {
				data.AdditionalFields[j] = slices.Clone(field)
			}
			cloned.SMDPProprietaryData = &data
		}
		cloned.ServiceSpecificData = cloneExtensions(profile.ServiceSpecificData)
		cloned.NonStoredServiceSpecificData = cloneExtensions(profile.NonStoredServiceSpecificData)
		result[i] = &cloned
	}
	return result
}

func cloneExtensions(fields []sgp22.VendorExtension) []sgp22.VendorExtension {
	result := slices.Clone(fields)
	for i, field := range result {
		result[i].Data = slices.Clone(field.Data)
	}
	return result
}
