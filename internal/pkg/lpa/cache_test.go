package lpa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/damonto/euicc-go/bertlv"
	euicchttp "github.com/damonto/euicc-go/http"
	euicclpa "github.com/damonto/euicc-go/lpa"
	"github.com/damonto/euicc-go/sgp22"

	"github.com/damonto/sigmo/internal/pkg/modem"
	"github.com/damonto/wwan-go/qcom"
)

func TestPoolCachesCardReads(t *testing.T) {
	device := &modem.Modem{PrimarySIMSlot: 1}
	card := &inventoryCard{eid: 0x89, nickname: "original", freeSpace: 10}
	pool := newInventoryPool()
	pool.addInventoryCard(device, 1, SEIDDefault, card)

	// Concurrent callers share one list read even when the pool starts cold.
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			inventories, err := pool.ProfileInventories(t.Context(), device)
			if err != nil || len(inventories) != 1 || inventories[0].EID != strings.Repeat("89", 16) ||
				len(inventories[0].Profiles) != 1 || inventories[0].Profiles[0].ProfileNickname != "original" {
				t.Errorf("ProfileInventories() = %v, %v", inventories, err)
			}
		})
	}
	readers.Wait()
	assertCardReads(t, card, cardReads{eid: 1, profiles: 1})

	profiles := readInventory(t, pool, device).Profiles
	info := readCachedInfo(t, pool, device)
	profiles[0].ProfileNickname = "changed in caller"
	profiles[0].Icon[0] = 0
	profiles[0] = nil
	info.FreeSpace = 0
	info.Certificates[0] = "changed in caller"

	profiles = readInventory(t, pool, device).Profiles
	if len(profiles) != 1 || profiles[0].ProfileNickname != "original" || string(profiles[0].Icon) != "icon" {
		t.Fatalf("profiles after caller edit = %v", profiles)
	}
	info = readCachedInfo(t, pool, device)
	if info.EID != strings.Repeat("89", 16) || info.FreeSpace != 10 || info.Certificates[0] == "changed in caller" {
		t.Fatalf("Info() after caller edit = %+v", info)
	}
	assertCardReads(t, card, cardReads{eid: 1, profiles: 1, info: 1})
	client := acquireInventoryLease(t, pool, device, SEIDDefault)
	defer client.Close()
	if _, err := client.ListProfile(nil, nil); err != nil {
		t.Fatal(err)
	}
	assertCardReads(t, card, cardReads{eid: 1, profiles: 2, info: 1})
}

func TestCachedInventoryDuringSlotReservation(t *testing.T) {
	device := &modem.Modem{PrimarySIMSlot: 1, SIM: &modem.SIM{Identifier: "profile-a"}}
	pool := newInventoryPool()
	card := &inventoryCard{eid: 0x89, nickname: "original"}
	pool.addInventoryCard(device, 1, SEIDDefault, card)
	readInventory(t, pool, device)
	release, err := device.ReserveSIMSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if got, err := pool.ProfileInventories(ctx, device); err != nil || len(got) != 1 || got[0].EID != strings.Repeat("89", 16) {
		t.Fatalf("cached inventory with slot reserved = %v, %v", got, err)
	}
	device.InvalidateSIMActivation()
	if got, err := pool.ProfileInventories(ctx, device); got != nil || !errors.Is(err, errSIMSlotChanged) {
		t.Fatalf("stale inventory = %v, %v", got, err)
	}
	// After retiring the stale cache, fresh discovery must wait for the slot.
	ctx, cancel = context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if got, err := pool.ProfileInventories(ctx, device); got != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("inventory after activation change = %v, %v", got, err)
	}
}

