package lpa

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/damonto/euicc-go/bertlv"
	"github.com/damonto/euicc-go/bertlv/primitive"
	"github.com/damonto/sigmo/internal/pkg/euicc"
)

type Info struct {
	EID          string
	FreeSpace    int32
	SASUP        euicc.SASUP
	Certificates []string
}

func (c *clientView) readInfo(eid string) (*Info, error) {
	info := Info{EID: eid}
	tlv, err := c.EUICCInfo2()
	if err != nil {
		return nil, fmt.Errorf("read eUICC info: %w", err)
	}
	if err := info.UnmarshalBERTLV(tlv); err != nil {
		return nil, err
	}
	return &info, nil
}

// UnmarshalBERTLV decodes EUICCInfo2. The EID is retained for supplier lookup.
func (info *Info) UnmarshalBERTLV(tlv *bertlv.TLV) error {
	if info == nil {
		return errors.New("eUICC info destination is nil")
	}
	if tlv == nil {
		return errors.New("eUICC info is empty")
	}

	sasup := tlv.First(bertlv.Universal.Primitive(12))
	if sasup == nil {
		return errors.New("read SAS-UP version: field is missing")
	}
	certificateList := tlv.First(bertlv.ContextSpecific.Constructed(10))
	if certificateList == nil {
		return errors.New("read certificate issuers: field is missing")
	}
	resource := tlv.First(bertlv.ContextSpecific.Primitive(4))
	if resource == nil {
		return errors.New("read free non-volatile memory: resource field is missing")
	}
	// The primitive resource field contains a sequence of encoded TLVs.
	reader := bytes.NewReader(resource.Value)
	freeSpaceTag := bertlv.ContextSpecific.Primitive(2)
	var freeSpace *bertlv.TLV
	for reader.Len() > 0 {
		var field bertlv.TLV
		if _, err := field.ReadFrom(reader); err != nil {
			return fmt.Errorf("decode free non-volatile memory resource: %w", err)
		}
		if freeSpace == nil && field.Tag.Equal(freeSpaceTag) {
			freeSpace = &field
		}
	}
	if freeSpace == nil {
		return errors.New("read free non-volatile memory: field is missing")
	}
	var available int32
	if err := freeSpace.UnmarshalValue(primitive.UnmarshalInt(&available)); err != nil {
		return fmt.Errorf("decode free non-volatile memory: %w", err)
	}

	var certificates []string
	for _, child := range certificateList.Children {
		certificates = append(certificates, euicc.LookupCertificateIssuer(hex.EncodeToString(child.Value)))
	}
	*info = Info{
		EID:          info.EID,
		FreeSpace:    available,
		SASUP:        euicc.LookupSASUP(info.EID, string(sasup.Value)),
		Certificates: certificates,
	}
	return nil
}
