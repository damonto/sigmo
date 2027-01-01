package lpa

import (
	"encoding/hex"
	"fmt"

	"github.com/damonto/euicc-go/sgp22"
	"github.com/damonto/sigmo/internal/pkg/euicc"
)

type Info struct {
	EID          string
	FreeSpace    uint64
	SASUP        euicc.SASUP
	Certificates []string
}

func (c *clientView) readInfo(eid string) (*Info, error) {
	card, err := c.client.EUICCInfo2(c.ctx)
	if err != nil {
		return nil, fmt.Errorf("read eUICC info: %w", err)
	}
	return cardInfo(eid, card), nil
}

func cardInfo(eid string, card *sgp22.EUICCInfo2) *Info {
	info := &Info{
		EID:       eid,
		FreeSpace: card.Resources.FreeNonVolatileBytes,
		SASUP:     euicc.LookupSASUP(eid, card.SASAccreditationNumber),
	}
	for _, key := range card.SigningKeyIDs {
		info.Certificates = append(info.Certificates, euicc.LookupCertificateIssuer(hex.EncodeToString(key)))
	}
	return info
}
