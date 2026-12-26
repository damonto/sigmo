package modem

import (
	"context"
	"errors"
	"testing"

	"github.com/damonto/wwan-go/qcom/idl/uim"
	"github.com/damonto/wwan-go/qcom/qmi"
)

func TestConfirmStaleUIM(t *testing.T) {
	lost := &qmi.ResponseTimeoutError{Service: uim.Service, ClientID: 7, Message: uim.MessageGetCardStatus}
	for _, tt := range []struct {
		name                    string
		fresh, current          error
		cancel                  bool
		wantCurrent, wantReload bool
	}{
		{name: "same client still unresponsive", current: lost, wantCurrent: true, wantReload: true},
		{name: "old client recovered", wantCurrent: true},
		{name: "local lock timeout", current: context.DeadlineExceeded, wantCurrent: true},
		{name: "old client was replaced", current: &qmi.ResponseTimeoutError{Service: uim.Service, ClientID: 8, Message: uim.MessageGetCardStatus}, wantCurrent: true},
		{name: "whole device unresponsive", fresh: lost},
		{name: "fresh client allocation failed", fresh: errors.New("allocation failed")},
		{name: "generation closed during probe", current: lost, cancel: true, wantCurrent: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			called := false
			got := confirmStaleUIM(ctx, 7, func(ctx context.Context) error {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("missing fresh probe deadline")
				}
				return tt.fresh
			}, func(ctx context.Context) error {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("missing current probe deadline")
				}
				called = true
				if tt.cancel {
					cancel()
				}
				return tt.current
			})
			if got != tt.wantReload || called != tt.wantCurrent {
				t.Errorf("reload=%v current probed=%v", got, called)
			}
		})
	}
}