func TestProfileWritesInvalidateCardCache(t *testing.T) {
	iccid := sgp22.ICCID(bytes.Repeat([]byte{0x98}, 10))
	ac := &euicclpa.ActivationCode{SMDP: &url.URL{Scheme: "https", Host: "example.invalid"}}
	opts := &euicclpa.DownloadOptions{Device: euicclpa.DeviceInfo{IMEI: "123456789012345"}}
	for _, test := range []struct {
		name string
		run  func(context.Context, *Lease) error
		fail bool
	}{
		{name: "rename", run: func(_ context.Context, l *Lease) error { return l.SetNickname(iccid, "updated") }},
		{name: "enable", run: func(_ context.Context, l *Lease) error { return l.EnableProfile(iccid, true) }},
		{name: "enable transport error", run: func(_ context.Context, l *Lease) error { return l.EnableProfile(iccid, true) }, fail: true},
		{name: "delete", run: func(ctx context.Context, l *Lease) error {
			return l.Delete(WithDeletionApproval(ctx, iccid.String()), iccid)
		}},
		{name: "delete followed by notification error", run: func(ctx context.Context, l *Lease) error {
			return l.Delete(WithDeletionApproval(ctx, iccid.String()), iccid)
		}, fail: true},
		{name: "download", run: func(ctx context.Context, l *Lease) error { return l.Download(ctx, ac, opts) }, fail: true},
		{name: "transfer download", run: func(ctx context.Context, l *Lease) error {
			_, err := l.DownloadProfile(ctx, ac, opts)
			return err
		}, fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			device := &modem.Modem{PrimarySIMSlot: 1}
			card := &inventoryCard{eid: 0x89, nickname: "original", freeSpace: 10}
			var wantErr error
			if test.fail {
				wantErr = errInventoryCard
				card.operationErr = wantErr
			}
			pool := newInventoryPool()
			pool.addInventoryCard(device, 1, SEIDDefault, card)
			readInventory(t, pool, device)
			readCachedInfo(t, pool, device)
			client := acquireInventoryLease(t, pool, device, SEIDDefault)
			err := test.run(t.Context(), client)
			if closeErr := client.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("profile operation error = %v, want %v", err, wantErr)
			}
			profileReads := 1
			if strings.HasPrefix(test.name, "delete") {
				profileReads++
			}
			assertCardReads(t, card, cardReads{eid: 1, profiles: profileReads, info: 1})

			card.nickname, card.freeSpace = "updated", 12
			if profiles := readInventory(t, pool, device).Profiles; len(profiles) != 1 || profiles[0].ProfileNickname != "updated" {
				t.Fatalf("profiles after write = %v", profiles)
			}
			if info := readCachedInfo(t, pool, device); info.FreeSpace != 12 {
				t.Fatalf("Info() after write = %+v", info)
			}
			assertCardReads(t, card, cardReads{eid: 1, profiles: profileReads + 1, info: 2})
		})
	}
}

func TestRemoveNotificationInvalidatesOnlyEUICCInfo(t *testing.T) {
	device := &modem.Modem{PrimarySIMSlot: 1}
	card := &inventoryCard{eid: 0x89, freeSpace: 10, operationErr: errInventoryCard}
	pool := newInventoryPool()
	pool.addInventoryCard(device, 1, SEIDDefault, card)
	readInventory(t, pool, device)
	if info := readCachedInfo(t, pool, device); info.FreeSpace != 10 {
		t.Fatalf("initial free space = %d, want 10", info.FreeSpace)
	}

	client := acquireInventoryLease(t, pool, device, SEIDDefault)
	err := client.RemoveNotificationFromList(1)
	if closeErr := client.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if !errors.Is(err, errInventoryCard) {
		t.Fatalf("RemoveNotificationFromList() error = %v, want %v", err, errInventoryCard)
	}
	assertCardReads(t, card, cardReads{eid: 1, profiles: 1, info: 1})

	readInventory(t, pool, device)
	if info := readCachedInfo(t, pool, device); info.FreeSpace != 11 {
		t.Fatalf("free space after notification removal = %d, want 11", info.FreeSpace)
	}
	assertCardReads(t, card, cardReads{eid: 1, profiles: 1, info: 2})
}

func TestCardReadRetiresInterruptedChannel(t *testing.T) {
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled, io.EOF, qcom.ErrClientIDRevoked, qcom.QMIErrorInvalidClientID} {
		t.Run(cause.Error(), func(t *testing.T) {
			device := &modem.Modem{PrimarySIMSlot: 1}
			pool := newInventoryPool()
			pool.addInventoryCard(device, 1, SEIDDefault, &inventoryCard{readErr: cause})
			key := currentPoolSlot(device, 1).elementKey(SEIDDefault)
			entry := pool.entry(key)
			closed := 0
			entry.client.shutdown = func() error { closed++; return nil }
			if _, err := pool.ProfileInventories(t.Context(), device); !errors.Is(err, cause) {
				t.Fatalf("ProfileInventories() error = %v, want %v", err, cause)
			}
			if pool.entry(key) != nil || closed != 1 {
				t.Fatalf("interrupted channel retained = %t, closed = %d", pool.entry(key) != nil, closed)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			release, err := device.ReserveSIMSlot(ctx)
			if err != nil {
				t.Fatalf("reserve slot after read: %v", err)
			}
			release()
		})
	}
}

