// Package lpatest builds synthetic card responses for installation tests.
package lpatest

import (
	"testing"

	"github.com/damonto/euicc-go/bertlv"
	"github.com/damonto/euicc-go/sgp22"
)

// InstallationReceipt returns a decoded card outcome with optional ICCID metadata.
func InstallationReceipt(t testing.TB, iccid sgp22.ICCID, success bool) *sgp22.LoadBoundProfilePackageResponse {
	t.Helper()
	constructed := bertlv.ContextSpecific.Constructed
	primitive := bertlv.ContextSpecific.Primitive
	metadata := bertlv.NewChildren(constructed(47),
		bertlv.NewValue(primitive(0), []byte{1}),
		bertlv.NewValue(primitive(1), []byte{4, 128}),
		bertlv.NewValue(bertlv.Universal.Primitive(12), []byte("smdp.example")),
	)
	if len(iccid) > 0 {
		metadata.Children = append(metadata.Children, bertlv.NewValue(sgp22.TagICCID, iccid))
	}
	outcome := bertlv.NewChildren(constructed(0), bertlv.NewValue(sgp22.TagISDPAID, []byte{1, 2, 3, 4, 5}))
	if !success {
		outcome = bertlv.NewChildren(constructed(1), bertlv.NewValue(primitive(0), []byte{5}), bertlv.NewValue(primitive(1), []byte{10}))
	}
	wire := bertlv.NewChildren(constructed(55),
		bertlv.NewChildren(constructed(39), bertlv.NewValue(primitive(0), []byte{1}), metadata,
			bertlv.NewValue(bertlv.Universal.Primitive(6), []byte{42, 3}), bertlv.NewChildren(constructed(2), outcome)),
		bertlv.NewValue(bertlv.Application.Primitive(55), make([]byte, 64)))
	var receipt sgp22.LoadBoundProfilePackageResponse
	if err := receipt.UnmarshalBERTLV(wire); err != nil {
		t.Fatal(err)
	}
	return &receipt
}
