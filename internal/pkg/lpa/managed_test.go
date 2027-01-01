package lpa

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/damonto/euicc-go/driver"
	euicclpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/sigmo/internal/pkg/settings"
)

type localCard struct {
	fakeSmartCardChannel
	aid []byte
}

func (*localCard) ManagedReader() bool { return true }

func (c *localCard) OpenLogicalChannel(ctx context.Context, aid []byte) (byte, error) {
	c.aid = bytes.Clone(aid)
	return c.fakeSmartCardChannel.OpenLogicalChannel(ctx, aid)
}

func localTarget(m *modem.Modem) poolTarget {
	return poolTarget{se: defaultSE, poolSlot: currentPoolSlot(m, 1)}
}

func TestManagedLeaseFollowsSocketLifetime(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m := &modem.Modem{EquipmentIdentifier: t.Name()}
	p := &Pool{store: settings.NewMemoryStore(settings.Default())}
	for _, invalidate := range []bool{false, true} {
		card := &localCard{}
		lease, err := p.acquireManaged(ctx, localTarget(m), func(context.Context) (driver.SmartCardChannel, error) {
			return card, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if lease.Reader() != (modem.CardReader{Slot: 1, Managed: true}) || !bytes.Equal(card.aid, euicclpa.GSMAISDRApplicationAID) {
			t.Fatal("local lease did not select the standard ISD-R on the reserved slot")
		}
		if err := p.invalidateSIMSlot(ctx, m, 1); err != nil {
			t.Fatal(err)
		}
		if err := lease.ctx.Err(); err != nil {
			t.Fatalf("SIM withdrawal canceled an active local lease: %v", err)
		}
		if invalidate {
			if err := lease.Invalidate(); err != nil {
				t.Fatal(err)
			}
		}
		if err := lease.Close(); err != nil {
			t.Fatal(err)
		}
		if card.disconnects != 1 || card.closeLogicalChannels != 1 || len(p.operations) != 0 || len(p.entries) != 0 {
			t.Fatalf("session retained: disconnects=%d closes=%d operations=%d entries=%d", card.disconnects, card.closeLogicalChannels, len(p.operations), len(p.entries))
		}
	}
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestManagedLeaseRejectsChangedOwnershipAndNeverProbesOtherAIDs(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m := &modem.Modem{EquipmentIdentifier: t.Name()}
	p := &Pool{store: settings.NewMemoryStore(settings.Default())}
	physical := &fakeSmartCardChannel{}
	_, err := p.acquireManaged(ctx, localTarget(m), func(context.Context) (driver.SmartCardChannel, error) {
		return physical, nil
	})
	if !errors.Is(err, errSIMSlotChanged) || physical.disconnects != 1 {
		t.Fatalf("physical fallback: err=%v disconnects=%d", err, physical.disconnects)
	}
	opens := 0
	card := &localCard{fakeSmartCardChannel: fakeSmartCardChannel{openLogicalChannelErr: modem.ErrAIDNotSupported}}
	_, err = p.acquireManaged(ctx, localTarget(m), func(context.Context) (driver.SmartCardChannel, error) {
		opens++
		return card, nil
	})
	if !errors.Is(err, modem.ErrAIDNotSupported) || opens != 1 || card.disconnects != 1 || len(p.failures) != 0 {
		t.Fatalf("local SELECT error: err=%v opens=%d disconnects=%d failures=%d", err, opens, card.disconnects, len(p.failures))
	}
	release, err := m.ReserveSIMSlot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestManagedLeaseShutdownCancelsAndWaits(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m := &modem.Modem{EquipmentIdentifier: t.Name()}
	p := &Pool{store: settings.NewMemoryStore(settings.Default())}
	card := &localCard{}
	lease, err := p.acquireManaged(ctx, localTarget(m), func(context.Context) (driver.SmartCardChannel, error) { return card, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if _, err := lease.DownloadProfile(ctx, nil, nil); !errors.Is(err, modem.ErrProvisioningUnsupported) {
		t.Fatalf("download: %v", err)
	}
	if _, err := lease.Discovery(ctx, ""); !errors.Is(err, modem.ErrProvisioningUnsupported) {
		t.Fatalf("discovery: %v", err)
	}
	stop, abort := context.WithCancel(ctx)
	abort()
	if err := p.Close(stop); !errors.Is(err, context.Canceled) {
		t.Fatalf("pool did not wait for lease: %v", err)
	}
	if !errors.Is(context.Cause(lease.ctx), errPoolClosed) {
		t.Fatal("local operation not canceled")
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if card.closeLogicalChannels != 1 || card.disconnects != 1 {
		t.Fatalf("unexpected release: close=%d disconnects=%d", card.closeLogicalChannels, card.disconnects)
	}
}

func TestManagedLeaseRejectsReplacementActivation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m := &modem.Modem{EquipmentIdentifier: t.Name(), SIM: &modem.SIM{Identifier: "same-iccid"}}
	p := &Pool{store: settings.NewMemoryStore(settings.Default())}
	stale := localTarget(m)
	release, err := m.ReserveSIMSlot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.InvalidateSIMActivation()
	release()
	_, err = p.acquireManaged(ctx, stale, func(context.Context) (driver.SmartCardChannel, error) {
		t.Fatal("opened a channel for a stale target")
		return nil, nil
	})
	if !errors.Is(err, errSIMSlotChanged) {
		t.Fatalf("stale discovery: %v", err)
	}
	card := &localCard{}
	_, err = p.acquireManaged(ctx, localTarget(m), func(context.Context) (driver.SmartCardChannel, error) {
		m.InvalidateSIMActivation()
		return card, nil
	})
	if !errors.Is(err, errSIMSlotChanged) || card.disconnects != 1 || len(p.operations) != 0 {
		t.Fatalf("stale open: err=%v disconnects=%d operations=%d", err, card.disconnects, len(p.operations))
	}
	lease, err := p.acquireManaged(ctx, localTarget(m), func(context.Context) (driver.SmartCardChannel, error) {
		return &localCard{}, nil
	})
	if err != nil {
		t.Fatalf("acquire replacement: %v", err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestManagedLeaseStopsOnModemRetirement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m := &modem.Modem{EquipmentIdentifier: t.Name()}
	p := &Pool{store: settings.NewMemoryStore(settings.Default())}
	card := &localCard{}
	lease, err := p.acquireManaged(ctx, localTarget(m), func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p.retire(ctx, m)
	if _, err := lease.EID(); !errors.Is(err, ErrModemRetired) {
		t.Fatalf("read after retirement: %v", err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if card.disconnects != 1 || card.closeLogicalChannels != 0 {
		t.Fatalf("retired modem cleanup: disconnect=%d close=%d", card.disconnects, card.closeLogicalChannels)
	}
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

type provisioningCard struct {
	localCard
	probes   int
	commands [][]byte
	probeErr error
}

func (c *provisioningCard) CheckProvisioning(ctx context.Context) error {
	c.probes++
	return errors.Join(c.probeErr, ctx.Err())
}

func (c *provisioningCard) Transmit(ctx context.Context, cmd []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.commands = append(c.commands, bytes.Clone(cmd))
	if bytes.Equal(cmd, []byte{0x81, 0xe2, 0x91, 0, 6, 0xbf, 0x3e, 3, 0x5c, 1, 0x5a, 0}) {
		data := append([]byte{0xbf, 0x3e, 18, 0x5a, 16}, bytes.Repeat([]byte{0x89}, 16)...)
		return append(data, 0x90, 0), nil
	}
	if len(cmd) >= 7 && bytes.Equal(cmd[5:7], []byte{0xbf, 0x32}) {
		return []byte{0xbf, 0x32, 3, 0x80, 1, 0, 0x90, 0}, nil
	}
	// Stop authentication before any real SM-DP+ or SM-DS contact.
	return nil, errInventoryCard
}

func TestManagedDisableApprovedSource(t *testing.T) {
	ctx := t.Context()
	m := &modem.Modem{EquipmentIdentifier: t.Name()}
	pool := &Pool{store: settings.NewMemoryStore(settings.Default())}
	card := &provisioningCard{}
	lease, err := pool.acquireManaged(ctx, localTarget(m), func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	id := sgp22.ICCID(bytes.Repeat([]byte{0x98}, 10))
	const eid = "89898989898989898989898989898989"
	approved := WithDeletionApproval(ctx, id.String())
	for _, invalid := range []context.Context{
		approved,
		WithTransferTarget(ctx, CardIdentity{Reader: modem.CardReader{Slot: 1, Managed: true}, EID: eid}),
		WithTransferTarget(WithDeletionApproval(ctx, "other"), CardIdentity{Reader: modem.CardReader{Slot: 1, Managed: true}, EID: eid}),
		WithTransferTarget(approved, CardIdentity{Reader: modem.CardReader{Slot: 2, Managed: true}, EID: eid}),
		WithTransferTarget(approved, CardIdentity{Reader: modem.CardReader{Slot: 1, Managed: true}, EID: "89000000000000000000000000000001"}),
	} {
		if err := lease.DisableSource(invalid, id); err == nil {
			t.Fatal("disabled a source without matching transfer, approval and EID")
		}
	}
	if card.probes != 1 || len(card.commands) != 1 || card.commands[0][6] != 0x3e {
		t.Fatalf("only an EID read was expected before approval, got %x", card.commands)
	}
	if err := lease.DisableSource(WithTransferTarget(approved, CardIdentity{Reader: modem.CardReader{Slot: 1, Managed: true}, EID: eid}), id); err != nil {
		t.Fatal(err)
	}
	// The card reader owns SIM withdrawal and reoffer. Never request REFRESH.
	want := append([]byte{0x81, 0xe2, 0x91, 0, 20, 0xbf, 0x32, 17, 0xa0, 12, 0x5a, 10}, id...)
	want = append(want, 0x81, 1, 0, 0)
	if card.probes != 2 || len(card.commands) != 3 || !bytes.Equal(card.commands[0], card.commands[1]) || !bytes.Equal(card.commands[2], want) {
		t.Fatalf("expected a fresh EID read and one disable, got %x", card.commands)
	}
}

func TestManagedProvisioningOnLeasedChannel(t *testing.T) {
	ctx := t.Context()
	m := &modem.Modem{EquipmentIdentifier: t.Name()}
	pool := &Pool{store: settings.NewMemoryStore(settings.Default())}
	card := &provisioningCard{}
	lease, err := pool.acquireManaged(ctx, localTarget(m), func(context.Context) (driver.SmartCardChannel, error) {
		return card, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	const imei = "123456789012345"
	ac := &euicclpa.ActivationCode{SMDP: &url.URL{Scheme: "https", Host: "example.invalid"}}
	opts := &euicclpa.DownloadOptions{Device: euicclpa.DeviceInfo{IMEI: imei}}
	if _, err := lease.DownloadProfile(ctx, ac, opts); !errors.Is(err, errInventoryCard) {
		t.Fatalf("download: %v", err)
	}
	if _, err := lease.Discovery(ctx, imei); !errors.Is(err, errInventoryCard) {
		t.Fatalf("discovery: %v", err)
	}
	if card.probes != 2 || len(card.commands) != 3 {
		t.Fatalf("probes=%d commands=%x", card.probes, card.commands)
	}
	for _, cmd := range card.commands {
		if !bytes.Equal(cmd, []byte{0x81, 0xe2, 0x91, 0, 3, 0xbf, 0x20, 0, 0}) {
			t.Fatalf("expected EUICCInfo1, got %x", cmd)
		}
	}
	card.probeErr = modem.ErrSIMActivationChanged
	if _, err := lease.DownloadProfile(ctx, ac, opts); !errors.Is(err, modem.ErrSIMActivationChanged) {
		t.Fatalf("stale activation: %v", err)
	}
	if card.probes != 3 || len(card.commands) != 3 {
		t.Fatal("download continued after losing the original activation")
	}
}

func TestTransferTargetCheckedOnAcquisition(t *testing.T) {
	device := &modem.Modem{PrimarySIMSlot: 1}
	pool := newInventoryPool()
	pool.addInventoryCard(device, 1, SEIDDefault, &inventoryCard{eid: 0x89})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	const eid = "89898989898989898989898989898989"
	for _, target := range []context.Context{
		WithTransferTarget(ctx, CardIdentity{Reader: modem.CardReader{Slot: 1, Managed: true}, EID: eid}),
		WithTransferTarget(ctx, CardIdentity{Reader: modem.CardReader{Slot: 2}, EID: eid}),
		WithTransferTarget(ctx, CardIdentity{Reader: modem.CardReader{Slot: 1}, EID: ""}),
		WithTransferTarget(ctx, CardIdentity{Reader: modem.CardReader{Slot: 1}, EID: "89000000000000000000000000000001"}),
	} {
		if l, err := pool.Acquire(target, device, SEIDDefault); err == nil || l != nil {
			t.Fatal("accepted changed reader or EID")
		}
	}
	l, err := pool.Acquire(WithTransferTarget(ctx, CardIdentity{Reader: modem.CardReader{Slot: 1}, EID: eid}), device, SEIDDefault)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}