func TestCardCacheRetriesFailedAndInterruptedReads(t *testing.T) {
	device := &modem.Modem{PrimarySIMSlot: 1}
	card := &inventoryCard{eid: 0x89, readErr: errInventoryCard}
	pool := newInventoryPool()
	pool.addInventoryCard(device, 1, SEIDDefault, card)

	if _, err := pool.ProfileInventories(t.Context(), device); !errors.Is(err, errInventoryCard) {
		t.Fatalf("ProfileInventories() error = %v, want %v", err, errInventoryCard)
	}
	if _, err := pool.EUICCInfo(t.Context(), device); !errors.Is(err, errInventoryCard) {
		t.Fatalf("Info() error = %v, want %v", err, errInventoryCard)
	}
	card.readErr = nil
	card.afterProfileRead = device.InvalidateSIMActivation
	if got, err := pool.ProfileInventories(t.Context(), device); got != nil || !errors.Is(err, errSIMSlotChanged) {
		t.Fatalf("ProfileInventories() during SIM change = %v, %v", got, err)
	}
	card.afterProfileRead = nil
	card.eid = 0x90
	// The refreshed activation opens a new logical channel to this card.
	if err := pool.invalidateSIMSlot(t.Context(), device, 1); err != nil {
		t.Fatal(err)
	}
	pool.addInventoryCard(device, 1, SEIDDefault, card)
	for range 2 {
		inventory := readInventory(t, pool, device)
		if inventory.EID != strings.Repeat("90", 16) || len(inventory.Profiles) != 0 {
			t.Fatalf("inventory after SIM change = %+v", inventory)
		}
		if info := readCachedInfo(t, pool, device); info.EID != strings.Repeat("90", 16) {
			t.Fatalf("Info() after SIM change = %+v", info)
		}
	}
	assertCardReads(t, card, cardReads{eid: 2, profiles: 3, info: 2})
}

func TestCardCacheIsScopedToModemSlotAndSecureElement(t *testing.T) {
	device := &modem.Modem{EquipmentIdentifier: "test-modem"}
	pool := newInventoryPool()
	pool.addInventoryCard(device, 1, SEID0, &inventoryCard{eid: 0x89})
	pool.addInventoryCard(device, 1, SEID1, &inventoryCard{eid: 0x90})

	assertEIDs := func(want ...string) {
		t.Helper()
		infos, err := pool.EUICCInfo(t.Context(), device)
		if err != nil || len(infos) != len(want) {
			t.Fatalf("EUICCInfo() = %v, %v, want EIDs %v", infos, err, want)
		}
		for i, card := range infos {
			if card.Info.EID != want[i] {
				t.Errorf("EUICCInfo() for %s: EID = %q, want %q", card.SE.ID, card.Info.EID, want[i])
			}
		}
	}
	assertEIDs(strings.Repeat("89", 16), strings.Repeat("90", 16))
	if err := pool.invalidateSIMSlot(t.Context(), device, 0); err != nil {
		t.Fatal(err)
	}
	device.PrimarySIMSlot = 2
	pool.addInventoryCard(device, 2, SEID0, &inventoryCard{eid: 0x91})
	assertEIDs(strings.Repeat("91", 16))
	device.PrimarySIMSlot = 1
	pool.addInventoryCard(device, 1, SEID0, &inventoryCard{eid: 0x92})
	assertEIDs(strings.Repeat("92", 16))

	// Registry retires the generation before publishing the removal event.
	if err := device.Close(); err != nil {
		t.Fatal(err)
	}
	pool.retire(t.Context(), device)
	if _, err := pool.Acquire(t.Context(), device, SEID0); !errors.Is(err, ErrModemRetired) {
		t.Fatalf("Acquire() on retired modem error = %v, want %v", err, ErrModemRetired)
	}
	device = &modem.Modem{PrimarySIMSlot: 1, EquipmentIdentifier: "test-modem"}
	pool.addInventoryCard(device, 1, SEID0, &inventoryCard{eid: 0x93})
	assertEIDs(strings.Repeat("93", 16))
}

func TestProfileInventoriesRejectsPartialResultAfterSIMChange(t *testing.T) {
	device := &modem.Modem{PrimarySIMSlot: 1}
	pool := newInventoryPool()
	first := &inventoryCard{eid: 0x89, nickname: "first"}
	second := &inventoryCard{eid: 0x90, nickname: "second", afterProfileRead: device.InvalidateSIMActivation}
	pool.addInventoryCard(device, 1, SEID0, first)
	pool.addInventoryCard(device, 1, SEID1, second)

	if got, err := pool.ProfileInventories(t.Context(), device); got != nil || !errors.Is(err, errSIMSlotChanged) {
		t.Fatalf("ProfileInventories() during SIM change = %v, %v", got, err)
	}
	assertCardReads(t, first, cardReads{eid: 1, profiles: 1})
	assertCardReads(t, second, cardReads{eid: 1, profiles: 1})

	second.afterProfileRead = nil
	if err := pool.invalidateSIMSlot(t.Context(), device, 1); err != nil {
		t.Fatal(err)
	}
	pool.addInventoryCard(device, 1, SEID0, first)
	pool.addInventoryCard(device, 1, SEID1, second)
	inventories, err := pool.ProfileInventories(t.Context(), device)
	if err != nil || len(inventories) != 2 {
		t.Fatalf("ProfileInventories() after SIM change = %v, %v", inventories, err)
	}
	assertCardReads(t, first, cardReads{eid: 2, profiles: 2})
	assertCardReads(t, second, cardReads{eid: 2, profiles: 2})
}

type cardReads struct {
	eid, profiles, info int
}

var errInventoryCard = errors.New("test card transport error")

type inventoryCard struct {
	eid              byte
	nickname         string
	freeSpace        byte
	rspCapabilities  byte
	reads            cardReads
	readErr          error
	operationErr     error
	afterProfileRead func()
}

func (c *inventoryCard) Transmit(req bertlv.Marshaler, resp bertlv.Unmarshaler) error {
	switch request := req.(type) {
	case *sgp22.GetEuiccDataRequest:
		c.reads.eid++
		return resp.UnmarshalBERTLV(bertlv.NewChildren(bertlv.ContextSpecific.Constructed(62),
			bertlv.NewValue(bertlv.Application.Primitive(26), bytes.Repeat([]byte{c.eid}, 16))))
	case *sgp22.ProfileInfoListRequest[sgp22.ProfileInfo, *sgp22.ProfileInfo]:
		c.reads.profiles++
		if c.readErr != nil {
			return c.readErr
		}
		if c.afterProfileRead != nil {
			c.afterProfileRead()
		}
		list := bertlv.NewChildren(bertlv.ContextSpecific.Constructed(0))
		if c.nickname != "" {
			list.Children = append(list.Children, bertlv.NewChildren(bertlv.Private.Constructed(3),
				bertlv.NewValue(sgp22.TagICCID, bytes.Repeat([]byte{0x98}, 10)),
				bertlv.NewValue(sgp22.TagProfileState, []byte{0}),
				bertlv.NewValue(sgp22.TagNickname, []byte(c.nickname)),
				bertlv.NewValue(sgp22.TagProfileIcon, []byte("icon"))))
		}
		return resp.UnmarshalBERTLV(bertlv.NewChildren(bertlv.ContextSpecific.Constructed(45), list))
	case *sgp22.GetEuiccInfoRequest:
		// Abort download tests before any server request.
		if request.Version == sgp22.EuiccInfoVersion1 {
			return errInventoryCard
		}
		c.reads.info++
		if c.readErr != nil {
			return c.readErr
		}
		field := func(n uint64, b ...byte) *bertlv.TLV { return bertlv.NewValue(bertlv.ContextSpecific.Primitive(n), b) }
		return resp.UnmarshalBERTLV(bertlv.NewChildren(bertlv.ContextSpecific.Constructed(34),
			field(1, 2, 4, 0), field(2, 2, 5, 0), field(3, 1, 0, 0), field(5, 0, 0), field(8, 0, c.rspCapabilities),
			bertlv.NewValue(bertlv.Universal.Primitive(4), []byte{1, 0, 0}),
			bertlv.NewChildren(bertlv.ContextSpecific.Constructed(9)),
			bertlv.NewValue(bertlv.Universal.Primitive(12), []byte("2.4.0")),
			bertlv.NewChildren(bertlv.ContextSpecific.Constructed(10),
				bertlv.NewValue(bertlv.Universal.Primitive(4), []byte("issuer"))),
			field(4, 0x81, 1, 1, 0x82, 1, c.freeSpace, 0x83, 1, 0)))
	case *sgp22.SetNicknameRequest:
		return resp.UnmarshalBERTLV(successfulProfileWrite(bertlv.ContextSpecific.Constructed(41)))
	case *sgp22.ProfileOperationRequest:
		if request.Operation == sgp22.EnableProfile && c.operationErr != nil {
			return c.operationErr
		}
		return resp.UnmarshalBERTLV(successfulProfileWrite(bertlv.ContextSpecific.Constructed(uint64(request.Operation))))
	case *sgp22.NotificationSentRequest:
		c.freeSpace++
		if c.operationErr != nil {
			return c.operationErr
		}
		return resp.UnmarshalBERTLV(successfulProfileWrite(bertlv.ContextSpecific.Constructed(48)))
	default:
		wire, err := req.MarshalBERTLV()
		if err != nil {
			return err
		}
		if !wire.Tag.Equal(bertlv.ContextSpecific.Constructed(40)) {
			return fmt.Errorf("unexpected card request %T", req)
		}
		if filter := wire.First(bertlv.ContextSpecific.Primitive(1)); filter != nil && c.operationErr != nil {
			var event sgp22.NotificationEvent
			if event.UnmarshalBinary(filter.Value) == nil && event == sgp22.NotificationEventDelete {
				return c.operationErr
			}
		}
		return resp.UnmarshalBERTLV(bertlv.NewChildren(wire.Tag,
			bertlv.NewChildren(bertlv.ContextSpecific.Constructed(0))))
	}
}

func successfulProfileWrite(tag bertlv.Tag) *bertlv.TLV {
	return bertlv.NewChildren(tag, bertlv.NewValue(bertlv.ContextSpecific.Primitive(0), []byte{0}))
}

func (*inventoryCard) TransmitRaw([]byte) ([]byte, error) {
	return nil, errors.New("unexpected raw APDU")
}

func currentPoolSlot(m *modem.Modem, slot uint8) poolSlot {
	return poolSlot{modem: m, slot: slot, activation: m.SIMIdentity()}
}

func newInventoryPool() *Pool {
	return &Pool{entries: make(map[poolKey]*poolEntry), secureElems: make(map[poolSlot][]SE)}
}

func (p *Pool) addInventoryCard(device *modem.Modem, slot uint8, seID string, card *inventoryCard) {
	key := currentPoolSlot(device, slot).elementKey(seID)
	entry := newPoolEntry(p, key, &Client{
		clientView: &clientView{client: &euicclpa.Client{APDU: card, HTTP: &euicchttp.Client{Client: &http.Client{}}}},
		logger:     slog.Default(),
		shutdown:   func() error { return nil },
	}, "")
	entry.gate <- struct{}{}
	p.entries[key] = entry
	seKey := key.poolSlot
	p.secureElems[seKey] = append(p.secureElems[seKey], SE{ID: seID})
}

func acquireInventoryLease(t *testing.T, pool *Pool, device *modem.Modem, seID string) *Lease {
	t.Helper()
	client, err := pool.Acquire(t.Context(), device, seID)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func readInventory(t *testing.T, pool *Pool, device *modem.Modem) ProfileInventory {
	t.Helper()
	inventories, err := pool.ProfileInventories(t.Context(), device)
	if err != nil || len(inventories) != 1 {
		t.Fatalf("ProfileInventories() = %v, %v, want one secure element", inventories, err)
	}
	return inventories[0]
}

func readCachedInfo(t *testing.T, pool *Pool, device *modem.Modem) Info {
	t.Helper()
	infos, err := pool.EUICCInfo(t.Context(), device)
	if err != nil || len(infos) != 1 {
		t.Fatalf("EUICCInfo() = %v, %v, want one secure element", infos, err)
	}
	return infos[0].Info
}

func assertCardReads(t *testing.T, card *inventoryCard, want cardReads) {
	t.Helper()
	if card.reads != want {
		t.Fatalf("card reads = %+v, want %+v", card.reads, want)
	}
}
